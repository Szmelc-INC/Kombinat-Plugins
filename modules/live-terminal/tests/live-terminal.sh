#!/usr/bin/env bash
# Live terminal tests: standalone without a bus, then in the mesh with and without the grant.
# Run by `make modules-test` with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
fail() { printf '✗ live-terminal: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}

# ---- standalone: help works, reading needs a bus ------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/lt" ./src/cli)
expect 0 "$root/lt" help
[[ $out == *"follow"* ]] || fail "help: $out"
expect 5 "$root/lt" view
[[ $err == *"events.read"* ]] || fail "no bus must name the grant: $err"
expect 2 "$root/lt" nope

# ---- mesh -----------------------------------------------------------------------------
mkdir -p "$root/modules/noisy/src" "$root/modules/noisy/locales" "$root/config"
cp -R "$here" "$root/modules/live-terminal"
# noisy: a module that logs a summary with an escape and a payload
n=$root/modules/noisy
cat >"$n/module.json" <<'JSON'
{"name": "noisy", "display_name": "Noisy", "version": "0.1.0", "description": "Test events.", "depends": [],
 "provides": {"api": [], "events": ["noisy.said"], "capabilities": [], "config": []},
 "entrypoints": {"api": false, "cli": true, "ui": false, "worker": false}, "locales": ["en", "pl"]}
JSON
printf '# Noisy\n' >"$n/MODULE.md"; printf '# x\n' >"$n/ASSERTIONS.md"; printf -- '---\nname: noisy\n---\n' >"$n/SKILL.md"
printf 'enabled = true\n' >"$n/config.default.toml"
printf '{"module.noisy.title": "N"}' >"$n/locales/en.json"; cp "$n/locales/en.json" "$n/locales/pl.json"
cat >"$n/src/cli.sh" <<'SH'
printf '{"action":"noisy.said","subject":"talk","summary":"hi \\u001b[2J there","payload":{"n":%s,"token":"x"}}\n' "${1:-1}" >>"$KOMBINAT_EVENTS"
SH
# defaults in code and config agree
core_cfg=$("$bin" --json config show live-terminal)
diff <(jq -S . <<<"$core_cfg") <("$root/lt" config | jq -S .) >/dev/null || fail "config.default.toml and src/cli/main.go disagree: $core_cfg"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable live-terminal >/dev/null 2>&1
"$bin" module run noisy 1 >/dev/null

# without the grant: no bus, exit 5
expect 5 "$bin" module run live-terminal -- view
[[ $err == *"events.read"* ]] || fail "ungranted: $err"

printf '[modules]\ngrants = ["live-terminal:events.read"]\n' >"$root/config/core.toml"
expect 0 "$bin" module run live-terminal -- view
[[ $out == *"== "*"noisy.said"*"[talk]"* ]] || fail "view: $out"
[[ $out == *"hi �[2J there"* ]] || fail "control characters must not pass: $out"
[[ $out != *$'\e'* ]] || fail "an escape reached the output"
run=$("$bin" --json log --tail 1)
[[ $(jq -r '.[0].payload | has("stdout")' <<<"$run") == false && $(jq -r '.[0].payload.stdout_sha256 | length' <<<"$run") == 64 ]] || fail "output must stay out of the log: $run"

expect 0 "$bin" module run live-terminal -- --json view --action noisy
[[ $(jq -r '.count' <<<"$out") == 1 && $(jq -r '.days[0].events[0].payload.token' <<<"$out") == "[redacted]" ]] || fail "json view: $out"
id=$(jq -r '.days[0].events[0].id' <<<"$out")
"$bin" module run noisy 2 >/dev/null
expect 0 "$bin" module run live-terminal -- --json show "$id"
[[ $(jq -r '.event.subject' <<<"$out") == talk && $(jq -r '.after | length' <<<"$out") == 1 ]] || fail "show: $out"
expect 3 "$bin" module run live-terminal -- show 999999
expect 0 "$bin" module run live-terminal -- view --failures
[[ $out == *"! "*"failed, exit 5"* && $out != *"noisy.said"* ]] || fail "failures only: $out"

# follow sees an event that lands while it listens
"$bin" module run live-terminal -- --json follow --action noisy --seconds 3 >"$root/follow.out" 2>&1 &
pid=$!
sleep 1
"$bin" module run noisy 3 >/dev/null
wait "$pid" || fail "follow exited non-zero: $(cat "$root/follow.out")"
[[ $(jq -r 'select(.action == "noisy.said") | .payload.n' <"$root/follow.out") == 3 ]] || fail "follow: $(cat "$root/follow.out")"
printf '✓ live-terminal: standalone, grant, view, show and follow tests passed\n'
