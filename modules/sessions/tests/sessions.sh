#!/usr/bin/env bash
# Sessions tests: made-up source files, standalone and in the mesh with a supervised watcher.
# Run by the repository's check with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
pids=()
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$root"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG
fail() { printf '✗ sessions: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }

# ---- made-up sources -------------------------------------------------------------------
src=$root/agent
mkdir -p "$src/sessions" "$src/jobs/aaaa1111" "$src/jobs/bbbb2222" "$src/projects/-work-alpha" "$src/projects/-tmp-x" "$root/data"
bash -c 'exec -a claude sleep 120' &
live=$!
first=$live
pids+=("$live")
sleep 120 &
other=$!
pids+=("$other")
session() { printf '{"pid":%d,"sessionId":"%s","cwd":"/work/alpha","entrypoint":"cli","statusUpdatedAt":1793490768248,%s}' "$1" "$2" "$3" >"$src/sessions/$1.json"; }
session "$live" 11111111-aaaa '"status":"busy","name":"host-1a","nameSource":"derived"'
session "$other" 22222222-bbbb '"status":"busy"'
session 999999999 33333333-cccc '"status":"busy"'
echo 'not json' >"$src/sessions/broken.json"
echo '{"state":"blocked","needs":"Pick a colour","name":"Painter","nameSource":"user","sessionId":"44444444-dddd","cwd":"/work/alpha","updatedAt":"2026-11-01T10:00:00Z"}' >"$src/jobs/aaaa1111/state.json"
echo '{"state":"working","sessionId":"55555555-eeee","cwd":"/work/alpha","name":["odd"]}' >"$src/jobs/bbbb2222/state.json"
token=gh"p_$(printf 'a1%.0s' {1..15})"
printf 'made by the session\n' >"$root/made.txt"
printf 'not made by it\n' >"$root/private.txt"
talk=$src/projects/-work-alpha/11111111-aaaa.jsonl
{
  echo '{"type":"user","cwd":"/work/alpha","timestamp":"2026-11-01T10:00:00Z","message":{"content":"Paint it <system-reminder>hidden</system-reminder>"}}'
  jq -nc --arg p "$root/made.txt" --arg s "the key is $token" '{type:"assistant",message:{content:[{type:"text",text:$s},{type:"tool_use",name:"Write",input:{file_path:$p,content:"x"}}]}}'
  echo '{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"text","text":"done"},{"type":"image","source":{"type":"base64","data":"iVBORw0KGgo="}}]}]}}'
  echo '{"type":"ai-title","aiTitle":"Paint the shed"}'
} >"$talk"
cp "$talk" "$src/projects/-work-alpha/66666666-ffff.jsonl"
sed 's#/work/alpha#/tmp/x#' "$talk" >"$src/projects/-tmp-x/77777777-0000.jsonl"
sum() { (cd "$src" && find . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum); }
before=$(sum)

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/ses" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
cfg=$(jq -nc --arg d "$src" '{sources:{dirs:[$d]}}')
sa() { (cd "$here" && env KOMBINAT_DATA="$root/data" KOMBINAT_CONFIG="$cfg" "$@"); }
expect 0 "$root/ses" help
expect 2 sa "$root/ses" nope
expect 5 env KOMBINAT_CONFIG='{"watch":{"seconds":0}}' "$root/ses" list
expect 0 sa "$root/ses" --json list
is '.data.sessions | length' 3
is '.data.sessions[0] | .status + "|" + .title + "|" + .reason + "|" + .resume' 'waiting|Painter|Pick a colour|claude attach aaaa1111'
is '.data.sessions[1] | .status + "|" + .title + "|" + (.live | tostring)' 'working|Paint the shed|true'
is '.data.sessions[2].status' 'done'
expect 0 sa "$root/ses" --json history
is '[.data.sessions[].id] | sort | join(",")' '11111111-aaaa,66666666-ffff'
expect 0 sa "$root/ses" --json page 11111111-aaaa
is '[.data.entries[].kind] | join(",")' 'user,agent,tool,result'
is '.data.entries[0].text' 'Paint it'
is '.data.entries[1].text' 'the key is [redacted]'
is '.data.entries[3].pictures | length' 1
place=$(jq -c '{op:"picture",id:"11111111-aaaa"} + .data.entries[3].pictures[0]' <<<"$out")
expect 0 sa "$root/api" <<<"$place"
is '.data.type' image/png
expect 2 sa "$root/api" <<<'nonsense'
expect 0 sa "$root/ses" --json file 11111111-aaaa "$root/made.txt"
is '.data.text' 'made by the session'
expect 3 sa "$root/ses" file 11111111-aaaa "$root/private.txt"
expect 2 sa "$root/ses" page ../../../etc
for op in "page 11111111-aaaa" "files 11111111-aaaa" "file 11111111-aaaa $root/made.txt"; do
  # shellcheck disable=SC2086 # words on purpose
  expect 7 sa env KOMBINAT_ACTOR=module:other "$root/ses" $op
done
expect 0 sa env KOMBINAT_ACTOR=module:other "$root/ses" list

# ---- mesh: defaults, output kept out of the log, the watcher and its notification ----------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/sessions"
diff <("$bin" --json config show sessions | jq -S .) <("$root/ses" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/ses/config.go disagree"
n=$root/modules/bell
mkdir -p "$n/src" "$n/locales"
cat >"$n/module.json" <<'JSON'
{"name": "bell", "display_name": "Bell", "version": "0.1.0", "description": "Test notifier.", "depends": [],
 "provides": {"api": [], "events": ["bell.rang"], "capabilities": [], "config": []},
 "entrypoints": {"api": false, "cli": true, "ui": false, "worker": false}, "locales": ["en", "pl"]}
JSON
printf '# Bell\n' | tee "$n/MODULE.md" >"$n/ASSERTIONS.md"; printf -- '---\nname: bell\n---\n' >"$n/SKILL.md"
printf 'enabled = true\n' >"$n/config.default.toml"
printf '{"module.bell.title": "B"}' | tee "$n/locales/en.json" >"$n/locales/pl.json"
# shellcheck disable=SC2016 # the module's own variables
printf '%s\n' 'printf "{\"action\":\"bell.rang\",\"summary\":\"$2 $3\"}\n" >>"$KOMBINAT_EVENTS"' >"$n/src/cli.sh"
printf '[api]\nport = 0\n[modules]\ngrants = ["sessions:*"]\n' >"$root/config/core.toml"
printf '[sources]\ndirs = ["%s"]\n[watch]\nseconds = 2\nmodule = "bell"\n[output]\nlocale = "pl"\n' "$src" >"$root/config/sessions.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable sessions >/dev/null 2>&1
expect 0 "$bin" module run sessions -- page 11111111-aaaa
[[ $out == *"Paint it"* ]] || fail "page through the core: $out"
"$bin" --json log --tail 5 | grep -q 'Paint it' && fail "a conversation reached the log"
"$bin" serve >"$root/serve.log" 2>&1 &
pids+=("$!")
wait_for() { for _ in {1..100}; do "$@" && return 0; sleep 0.2; done; return 1; }
wait_for test -s "$root/var/modules/sessions/watch.json" || wait_for bash -c "compgen -G '$root/var/*/sessions/watch.json' >/dev/null" || fail "the watcher never looked: $(cat "$root/serve.log")"
session "$live" 11111111-aaaa '"status":"idle","waitingFor":"input needed"'
rang() { "$bin" --json log --action bell.rang --tail 5 | jq -e 'any(.[]; .summary == "attention Paint the shed: czeka na Ciebie")' >/dev/null; }
wait_for rang || fail "no notification: $("$bin" log --tail 20)"
"$bin" --json log --action sessions.waiting --tail 5 | jq -e 'length == 1 and .[0].subject == "11111111-aaaa"' >/dev/null || fail "one change must be one event"
session "$live" 11111111-aaaa '"status":"busy","name":"host-1a","nameSource":"derived"'

# ---- the computer stops: conversations that were open are kept, told once, and leave when they run again
bash -c 'exec -a claude sleep 120' &
second=$!
pids+=("$second")
session "$second" 66666666-ffff '"status":"busy"'
state=$root/var/modules/sessions/watch.json
seen() { jq -e '.sessions["66666666-ffff"].live and .sessions["11111111-aaaa"].live' "$state" >/dev/null 2>&1; }
wait_for seen || fail "the watcher does not remember both sessions"
"$bin" module stop sessions >/dev/null 2>&1
sleep 2
kill "$second" "$live"
# as if the pause had been long and the last write had broken off
jq '.at = "2026-11-01T10:00:00Z"' "$state" >"$root/old.json"
jq --arg at "$(date -u -d '-2 hours' +%FT%TZ)" '.at = $at' "$root/old.json" >"$root/var/modules/sessions/watch.previous.json"
head -c 40 "$root/old.json" >"$state"
"$bin" module start sessions >/dev/null 2>&1
lost() { expect 0 "$bin" module run sessions -- --json list; [[ $(jq '.data.lost | length' <<<"$out") == "$1" ]]; }
wait_for lost 2 || fail "lost conversations: $out"
is '[.data.lost[].id] | sort | join(",")' '11111111-aaaa,66666666-ffff'
is '.data.lost[] | select(.id == "11111111-aaaa") | .resume' "cd -- '/work/alpha' && claude --resume 11111111-aaaa"
told() { "$bin" --json log --action bell.rang --tail 20 | jq -e '[.[] | select(.summary | contains("były otwarte: 2"))] | length == 1' >/dev/null; }
wait_for told || fail "no notification of lost conversations: $("$bin" log --tail 20)"
expect 7 sa env KOMBINAT_ACTOR=module:other "$root/ses" hide all
expect 0 "$bin" module run sessions -- hide 66666666-ffff
lost 1 || fail "a hidden conversation is still listed: $out"
bash -c 'exec -a claude sleep 120' &
live=$!
pids+=("$live")
session "$live" 11111111-aaaa '"status":"busy"'
wait_for lost 0 || fail "a conversation that runs again is still listed as lost"
sleep 5
told || fail "lost conversations were told more than once"
"$bin" --json log --action sessions.lost --tail 5 | jq -e 'length == 1 and .[0].payload.count == 2' >/dev/null || fail "one event for all of them"
rm -- "$src/sessions/"*.json
echo 'not json' >"$src/sessions/broken.json"
session "$first" 11111111-aaaa '"status":"busy","name":"host-1a","nameSource":"derived"'
session "$other" 22222222-bbbb '"status":"busy"'
session 999999999 33333333-cccc '"status":"busy"'
[[ $(sum) == "$before" ]] || fail "a source file changed"
printf '✓ sessions: standalone, gates, mesh and watcher tests passed\n'
