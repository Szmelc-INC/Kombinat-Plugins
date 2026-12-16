#!/usr/bin/env bash
# Profiles tests: standalone, then switching real modules through the bus.
# Run by `make modules-test` with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
fail() { printf '✗ profiles: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
run() { "$bin" module run profiles -- "$@"; }
status() { "$bin" --json module ls | jq -r --arg n "$1" '.[] | select(.name == $n) | .status'; }

# ---- standalone ----------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/pf" ./src/cli)
expect 0 "$root/pf" help
expect 5 "$root/pf" list
mkdir -p "$root/sa"
expect 0 env KOMBINAT_DATA="$root/sa" "$root/pf" set solo alpha=on --display-name Ala
expect 5 env KOMBINAT_DATA="$root/sa" "$root/pf" switch solo
[[ $err == *"modules.lifecycle"* ]] || fail "no bus must name the grant: $err"

# ---- mesh: alpha (on by default), beta (off), control (protected) ------------------------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/profiles"
for m in alpha beta control; do
  d=$root/modules/$m
  mkdir -p "$d/src" "$d/locales"
  printf '{"name": "%s", "display_name": "%s", "version": "0.1.0", "description": "Test.", "depends": [], "provides": {"api": [], "events": [], "capabilities": [], "config": []}, "entrypoints": {"api": false, "cli": true, "ui": false, "worker": false}, "locales": ["en", "pl"]}\n' "$m" "$m" >"$d/module.json"
  printf '# x\n' >"$d/MODULE.md"; printf '# x\n' >"$d/ASSERTIONS.md"; printf -- '---\nname: %s\n---\n' "$m" >"$d/SKILL.md"
  printf '{"module.%s.title": "x"}' "$m" >"$d/locales/en.json"; cp "$d/locales/en.json" "$d/locales/pl.json"
  echo true >"$d/src/cli.sh"
  echo 'enabled = true' >"$d/config.default.toml"
done
echo 'enabled = false' >"$root/modules/beta/config.default.toml"
core_cfg=$("$bin" --json config show profiles)
diff <(jq -S .profiles <<<"$core_cfg") <("$root/pf" config | jq -S .profiles) >/dev/null || fail "config.default.toml and src/cli/main.go disagree"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable profiles >/dev/null 2>&1

expect 5 run save home
[[ $err == *"modules.lifecycle"* ]] || fail "ungranted: $err"
printf '[modules]\ngrants = ["profiles:modules.lifecycle"]\n' >"$root/config/core.toml"

expect 0 run --json save home --display-name 'Ala at home'
[[ $(jq -c .modules <<<"$out") == '{"alpha":true,"beta":false}' ]] || fail "save must leave protected modules out: $out"
expect 0 run set work alpha=off beta=on --display-name 'Ala at work'
expect 2 run set bad control=off
[[ $err == *"control is protected"* ]] || fail "protected: $err"
expect 2 run set bad profiles=off
expect 3 run switch nope

expect 0 run --json switch work
[[ $(jq -c .changed <<<"$out") == '["alpha","beta"]' ]] || fail "switch: $out"
[[ $(status alpha) == disabled && $(status beta) == running && $(status control) == running ]] || fail "after switch: alpha $(status alpha), beta $(status beta)"
log=$("$bin" --json log --tail 4)
[[ $(jq -r '[.[] | select(.action == "core.module.disable")][0] | .actor + " " + .payload.origin' <<<"$log") == "module:profiles cli" ]] || fail "lifecycle events: $log"
[[ $(jq -r '.[-2].action' <<<"$log") == profiles.switched ]] || fail "switch event: $log"
expect 0 run whoami
[[ $out == "Ala at work" ]] || fail "whoami: $out"

expect 0 run back
[[ $(status alpha) == running && $(status beta) == disabled ]] || fail "back must restore: alpha $(status alpha), beta $(status beta)"
expect 0 run back
[[ $(status alpha) == disabled && $(status beta) == running ]] || fail "back twice must redo"
expect 4 run delete work
expect 0 run switch home

# export → import round trip; refusal without --force; protected modules refused on import
expect 0 run export work
printf '%s' "$out" >"$root/work.json"
[[ $(jq -r 'keys | join(",")' "$root/work.json") == "display_name,kombinat_profile,modules,name" ]] || fail "export keys: $out"
expect 4 "$bin" module run --stdin profiles -- import <"$root/work.json"
expect 0 "$bin" module run --stdin profiles -- import --force <"$root/work.json"
jq '.name = "evil" | .modules.control = false' "$root/work.json" >"$root/evil.json"
expect 2 "$bin" module run --stdin profiles -- import <"$root/evil.json"
jq '.name = "evil" | .token = "x"' "$root/work.json" >"$root/extra.json"
expect 2 "$bin" module run --stdin profiles -- import <"$root/extra.json"
printf '✓ profiles: standalone, grant, switch, back, protection and import tests passed\n'
