#!/usr/bin/env bash
# Terminal interface tests: the helper standalone and inside the mesh, then the
# real program against a real core in a throwaway root, without a terminal.
# Run by `make modules-test` with KOMBINAT_BIN set; binds 127.0.0.1 only.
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
  printf '✗ interfaces-tui: %s\n' "$*" >&2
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

tui=$root/kombinat-tui
(cd "$here" && CGO_ENABLED=0 go build -trimpath -o "$tui" ./src/ui) || fail "build"

# ---- no core ----------------------------------------------------------------
expect 1 "$tui" status
[[ $err == *"core is not running"* ]] || fail "offline status: $err"
expect 0 "$tui" greet
[[ -z $out && -z $err ]] || fail "greet must stay silent offline: $out$err"
expect 1 "$tui" snapshot home
expect 2 "$tui" frobnicate
for s in bash zsh; do
  expect 0 "$tui" shell "$s"
  bash -n <<<"$out" || fail "shell $s is not valid"
done
expect 0 "$tui" completion bash
bash -n <<<"$out" || fail "bash completion is not valid"
# The completion offers commands and their values.
words=$(bash -c 'source /dev/stdin; COMP_WORDS=(kombinat-tui open in); COMP_CWORD=2; _kombinat_tui; echo "${COMPREPLY[*]}"' <<<"$out")
[[ $words == inbox ]] || fail "bash completion: $words"

# ---- mesh -------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/interfaces-tui"
cp -R "$here/../hello" "$root/modules/hello"
expect 0 "$bin" module check
printf '[api]\nport = 0\n' >"$root/config/core.local.toml"
"$bin" serve >"$root/serve.log" 2>&1 &
server_pid=$!
for _ in {1..100}; do
  [[ -s $root/var/run/api.json ]] && break
  kill -0 "$server_pid" 2>/dev/null || fail "server exited early"
  sleep 0.1
done
[[ -s $root/var/run/api.json ]] || fail "server did not record var/run/api.json"

expect 1 "$tui" snapshot home
[[ $err == *"module is not running"* ]] || fail "disabled: $err"
if "$bin" module run interfaces-tui -- keys >/dev/null 2>&1; then fail "a disabled module must not run"; fi
expect 0 "$bin" module enable interfaces-tui
expect 0 "$bin" module run interfaces-tui -- keys
[[ $out == *"Command palette"* ]] || fail "mesh keys: $out"
expect 2 "$bin" module run interfaces-tui -- open
[[ $err == *"needs the kombinat-tui binary"* ]] || fail "mesh open: $err"
# The same helper standalone says the same.
mesh=$("$bin" module run interfaces-tui -- keys)
[[ $(cd "$here" && go run ./src/cli keys) == "$mesh" ]] || fail "standalone and mesh differ"

# The in-code defaults match config.default.toml as the core reads it.
expect 0 "$bin" config show
core_cfg=$(jq -S '.modules["interfaces-tui"]' <<<"$out")
expect 0 "$bin" module run interfaces-tui -- config
[[ $(jq -S . <<<"$out") == "$core_cfg" ]] || fail "defaults differ: core $core_cfg, module $out"
expect 0 "$tui" config
[[ $(jq -S . <<<"$out") == "$core_cfg" ]] || fail "binary config differs: $out"

expect 0 "$tui" status
expect 0 "$tui" greet
[[ $out == *"modules running: 1/2"* ]] || fail "greet: $out"
expect 0 "$tui" --json greet
[[ $(jq -r .running <<<"$out") == 1 ]] || fail "greet json: $out"
for p in home inbox work modules log config; do
  expect 0 "$tui" snapshot "$p" --width 80 --height 20
  [[ $(wc -l <<<"$out") == 20 ]] || fail "$p: $(wc -l <<<"$out") lines"
  [[ $out != *$'\e'* ]] || fail "$p: colors in spite of NO_COLOR"
done
expect 0 "$tui" snapshot modules --lang pl
[[ $out == *"hello"*"wyłączony"* ]] || fail "modules in Polish: $out"
expect 0 "$tui" snapshot log
[[ $out == *"core.module.enable"* ]] || fail "log: $out"
expect 0 "$tui" snapshot inbox
[[ $out == *"approvals module is not running"* ]] || fail "inbox without approvals: $out"
expect 1 "$tui" open </dev/null
[[ $err == *"needs a terminal"* ]] || fail "open without a terminal: $err"

# A real session on a pseudo terminal: opens, draws, quits, and is in the log. TERM is one the drawing
# library asks nothing: nobody answers here, and it would take the key as the answer.
if command -v script >/dev/null; then
  (sleep 2; printf q) | TERM=tmux-256color timeout 20 script -qec "stty cols 100 rows 30; '$tui'" "$root/session" >/dev/null 2>&1 || fail "session on a terminal"
  grep -aq KOMBINAT "$root/session" || fail "the session drew nothing"
  "$bin" --json log --tail 20 | jq -e 'any(.[]; .action == "interfaces-tui.start")' >/dev/null || fail "start is not in the log"
fi

# The token never leaves secrets/.
token=$(cat "$root/secrets/api_token")
expect 0 "$tui" snapshot config --height 200 --width 200
[[ $out != *"$token"* ]] || fail "the token is on the screen"

kill -TERM "$server_pid"
wait "$server_pid" || fail "server exited non-zero on SIGTERM"
server_pid=""
printf '✓ interfaces-tui: helper, frames, session and mesh tests passed\n'
