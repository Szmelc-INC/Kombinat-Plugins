#!/usr/bin/env bash
# Assertions tests: exit codes and gates standalone, then in the mesh with a made-up module that asks over the bus.
# The kinds, links, secrets, git settings and time limits are tested in src/internal/as/as_test.go.
# Run by the repository's check with KOMBINAT_BIN set to the built core. No model and no network beyond loopback.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_BUS
fail() { printf '✗ assertions: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/as" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
work=$root/work
mkdir "$work"
echo 'token hunter2' >"$work/notes.txt"
config=$(jq -nc --arg d "$work" --arg ran "$root/ran" '{paths: {roots: [$d]}, assertions: [
  {name: "passes", kind: "command", command: ["touch", $ran]},
  {name: "breaks", kind: "command", command: ["sh", "-c", "echo hunter2; exit 4"]},
  {name: "notes", kind: "file", path: "notes.txt"}]}')
sa() { env KOMBINAT_CONFIG="$config" "$@"; }
file='{"kind": "file", "path": "notes.txt", "matches": "hunter[0-9]"}'
expect 0 "$root/as" help
expect 2 "$root/as" nope
expect 0 "$root/as" --json list
is '.data.assertions | length' 0
expect 2 "$root/as" check ""
expect 0 sa "$root/as" check "$file" --dir "$work"
[[ $out == "true: "* && $out != *hunter* ]] || fail "evidence: $out"
expect 8 sa "$root/as" check '{"kind": "json", "path": "notes.txt"}' --dir "$work"
[[ $out == "false: "* ]] || fail "$out"
expect 9 sa "$root/as" check "$file" --dir /etc
expect 9 "$root/as" check "$file" --dir "$work"
expect 0 sa "$root/as" --json check "$file" --dir /etc
is .data.verdict unknown
expect 8 sa "$root/as" check breaks --dir "$work"
[[ $out != *hunter* ]] || fail "a command's output was shown: $out"
expect 2 sa "$root/as" check "$file" --dir work
expect 3 sa "$root/as" check nothing
expect 5 env KOMBINAT_CONFIG='{"assertions": [{"name": "x", "kind": "file", "path": "../x"}]}' "$root/as" check x
expect 2 sa "$root/api" <<<'nonsense'
expect 2 sa "$root/api" <<<'{"op": "check", "name": "notes", "typo": 1}'
expect 2 sa "$root/api" <<<'{"op": "check"}'
expect 2 sa "$root/api" <<<'{"op": "check", "assert": {"kind": "file", "path": "a", "mathces": "b"}}'

# A request never brings a command, whoever asks.
expect 7 sa "$root/as" check '{"kind": "command", "command": ["true"]}' --dir "$work"
expect 7 sa "$root/as" check '{"kind": "file", "path": "a", "command": ["true"]}' --dir "$work"
# An agent checks named assertions only, and no commands.
agent() { sa env KOMBINAT_ACTOR=module:other "$@"; }
expect 7 agent "$root/as" check passes --dir "$work"
[[ ! -e $root/ran ]] || fail "a refused command ran"
expect 7 agent "$root/as" check "$file" --dir "$work"
expect 7 agent "$root/as" config
expect 0 agent "$root/as" check notes --dir "$work"
expect 0 agent "$root/as" --json list
is '.data.assertions | map(.assertion) | unique | tostring' '[null]'
expect 0 sa env KOMBINAT_ACTOR=module:workflows "$root/as" check passes --dir "$work"
[[ -e $root/ran ]] || fail "the command did not run"

# ---- mesh: defaults, tables from a config file, gates over the bus, events ---------------------------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/assertions"
diff <("$bin" --json config show assertions | jq -S .) <("$root/as" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/as/config.go disagree"
for n in workflows other; do
  d=$root/modules/$n
  mkdir -p "$d/src" "$d/locales"
  jq -n --arg n "$n" '{name: $n, display_name: $n, version: "0.1.0", description: "Made up.", depends: [],
    provides: {api: [], events: [], capabilities: [], config: []}, entrypoints: {api: false, cli: true, ui: false, worker: false},
    locales: ["en", "pl"], grants: ["modules.call"], log_stdout: false}' >"$d/module.json"
  printf '# %s\n' "$n" | tee "$d/MODULE.md" >"$d/ASSERTIONS.md"
  printf -- '---\nname: %s\n---\n' "$n" >"$d/SKILL.md"
  printf 'enabled = true\n' >"$d/config.default.toml"
  printf '{"module.%s.title": "x"}' "$n" | tee "$d/locales/en.json" >"$d/locales/pl.json"
  cat >"$d/src/cli.sh" <<'SH'
jq -nc --arg q "$1" '{entrypoint: "api", stdin: $q}' |
  curl -sS --unix-socket "$KOMBINAT_BUS" -H 'Content-Type: application/json' -d @- http://bus/modules/assertions/run | jq -r .data.stdout
SH
done
printf '[modules]\ngrants = ["workflows:*", "other:*"]\n' >"$root/config/core.toml"
cat >"$root/config/assertions.toml" <<TOML
[[assertions]]
name = "breaks"
kind = "command"
command = ["sh", "-c", "exit 4"]

[[assertions]]
name = "notes"
kind = "file"
dir = "$work"
path = "notes.txt"

[paths]
roots = ["$work"]
TOML
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable assertions >/dev/null 2>&1
ask() { "$bin" module run "$1" -- "$2"; }
expect 8 "$bin" module run assertions -- check breaks --dir "$work"
expect 0 "$bin" module run assertions -- check notes
expect 0 ask workflows "$(jq -nc --arg d "$work" '{op: "check", name: "breaks", dir: $d}')"
is '.data | "\(.verdict) \(.evidence | startswith("exit 4"))"' 'false true'
expect 0 ask workflows "$(jq -nc --arg d "$work" --argjson a "$file" '{op: "check", assert: $a, dir: $d}')"
is .data.verdict true
expect 0 ask other "$(jq -nc --arg d "$work" --argjson a "$file" '{op: "check", assert: $a, dir: $d}')"
is .error.code forbidden
expect 0 ask other '{"op": "check", "name": "breaks"}'
is .error.code forbidden
expect 0 ask other '{"op": "check", "name": "notes"}'
is .data.verdict true
log=$("$bin" --json log --action assertions.checked --tail 20)
jq -e 'any(.[]; .subject == "assertion/breaks" and .payload.verdict == "false") and any(.[]; .subject == "assertion/file")' <<<"$log" >/dev/null || fail "events: $log"
[[ $log != *hunter* && $log != *notes.txt* ]] || fail "an event holds a path or a pattern: $log"
printf '✓ assertions: exit codes, gates, config and mesh tests passed\n'
