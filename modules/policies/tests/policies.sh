#!/usr/bin/env bash
# Policies tests: standalone, then with a real core and the real approvals module on a throwaway root.
# Run by the repository's check with KOMBINAT_BIN set to a core built in its checkout.
# shellcheck disable=SC2016 # jq programs
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
core=$(cd "$(dirname "$(readlink -f "$bin")")/../modules" && pwd)
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_BUS
fail() { printf '✗ policies: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }
has() { [[ $out$err == *"$1"* ]] || fail "no \"$1\" in: $out$err"; }

# ---- standalone ---------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/cli" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
po() { "$root/cli" --json "$@"; }
expect 0 po check read
is '.data | [.start, .need, .rule, .actor] | map(tostring) | join(" ")' 'true nothing actions.risk_0 local'
expect 8 po check write
expect 8 po check mail.send --risk 0
is '.data | [.start, .need, .rule, .known] | map(tostring) | join(" ")' 'false stamp risk.unknown false'
expect 8 po check read --risk 2
expect 8 "$root/cli" check mail.send
has 'STAMP: mail.send for local (risk unknown)'
expect 0 "$root/cli" rules
expect 0 "$root/cli" help
expect 2 "$root/cli"
for bad in 'nope' 'check' 'check Mail' 'check read --risk 4' 'check read --risk x' 'check read --risk' 'check read --detail x' \
  'check read more' 'check read --actor -x' 'request exec' 'claim 1 exec' 'claim x exec --detail y' 'rules read' 'preview --events 0'; do
  # shellcheck disable=SC2086 # words on purpose
  expect 2 po $bad
done
for bad in '' 'x' '[]' '{"op":"check","action":"read","tier":"read"}' '{"op":"check","action":"read"} {}' '{"op":"check","action":"read","risk":"0"}'; do
  expect 2 "$root/api" <<<"$bad"
done
expect 8 "$root/api" <<<'{"op":"check","action":"write"}'
is .data.need stamp
# a broken config asks and never allows
for cfg in 'nonsense' '{"risk":{"needs":["nothing"]}}' '{"actions":{"risk_0":["read","*"]}}'; do
  expect 8 env KOMBINAT_CONFIG="$cfg" "$root/cli" --json check read
  is '.data | .need + " " + .rule' 'stamp config'
  expect 5 env KOMBINAT_CONFIG="$cfg" "$root/cli" --json request read --detail x
  expect 5 env KOMBINAT_CONFIG="$cfg" "$root/cli" --json claim 1 read --detail x
done
# without a bus there are no stamps and no preview
expect 5 po request exec --detail x
has modules.call
expect 5 po preview
expect 7 env KOMBINAT_ACTOR=api "$root/cli" --json preview
expect 7 env KOMBINAT_ACTOR=local "$root/cli" --json preview

# ---- with the core ------------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/policies"
cp -R "$core/approvals" "$root/modules/approvals"
expect 0 po rules
diff <("$bin" --json config show policies | jq -S .) <(jq -S .data.config <<<"$out") || fail "config.default.toml and src/internal/po/config.go disagree"
# a module that asks: its arguments go to policies, and it ends as policies ended
n=$root/modules/asker
mkdir -p "$n/src" "$n/locales"
cat >"$n/module.json" <<'JSON'
{"name": "asker", "display_name": "Asker", "version": "0.1.0", "description": "A module that asks.", "depends": [],
 "provides": {"api": [], "events": ["asker.painted"], "capabilities": [], "config": []},
 "entrypoints": {"api": false, "cli": true, "ui": false, "worker": false}, "locales": ["en", "pl"], "grants": ["modules.call"]}
JSON
printf '# Asker\n' | tee "$n/MODULE.md" >"$n/ASSERTIONS.md"
printf -- '---\nname: asker\n---\n' >"$n/SKILL.md"
printf 'enabled = true\n' >"$n/config.default.toml"
printf '{"module.asker.title": "A"}' | tee "$n/locales/en.json" >"$n/locales/pl.json"
cat >"$n/src/cli.sh" <<'SH'
printf '{"action":"asker.painted","payload":{"tier":"exec"}}\n' >>"$KOMBINAT_EVENTS"
jq -nc '{args: (["--json"] + $ARGS.positional)}' --args -- "$@" |
  curl -sS --unix-socket "$KOMBINAT_BUS" -H 'Content-Type: application/json' -d @- http://bus/modules/policies/run >"$KOMBINAT_DATA/got"
jq -r .data.stdout "$KOMBINAT_DATA/got"
exit "$(jq -r .data.exit_code "$KOMBINAT_DATA/got")"
SH
printf '[api]\nport = 0\n[modules]\ngrants = ["policies:*", "asker:*"]\n' >"$root/config/core.toml"
cat >"$root/config/policies.toml" <<'TOML'
[actions]
risk_1 = ["write", "shed.*"]
risk_3 = ["shed.burn"]
[[exceptions]]
actor = "module:asker"
action = "shed.*"
need = "nothing"
up_to_risk = 1
why = "its own shed"
[[exceptions]]
actor = "module:asker"
action = "shed.sell"
need = "never"
TOML
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
for m in approvals asker policies; do "$bin" module enable "$m" >/dev/null 2>&1 || fail "enable $m"; done
run() { "$bin" module run policies -- --json "$@"; }
ask() { "$bin" module run asker -- "$@"; }
stamps() { "$bin" module run approvals -- --json "$@"; }

# who asks comes from the core
expect 0 ask check shed.paint
is '.data | [.actor, .need, .rule] | join(" ")' 'module:asker nothing exceptions[0]'
has 'its own shed'
expect 8 ask check shed.paint --risk 2
expect 8 ask check shed.burn
is '.data.notes | length' 1
expect 9 ask check shed.sell
expect 9 ask request shed.sell --detail 'for one zloty'
expect 9 ask check shed.sell --actor api
expect 8 run check shed.paint
expect 0 run check shed.paint --actor module:asker
expect 7 ask preview

# a stamp: asked, waited for, spent once, and only for what was stamped
expect 0 ask request shed.paint --detail 'paint it red'
is '.data.approval' null
expect 8 ask request shed.burn --detail $'burn it\nto the ground'
is '.data.approval | [.id, .state] | map(tostring) | join(" ")' '1 pending'
expect 8 ask claim 1 shed.burn --detail $'burn it\nto the ground'
expect 0 stamps show 1
is '.data.request | [.tier, .title, .requester] | join("|")' 'exec|shed.burn for module:asker (risk 3)|policies.module-asker'
for t in 'Asked by: module:asker' 'Risk: 3' 'actions.risk_3' $'burn it\nto the ground'; do [[ $(jq -r .data.request.detail <<<"$out") == *"$t"* ]] || fail "the stamp does not show: $t"; done
expect 0 stamps approve 1
expect 4 ask claim 1 shed.burn --detail 'burn the house'
expect 4 ask claim 1 write --detail $'burn it\nto the ground'
expect 4 ask claim 1 shed.burn --detail $'burn it\nto the ground' --actor api
expect 4 run claim 1 shed.burn --detail $'burn it\nto the ground'
expect 3 ask claim 99 shed.burn --detail x
expect 0 ask claim 1 shed.burn --detail $'burn it\nto the ground'
is '.data | [.start, .approval.state] | map(tostring) | join(" ")' 'true claimed'
expect 4 ask claim 1 shed.burn --detail $'burn it\nto the ground'
# a rejected one, and one stamped under rules that changed since
expect 8 ask request exec --detail one
expect 0 stamps reject 2 --reason no
expect 4 ask claim 2 exec --detail one
expect 8 ask request exec --detail two
expect 0 stamps approve 3
printf '[risk]\nneeds = ["nothing", "stamp", "never", "never"]\n' >"$root/config/policies.local.toml"
expect 9 ask claim 3 exec --detail two
printf '[actions]\nrisk_3 = ["exec"]\nrisk_2 = []\n' >"$root/config/policies.local.toml"
expect 4 ask claim 3 exec --detail two
# lists that contradict themselves: broken, so it asks
printf '[risk]\nneeds = ["nothing"]\n' >"$root/config/policies.local.toml"
expect 8 ask check read
is .data.rule config
# a key the core does not know: no answer at all, and no exit 0
printf 'typo = 1\n' >"$root/config/policies.local.toml"
expect 1 run check read
rm "$root/config/policies.local.toml"

# an approvals module that lets exec pass by itself is no stamp
printf '[gate]\ntiers = ["write"]\n' >"$root/config/approvals.toml"
expect 5 ask request exec --detail three
has gate.tiers
expect 0 stamps show 4
is .data.request.state withdrawn
text=$(jq -r .data.request.detail <<<"$out")
expect 0 stamps request exec 'exec for module:asker (risk 2)' "$text"
is .data.request.state approved
expect 4 ask claim 5 exec --detail three
has 'not stamped by the human'
rm "$root/config/approvals.toml"

# the preview judges what happened and changes nothing
expect 0 run preview
is '[.data.groups[] | select(.action == "asker.painted") | [.actor, .need, .risk, .rule] | map(tostring) | join(" ")] | .[0]' 'cli stamp 2 risk.unknown'
is '.data | (.counted == ([.groups[].count] | add)) and (.skipped > 10) and (.counted == ([.needs[]] | add))' true
expect 0 run preview --events 3
is .data.counted 3
expect 0 "$bin" module run policies -- preview
has 'if each had asked first'
"$bin" module disable approvals >/dev/null 2>&1
expect 5 ask request exec --detail four
has 'not running'
expect 0 ask check read
printf '✓ policies: rules, broken configs, stamps, claims and the preview passed\n'
