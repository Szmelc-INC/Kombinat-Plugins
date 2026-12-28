#!/usr/bin/env bash
# Tokens router tests: a made-up OpenAI-compatible server on a free port and stand-ins for systemd, git, npm and
# node. No network, no provider, no real installer. Run with KOMBINAT_BIN set to the built core.
# shellcheck disable=SC2016 # the single-quoted programs are jq, php and sh, not this shell's
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
core=$(cd "$(dirname "$bin")/.." && pwd)
base=$(mktemp -d)
root=$base/root
pids=()
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  [[ ! -s $base/fake/pid ]] || kill "$(cat "$base/fake/pid")" 2>/dev/null || true
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "${base:?}"
}
trap cleanup EXIT
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA
export KOMBINAT_ROOT=$root NO_COLOR=1 HOME=$base/home XDG_DATA_HOME=$base/home/data XDG_CONFIG_HOME=$base/home/config XDG_RUNTIME_DIR=$base/run TOKENS_ROUTER_WAIT=5
mkdir -p "$root/modules" "$root/config" "$root/secrets" "$HOME" "$XDG_CONFIG_HOME/systemd/user" "$base/run" "$base/fake/bin"
fail() { printf '✗ tokens-router: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$base/.stderr") || rc=$?
  err=$(cat "$base/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }
has() { [[ $1 == *"$2"* ]] || fail "no \"$2\" in: $1"; }
hasnt() { [[ $1 != *"$2"* ]] || fail "\"$2\" must not be in: $1"; }
free_port() { php -r '$s = stream_socket_server("tcp://127.0.0.1:0"); echo substr(strrchr(stream_socket_get_name($s, false), ":"), 1);'; }

# ---- the made-up service ---------------------------------------------------------------
cat >"$base/fake/server.php" <<'EOF'
<?php
$path = parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH);
$raw = file_get_contents('php://input');
$auth = $_SERVER['HTTP_AUTHORIZATION'] ?? '';
file_put_contents(__DIR__ . '/requests', json_encode(['path' => $path, 'auth' => $auth, 'body' => $raw]) . "\n", FILE_APPEND);
function reply(int $code, $data): void { http_response_code($code); header('Content-Type: application/json'); echo json_encode($data); exit; }
function answer($content, string $why = 'stop', array $more = []): void { reply(200, ['choices' => [['message' => ['content' => $content] + $more, 'finish_reason' => $why]]]); }
if ($path === '/api/ping') reply(200, ['ok' => true]);
if ($path === '/api/auth/login') {
    $a = json_decode(file_get_contents(getenv('XDG_DATA_HOME') . '/kombinat-tokens-router/admin.json'), true);
    json_decode($raw, true) == $a ? reply(200, ['token' => 'session-1']) : reply(401, ['error' => ['message' => 'no']]);
}
if ($path === '/api/settings/api-key') $auth === 'Bearer session-1' ? reply(200, ['apiKey' => 'given-by-service']) : reply(401, []);
if ($path === '/v1/models') $auth === 'Bearer wrong-key-1' ? reply(401, ['error' => ['message' => 'bad key wrong-key-1']]) : reply(200, ['data' => [['id' => 'a'], ['id' => 'b']]]);
if ($path !== '/v1/chat/completions') reply(404, ['error' => 'no such path']);
$q = json_decode($raw, true);
switch ($q['model']) {
    case 'limit': reply(429, ['error' => ['message' => "slow down\n\e[31m $auth"]]);
    case 'moved': header('Location: http://127.0.0.1:1/'); reply(302, []);
    case 'empty': answer('');
    case 'tool': answer(null, 'tool_calls', ['tool_calls' => [['id' => 'x']]]);
    case 'parts': answer([['type' => 'text', 'text' => 'one '], ['type' => 'text', 'text' => 'two']]);
    case 'cut': answer('half', 'length');
    case 'html': http_response_code(200); echo '<html>'; exit;
    case 'slow': sleep(4); answer('late');
    default: answer('READY ' . $q['messages'][0]['content']);
}
EOF
serve() { php -S "127.0.0.1:$1" "$base/fake/server.php" >/dev/null 2>&1 & }
port=$(free_port)
for real in 3001 2137 2138; do [[ $port != "$real" ]] || fail "port $real belongs to a real service"; done
serve "$port"
pids+=("$!")
url=http://127.0.0.1:$port/v1
for _ in $(seq 50); do ! curl -q -fsS -o /dev/null "http://127.0.0.1:$port/api/ping" 2>/dev/null || break; sleep 0.1; done
requests() { cat "$base/fake/requests"; }

# ---- the adapter -----------------------------------------------------------------------
key=$root/secrets/tokens-router
printf 'test-key-1\n' >"$key"
chmod 600 "$key"
ask() { bash "$here/src/adapter.sh" --url "$url" --timeout 9 "$@"; }
say_to() { printf '%s' "$1" | ask --model "$2" --key-file "$key"; }
prompt=$'Zażółć "gęślą" $(touch pwned) `id`\n-second line\\'
expect 0 say_to "$prompt" auto:smart
[[ $out == "READY $prompt" ]] || fail "answer: $out"
last=$(requests | tail -n 1)
[[ $(jq -r .auth <<<"$last") == 'Bearer test-key-1' ]] || fail "key sent: $last"
[[ $(jq -r '.body | fromjson | [.model, .stream, (.messages | length), .messages[0].role, (has("tools") | tostring)] | join("|")' <<<"$last") == 'auto:smart|false|1|user|false' ]] || fail "request: $last"
expect 0 say_to x parts
[[ $out == 'one two' ]] || fail "parts: $out"
expect 0 say_to x cut
[[ $out == half && $err == *'answer is cut'* ]] || fail "cut: $out $err"
expect 1 say_to x limit
has "$err" 'HTTP 429: rate limit: slow down'
hasnt "$err" test-key-1
hasnt "$err" $'\e'
[[ $(wc -l <<<"$err") == 1 ]] || fail "one line of error: $err"
expect 1 say_to x moved
has "$err" refused
expect 1 say_to x empty
has "$err" 'no answer'
expect 1 say_to x tool
has "$err" 'asked for a tool'
expect 1 say_to x html
has "$err" 'expected shape'
expect 1 ask --model slow --timeout 1 <<<hello
has "$err" 'within 1 seconds'
expect 2 say_to $' \n' auto
before=$(requests | wc -l)
expect 0 ask --model auto <<<hello
[[ $(requests | tail -n 1 | jq -r .auth) == '' ]] || fail "a key was sent without a key file"
expect 1 bash "$here/src/adapter.sh" --url "http://127.0.0.1:$(free_port)/v1" --model auto <<<hello
has "$err" 'nothing answers'
for bad in "http://example.com:80/v1" "http://127.0.0.1:$port@evil.example/v1" "http://127.0.0.1.evil.example:80/v1" "file:///etc/passwd" "https://u:p@example.com/v1" "https://example.com/v1?x=1"; do
  expect 2 bash "$here/src/adapter.sh" --url "$bad" --model auto <<<hello
done
expect 2 ask --model --evil <<<hello
printf 'core-token\n' >"$root/secrets/api_token"
expect 2 ask --model auto --key-file "$root/secrets/api_token" <<<hello
expect 2 ask --model auto --key-file "$root/secrets/tokens-router/../api_token" <<<hello
expect 1 ask --model auto --key-file "$root/secrets/tokens-router-none" <<<hello
chmod 644 "$key"
expect 1 say_to hello auto
has "$err" 'chmod 600'
chmod 600 "$key"
[[ $(requests | wc -l) == $((before + 1)) ]] || fail "a refused call still reached the service"

# ---- the cli, standalone -----------------------------------------------------------------
cfg() { jq -nc --arg u "$url" --arg p "http://localhost:$port/v1" "{endpoint: {url: \$u}, public: {url: \$p}, router: {url: \$u}} * (${1:-{\}})"; }
cli() { KOMBINAT_CONFIG=$given sh "$here/src/cli.sh" "$@"; }
given=$(cfg)
expect 0 cli --json agents
is '.agents | length' 7
is '[.agents[] | select(.missing == "") | .name] | join(",")' free-auto,free-smart,free-fast,free-fusion,pollinations,router-auto,router-web
is '.agents | all(.shares_prompts == true and (.description | test("shares? prompts"; "i") | not))' true
expect 0 cli --json fleet-agents
is 'all(.shares_prompts == true)' true
is 'map(.kind + .access + .tier) | unique | join(",")' testreadread
is '.[0].command | join(" ")' "bash $here/src/adapter.sh --url $url --model auto --timeout 297 --key-file $key"
is '.[4].command | index("--key-file")' null
is '.[6].command | join(" ")' "bash $here/src/adapter.sh --url $url --model wrapi/auto --timeout 597"
hasnt "$out" test-key-1
given=$(cfg '{public: {url: ""}}')
expect 0 cli --json fleet-agents
is 'map(.name) | join(",")' free-auto,free-smart,free-fast,free-fusion,router-auto,router-web
given=$(cfg '{router: {key_file: "tokens-router-szmelc"}}')
expect 0 cli --json fleet-agents
is 'map(.name) | join(",")' free-auto,free-smart,free-fast,free-fusion,pollinations
given=$(cfg)
expect 0 cli --json status
is '[.endpoint.answers, .endpoint.models, .endpoint.key, .service] | join("|")' 'true|2|present|absent'
hasnt "$out" test-key-1
printf 'wrong-key-1\n' >"$key"
expect 0 cli status
has "$out" 'HTTP 401'
hasnt "$out" wrong-key-1
rm -f "${key:?}"
expect 0 cli --json fleet-agents
is 'map(.name) | join(",")' pollinations,router-auto,router-web
expect 0 cli agents
has "$out" 'no key in secrets/tokens-router'
expect 0 cli snippet
has "$out" 'modules = ["tokens-router"]'
expect 0 cli help
expect 2 cli nope
expect 2 cli agents extra
for c in install uninstall provider key logs; do expect 7 cli "$c"; done
for bad in '{endpoint: {url: "http://10.0.0.1:80/v1"}}' '{endpoint: {url: "https://example.com/v1"}}' '{public: {url: "http://example.com:80"}}' \
  '{endpoint: {key_file: "api_token"}}' '{public: {key_file: "../x"}}' '{public: {key_file: "tokens-router"}}' '{agents: {}}' \
  '{router: {url: "https://example.com/v1"}}' '{router: {url: "http://10.0.0.1:8788/v1"}}' '{router: {key_file: "tokens-router"}}' \
  '{agents: [{name: "a", backend: "endpoint", model: "-x", timeout_seconds: 60}]}' '{agents: [{name: "a", backend: "x", model: "x", timeout_seconds: 60}]}' \
  '{agents: [{name: "a", backend: "public", model: "x", timeout_seconds: 60}, {name: "a", backend: "public", model: "x", timeout_seconds: 60}]}'; do
  given=$(cfg "$bad")
  expect 5 cli agents
  has "$err" 'tokens-router: config '
done

# ---- the service, with stand-ins -----------------------------------------------------------
fake=$base/fake
stub() { printf '#!/usr/bin/env bash\nfake=%q\n' "$fake" >"$fake/bin/$1"; cat >>"$fake/bin/$1"; chmod 755 "$fake/bin/$1"; }
stub git <<'EOF'
echo "git $*" >>"$fake/calls"
if [[ $1 == -C ]]; then dir=$2; shift 2; fi
case $1 in
  checkout) cp "$fake/lock.json" "$dir/package-lock.json" ;;
  rev-parse) cat "$fake/commit" ;;
esac
EOF
stub npm <<'EOF'
echo "npm $* SECRET=${MY_SECRET:-}" >>"$fake/calls"
[[ $* != 'run build' ]] || { mkdir -p server/dist && : >server/dist/index.js; }
EOF
stub node <<'EOF'
[[ $1 != -p ]] || printf '%s\n' "$fake/bin/node"
EOF
for tool in make g++ python3; do stub "$tool" </dev/null; done
stub journalctl <<<'echo "journal $*"'
stub systemctl <<'EOF'
echo "systemctl $*" >>"$fake/calls"
unit=$XDG_CONFIG_HOME/systemd/user/kombinat-tokens-router.service
stop() { [[ ! -s $fake/pid ]] || kill "$(cat "$fake/pid")" 2>/dev/null; rm -f "$fake/pid"; }
case "$*" in
  *list-unit-files*) cat "$fake/units" 2>/dev/null ;;
  *is-active*) if [[ -s $fake/pid ]]; then echo active; else echo inactive; exit 3; fi ;;
  *disable*) stop ;;
  *restart*)
    stop
    start=$(sed -n 's/.*FREEAPI_CONFIG_PATH=//p' "$unit")
    cat "$start" >>"$fake/started"
    ! grep -q nosuch "$start" || exit 1
    setsid php -S "127.0.0.1:$(sed -n 's/.* PORT=\([0-9]*\).*/\1/p' "$unit")" "$fake/server.php" >/dev/null 2>&1 &
    echo $! >"$fake/pid"
    ;;
esac
EOF
export PATH=$fake/bin:$PATH MY_SECRET=must-not-leak
echo '{"packages": {"": {}, "node_modules/a": {"resolved": "https://registry.npmjs.org/a.tgz", "integrity": "sha512-x"}}}' >"$fake/lock.json"
sed -n 's/^COMMIT=//p' "$here/src/service.sh" >"$fake/commit"
: >"$fake/calls"
home=$XDG_DATA_HOME/kombinat-tokens-router
units=$XDG_CONFIG_HOME/systemd/user
unit=$units/kombinat-tokens-router.service
sv() { KOMBINAT_CONFIG=$given bash "$here/src/service.sh" "$@"; }
# typed WORD COMMAND: the word typed at a terminal of its own.
typed() {
  local word=$1
  shift
  export KOMBINAT_CONFIG=$given
  local rc=0
  printf '%s\n' "$word" | script -qec "bash '$here/src/service.sh' $*" /dev/null || rc=$?
  unset KOMBINAT_CONFIG
  return "$rc"
}
no_change() { [[ ! -e $home && ! -e $unit ]] || fail "a refused install left something"; ! grep -q '^npm\|^git\|restart\|enable' "$fake/calls" || fail "a refused install did something: $(cat "$fake/calls")"; }

given=$(cfg)
expect 4 typed install install
has "$out" "already listens on port $port"
no_change
mine=$(free_port)
url=http://127.0.0.1:$mine/v1
given=$(cfg)
: >"$units/freellmapi.service"
expect 4 typed install install
has "$out" 'already set up here (freellmapi.service)'
[[ -e $units/freellmapi.service ]] || fail "a foreign unit was touched"
rm -f "${units:?}/freellmapi.service"
echo 'my-freellmapi.service enabled' >"$fake/units"
expect 4 typed install install
has "$out" my-freellmapi.service
rm -f "${fake:?}/units"
echo '[Unit]' >"$unit"
expect 4 typed install install
[[ $(cat "$unit") == '[Unit]' ]] || fail "a foreign unit was changed"
rm -f "${unit:?}"
mkdir -p "$home"
: >"$home/theirs"
expect 4 typed install install
[[ $(ls -A "$home") == theirs ]] || fail "a foreign directory was changed"
rm -r "${home:?}"
printf 'another-key\n' >"$key"
expect 4 typed install install
has "$out" 'key of another endpoint'
[[ $(cat "$key") == another-key ]] || fail "a foreign key was changed"
rm -f "${key:?}"
expect 4 typed no install
expect 7 setsid -w env KOMBINAT_CONFIG="$given" bash "$here/src/service.sh" install </dev/null
KOMBINAT_ACTOR=agent-x expect 7 sv install
expect 3 sv logs
no_change
echo 0000 >"$fake/commit"
expect 1 typed install install
has "$out" 'is not commit'
! grep -q '^npm' "$fake/calls" || fail "npm ran on a wrong download"
[[ ! -e $unit ]] || fail "a unit after a failed download"
sed -n 's/^COMMIT=//p' "$here/src/service.sh" >"$fake/commit"
cp "$fake/lock.json" "$fake/lock.good"
echo '{"packages": {"node_modules/a": {"resolved": "https://evil.example/a.tgz"}}}' >"$fake/lock.json"
expect 1 typed install install
has "$out" 'without a checksum'
mv "$fake/lock.good" "$fake/lock.json"

expect 0 typed install install
has "$out" 'FreeLLMAPI answers'
hasnt "$out" given-by-service
hasnt "$out" "$(jq -r .password "$home/admin.json")"
[[ $(cat "$key") == given-by-service && $(stat -c %a "$key") == 600 ]] || fail "the endpoint's key"
[[ $(stat -c %a "$home" "$home/env" "$home/admin.json" | tr '\n' ' ') == '700 600 600 ' ]] || fail "modes in $home"
grep -q 'HOST=127.0.0.1' "$unit" || fail "the service must listen on this machine only"
grep -q 'npm ci --ignore-scripts SECRET=$' "$fake/calls" || fail "npm: $(cat "$fake/calls")"
hasnt "$(cat "$fake/calls")" must-not-leak
expect 0 sv status
has "$out" 'answers, 2 models'
has "$out" 'service       active'
expect 0 typed install install # again: a repair keeps the data and does not build
[[ $(grep -c 'npm ci' "$fake/calls") == 1 ]] || fail "built twice"

give() { printf 'provider-key-9\n' | KOMBINAT_CONFIG=$given bash "$here/src/service.sh" "$@"; }
expect 0 give provider groq
hasnt "$out$err" provider-key-9
[[ $(jq -s -r 'map(select(.keys)) | last | .keys[0] | "\(.platform)|\(.label)|\(.key)"' "$fake/started") == 'groq|kombinat|provider-key-9' ]] || fail "provider key at start"
expect 1 give provider nosuch
has "$err" 'runs as before'
expect 2 give provider 'Bad;name'
expect 2 sv provider groq <<<'two words'
! grep -rq provider-key-9 "$home" "$fake/calls" "$unit" || fail "a provider key stayed in a file or an argument"
expect 0 sv logs
has "$out" '-n 200 --no-pager'
expect 4 typed no uninstall
[[ -e $unit ]] || fail "uninstall without the word"
expect 0 typed uninstall uninstall
[[ ! -e $unit && ! -e $key && ! -e $home/app && -s $home/env ]] || fail "uninstall left or took too much"
expect 3 typed uninstall uninstall

# ---- the key of an endpoint that already runs ------------------------------------------------
url=http://127.0.0.1:$port/v1
given=$(cfg)
expect 0 sv key <<<'my-own-key-5'
hasnt "$out$err" my-own-key-5
[[ $(cat "$key") == my-own-key-5 && $(stat -c %a "$key") == 600 ]] || fail "key: $(ls -l "$key")"
expect 5 sv key public <<<'my-own-key-5'
expect 5 sv key router <<<'my-own-key-5' # no key_file for it in the config
given=$(cfg '{router: {key_file: "tokens-router-szmelc"}}')
expect 0 sv key router <<<'my-own-key-6'
[[ $(cat "$key-szmelc") == my-own-key-6 && $(cat "$key") == my-own-key-5 ]] || fail "the router's key"
rm -f "${key:?}-szmelc"
given=$(cfg)

# ---- in the core, with the fleet and the worker when they are there ----------------------------
cp -R "$here" "$root/modules/tokens-router"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
diff <("$bin" --json config show tokens-router | jq -S .) <(jq -S . "$here/src/defaults.json") >/dev/null || fail "config.default.toml and defaults.json disagree"
printf '[endpoint]\nurl = "%s"\n[public]\nurl = ""\n[router]\nurl = "%s"\n' "$url" "$url" >"$root/config/tokens-router.toml"
"$bin" module enable tokens-router >/dev/null 2>&1
expect 0 "$bin" module run tokens-router -- --json fleet-agents
is '.[0].command[1]' "$root/modules/tokens-router/src/adapter.sh"
is '.[0].command | last' "$key"
is 'map(.name) | join(",")' free-auto,free-smart,free-fast,free-fusion,router-auto,router-web
expect 0 env -u KOMBINAT_CONFIG KOMBINAT_BIN="$bin" bash "$root/modules/tokens-router/src/service.sh" status
has "$out" "$url"
if [[ -d $core/modules/fleet && -d $core/modules/worker ]]; then
  for m in fleet worker; do
    cp -R "$core/modules/$m" "$root/modules/$m"
    "$bin" module enable "$m" >/dev/null 2>&1
  done
  printf '[modules]\ngrants = ["worker:*", "fleet:*"]\n' >"$root/config/core.toml"
  printf '[sources]\nmodules = ["tokens-router"]\n' >"$root/config/fleet.toml"
  expect 0 "$bin" module run fleet -- --json agents
  is '[.agents[] | select(.source == "module:tokens-router") | "\(.name):\(.tier):\(.access):\(.found)"] | join(",")' \
    free-auto:read:read:true,free-smart:read:read:true,free-fast:read:read:true,free-fusion:read:read:true,router-auto:read:read:true,router-web:read:read:true
  is '[.agents[] | select(.source == "module:tokens-router") | .shares_prompts] | unique | tostring' '[true]'
  expect 0 "$bin" module run worker -- enqueue free-auto --prompt 'hello from a job'
  expect 0 "$bin" module run worker -- run --once
  expect 0 "$bin" module run worker -- output 1
  has "$out" 'READY hello from a job'
  if [[ -d $core/modules/dispatcher ]]; then
    cp -R "$core/modules/dispatcher" "$root/modules/dispatcher"
    "$bin" module enable dispatcher >/dev/null 2>&1
    printf '[modules]\ngrants = ["worker:*", "fleet:*", "dispatcher:*"]\n' >"$root/config/core.toml"
    expect 4 "$bin" module run dispatcher -- pick --hint write # nobody named: no free agent, whatever share says
    has "$out$err" 'a test agent'
    hasnt "$out" cloud
    expect 4 "$bin" module run dispatcher -- pick --hint write --agent free-auto # named, but share is off
    has "$out$err" 'it shares prompts with third parties: share is off'
  fi
  [[ $(requests | tail -n 1 | jq -r .auth) == 'Bearer my-own-key-5' ]] || fail "the job's key"
  hasnt "$("$bin" module run worker -- --json show 1; "$bin" --json log --tail 200)" my-own-key-5
else
  printf 'No fleet and worker beside the core: the run through them was left out.\n'
fi
printf '✓ tokens-router\n'
