#!/usr/bin/env bash
# Approvals module tests: standalone, then inside the mesh through the CLI and
# the API run route, enabled and disabled. Every change must show up in
# `kombinat log` as its approvals.* event followed by the core.module.run that
# counts it. Run by `make modules-test` with KOMBINAT_BIN set to the built
# core; the throwaway server binds 127.0.0.1 only.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
server_pid=""
cleanup() {
  if [[ -n $server_pid ]]; then kill "$server_pid" 2>/dev/null || true; fi
  rm -rf "$root"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_CONFIG

fail() {
  printf '✗ approvals: %s\n' "$*" >&2
  if [[ -f $root/serve.log ]]; then sed 's/^/   serve: /' "$root/serve.log" >&2; fi
  exit 1
}

# expect CODE CMD...: run, keep stdout in $out and stderr in $err, check the exit code.
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}

# logged [ACTION...]: the newest events are ACTION... and then the
# core.module.run that counts exactly them, with nothing rejected; $log keeps them.
logged() {
  local want=core.module.run
  if (($#)); then want="$(IFS=,; printf '%s' "$*"),core.module.run"; fi
  log=$("$bin" --json log --tail $(($# + 1)))
  [[ $(jq -r '[.[].action] | join(",")' <<<"$log") == "$want" ]] || fail "log: want $want, got $log"
  [[ $(jq -r '.[-1].payload.events' <<<"$log") == "$#" ]] || fail "run event must count $# module events: $log"
  [[ $(jq -r '.[-1].payload.events_rejected // "none"' <<<"$log") == none ]] || fail "rejected events: $log"
}

run() { "$bin" module run approvals -- "$@"; }

for f in "$here"/src/*.php; do
  php -l "$f" >/dev/null || fail "php -l $f"
done

# ---- standalone: the same files, no core, no events ------------------------
data=$root/standalone
mkdir -p "$data"
sa() { KOMBINAT_DATA=$data php -f "$here/src/cli.php" -- "$@"; }
sa_api() { KOMBINAT_DATA=$data php -f "$here/src/api.php"; }

expect 0 sa request exec "Deploy" "make deploy" --requester bot --subject task/7
[[ $out == "Request #1 (exec, pending): Deploy"* ]] || fail "standalone request: $out"
digest=$(sed -n 's/^digest: //p' <<<"$out")
[[ ${#digest} == 64 ]] || fail "digest: $out"

# Nothing unstamped can be claimed, and a requester cannot stamp itself.
expect 4 sa claim 1 exec --digest "$digest"
expect 4 sa approve 1 --by bot
[[ $err == *"cannot approve"* ]] || fail "self-approval: $err"
expect 2 sa approve 1 --by policy
expect 2 sa reject 1
expect 4 sa approve 1 --digest "${digest//[0-9a-f]/0}"
expect 0 sa approve 1 --digest "$digest" --reason "go on"
expect 4 sa approve 1
expect 4 sa reject 1 --reason late

# A claim needs the digest of what was stamped, and only one of many wins.
expect 2 sa claim 1 exec
expect 4 sa claim 1 exec --digest "${digest//[0-9a-f]/0}"
pids=()
for _ in 1 2 3 4 5 6; do
  sa claim 1 exec --digest "$digest" >/dev/null 2>&1 &
  pids+=($!)
done
won=0
for p in "${pids[@]}"; do
  if wait "$p"; then won=$((won + 1)); fi
done
[[ $won == 1 ]] || fail "$won of 6 parallel claims won, want 1"
expect 4 sa withdraw 1
expect 0 sa --json show 1
[[ $(jq -r '.data.request.state, (.data.stamps | map(.verdict) | join("+"))' <<<"$out" | paste -sd,) == "claimed,approve+claim" ]] || fail "history: $out"
expect 0 sa show 1
[[ $out == *"  make deploy"* && $out == *"approve by operator: go on"* ]] || fail "show text: $out"

# A harmless tier in the request never covers exec work.
expect 0 sa --json request read "Sneaky" "rm -rf /"
expect 4 sa claim 2 exec --digest "$(jq -r .data.request.digest <<<"$out")"
[[ $err == *"asked for read"* ]] || fail "tier mismatch: $err"
expect 0 sa withdraw 2

# The database itself refuses edits and deletes.
for sql in "UPDATE requests SET detail = 'rm'" "DELETE FROM requests" "UPDATE stamps SET by = 'x'" "DELETE FROM stamps"; do
  # shellcheck disable=SC2016
  if php -r '$db = new PDO("sqlite:" . $argv[1]); $db->exec($argv[2]);' "$data/approvals.sqlite" "$sql" >/dev/null 2>&1; then fail "allowed: $sql"; fi
done

# Reject, withdraw, the read tier, bad input.
expect 0 sa request write "Edit" "a diff"
expect 0 sa reject 3 --reason "not today"
[[ $out == "Rejected #3 (write, rejected): Edit" ]] || fail "reject: $out"
expect 0 sa request write "Edit again" "a diff"
expect 0 sa withdraw 4
expect 4 sa approve 4
expect 0 sa request read "Look" "cat README.md"
[[ $out == "Request #5 (read, approved): Look"* ]] || fail "read tier: $out"
expect 0 sa --json show 5
[[ $(jq -r '.data.stamps[0].by' <<<"$out") == policy ]] || fail "policy stamp: $out"
expect 2 sa request sudo "Bad tier" "x"
expect 2 sa request exec "Hidden" $'ls \xe2\x80\xae evil'
[[ $err == *invisible* ]] || fail "bidirectional text must be refused: $err"
expect 2 sa request exec "Escape" $'ls \e[2K'
expect 2 sa request exec "Return" $'rm -rf x\rls'
expect 2 sa request exec "No detail" " "
expect 2 sa request exec "Bad subject" x --subject 'a b'
expect 3 sa show 99
expect 2 sa frobnicate
expect 5 php -f "$here/src/cli.php" -- list
[[ $err == *"KOMBINAT_DATA is not set"* ]] || fail "no KOMBINAT_DATA must refuse: $err"
expect 2 sa_api <<<'{"op":"approve","id":"5"}'
expect 2 sa_api <<<'{"op":"list","nope":1}'
expect 2 sa_api <<<'[]'
expect 0 sa_api <<<'{"op":"list","state":"claimed"}'
[[ $(jq -r '.data.requests[0] | .id, has("detail")' <<<"$out" | paste -sd,) == "1,false" ]] || fail "list: $out"

# An approval nobody claimed in time expires.
expect 0 sa --json request exec "Late" "true"
late=$(jq -r .data.request.digest <<<"$out")
expect 0 sa approve 6
# shellcheck disable=SC2016
php -r '$db = new PDO("sqlite:" . $argv[1]); $db->exec("UPDATE requests SET valid_until = \"2000-01-01T00:00:00Z\" WHERE id = 6");' "$data/approvals.sqlite"
expect 4 sa claim 6 exec --digest "$late"
[[ $err == *"state: expired"* ]] || fail "expired claim: $err"
expect 0 sa --json list --state expired
[[ $(jq -r '.data.requests | map(.id) | join(",")' <<<"$out") == 6 ]] || fail "list expired: $out"
expect 0 sa --json list --state approved
[[ $(jq -r '.data.requests | map(.id) | join(",")' <<<"$out") == 5 ]] || fail "list approved: $out"

# Parallel first runs create the database once and all succeed.
fresh=$root/fresh
mkdir -p "$fresh"
pids=()
for _ in 1 2 3 4 5 6; do
  KOMBINAT_DATA=$fresh php -f "$here/src/api.php" <<<'{"op":"list"}' >/dev/null 2>&1 &
  pids+=($!)
done
for p in "${pids[@]}"; do wait "$p" || fail "parallel first run"; done

# ---- mesh: a throwaway root with only this module --------------------------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/approvals"
expect 0 "$bin" module check

# The in-code defaults match config.default.toml as the core reads it.
expect 0 "$bin" config show
core_cfg=$(jq -S '.modules.approvals' <<<"$out")
expect 0 sa config
[[ $(jq -S . <<<"$out") == "$core_cfg" ]] || fail "defaults differ: core $core_cfg, module $out"

if run list >/dev/null 2>&1; then fail "a disabled module must not run"; fi
expect 0 "$bin" module enable approvals

out=$(printf 'line one\nline two\n' | "$bin" module run --stdin approvals -- --json request exec "Ship" - --requester bot) || fail "request from stdin"
[[ $(jq -r .data.request.detail <<<"$out") == $'line one\nline two' ]] || fail "detail: $out"
ship=$(jq -r .data.request.digest <<<"$out")
logged approvals.request
[[ $(jq -r '.[0] | .subject + " " + .payload.by + " " + .actor' <<<"$log") == "approval/1 bot cli" ]] || fail "request event: $log"
expect 0 run list
[[ $out == *"#1"*"pending"*"bot"*"Ship"* ]] || fail "list: $out"
logged
expect 4 run claim 1 exec --digest "$ship"
logged
expect 0 run approve 1 --reason "fine"
logged approvals.approve
[[ $(jq -r '.[0].payload | .by + ": " + .reason' <<<"$log") == "operator: fine" ]] || fail "approve event: $log"
expect 0 run claim 1 exec --digest "$ship" --by bot
logged approvals.claim

# Config from the core store: arrays replace.
printf '[gate]\ntiers = []\n[request]\nmax_pending = 1\n' >"$root/config/approvals.local.toml"
expect 0 run request exec "Ungated" "true"
[[ $out == "Request #2 (exec, approved): Ungated"* ]] || fail "gate.tiers: $out"
logged approvals.request
printf '[gate]\ntiers = ["sudo"]\n' >"$root/config/approvals.local.toml"
expect 5 run list
[[ $err == *"gate.tiers"* ]] || fail "bad config must name its key: $err"
printf '[request]\nmax_pending = 1\n' >"$root/config/approvals.local.toml"
expect 0 run request exec "One" "true" --requester bot
expect 4 run request exec "Two" "true" --requester bot
[[ $err == *"max_pending"* ]] || fail "flood: $err"
rm "$root/config/approvals.local.toml"

# A payload too big for one event line falls back to a lean one, never a rejected line.
printf '[request]\ndetail_max_bytes = 60000\n' >"$root/config/approvals.local.toml"
head -c 59990 /dev/zero | tr '\0' '"' | "$bin" module run --stdin approvals -- request exec "Big" - >/dev/null || fail "big detail"
logged approvals.request
[[ $(jq -r '.[0].payload.request.detail_omitted' <<<"$log") == 59990 ]] || fail "lean event: $log"
rm "$root/config/approvals.local.toml"

# ---- mesh: the API run route ------------------------------------------------
printf '[api]\nport = 0\n' >"$root/config/core.local.toml"
"$bin" serve >"$root/serve.log" 2>&1 &
server_pid=$!
for _ in {1..100}; do
  [[ -s $root/var/run/api.json ]] && break
  kill -0 "$server_pid" 2>/dev/null || fail "server exited early"
  sleep 0.1
done
[[ -s $root/var/run/api.json ]] || fail "server did not record var/run/api.json"
base="http://127.0.0.1:$(jq -r .port "$root/var/run/api.json")"
# The token goes to curl through a header file, never on a command line.
printf 'Authorization: Bearer %s\n' "$(cat "$root/secrets/api_token")" >"$root/.auth"

# api METHOD PATH [JSON]: sets $status and $out.
api() {
  local args=(-sS -o "$root/.body" -w '%{http_code}' -H "@$root/.auth" -X "$1")
  if [[ $# -ge 3 ]]; then args+=(-H 'Content-Type: application/json' --data "$3"); fi
  status=$(curl "${args[@]}" "$base$2")
  out=$(cat "$root/.body")
}
# api_run REQUEST [EXIT]: the api entrypoint through the run route; sets $doc to its answer.
api_run() {
  local want=${2:-0}
  api POST /api/modules/approvals/run "$(jq -cn --arg s "$1" '{entrypoint: "api", stdin: $s}')"
  [[ $status == 200 ]] || fail "POST run $1: $status $out"
  [[ $(jq -r .data.exit_code <<<"$out") == "$want" ]] || fail "POST run $1: want exit $want: $out"
  doc=$(jq -r .data.stdout <<<"$out")
}

api_run '{"op":"request","tier":"write","title":"From the API","detail":"a diff","requester":"bot"}'
id=$(jq -r .data.request.id <<<"$doc")
logged approvals.request
[[ $(jq -r '.[0].actor' <<<"$log") == api ]] || fail "api events carry the api actor: $log"
api_run "{\"op\":\"reject\",\"id\":$id,\"reason\":\"no\"}"
[[ $(jq -r '.data.request.state, .data.stamps[0].reason' <<<"$doc" | paste -sd,) == "rejected,no" ]] || fail "api reject: $doc"
logged approvals.reject
api_run '{"op":"show","id":999}' 3
logged

# Disabled: the route answers 404 and the data stays.
api POST /api/modules/approvals/disable '{}'
[[ $status == 200 ]] || fail "disable: $status $out"
api POST /api/modules/approvals/run '{"entrypoint":"api","stdin":"{\"op\":\"list\"}"}'
[[ $status == 404 ]] || fail "a disabled module answered: $status $out"
api POST /api/modules/approvals/enable '{}'
api_run "{\"op\":\"show\",\"id\":$id}"
[[ $(jq -r .data.request.state <<<"$doc") == rejected ]] || fail "data must survive disable: $doc"

kill -TERM "$server_pid"
wait "$server_pid" || fail "server exited non-zero on SIGTERM"
server_pid=""
printf '✓ approvals: standalone, CLI and API tests passed\n'
