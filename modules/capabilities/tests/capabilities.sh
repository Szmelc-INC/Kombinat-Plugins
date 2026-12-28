#!/usr/bin/env bash
# Capabilities tests: standalone gates, then the mesh with a made-up fleet and worker, a caller module,
# a fleet without checks, and other modules that do not answer. No model and no network.
# Run by the repository's check with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_BUS
fail() { printf '✗ capabilities: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/ca" ./src/cli)
expect 0 "$root/ca" help
expect 2 "$root/ca" nope
expect 2 "$root/ca" may claude
expect 2 "$root/ca" may 'No Agent' run
expect 2 "$root/ca" may claude '--write'
expect 2 "$root/ca" may claude network:example.invalid
expect 5 "$root/ca" may claude run
[[ $err == *modules.call* ]] || fail "no bus: $err"
for c in '{"register":{"allow":["files.write"]}}' '{"register":{"deny":["x=a b"]}}' '{"register":{"allow":["x=files.write:docs"]}}' '{"require":{"verified":["-"]}}' \
  '{"probes":{"max_age_days":-1}}' '{"modules":{"fleet":""}}' '{"modules":{"worker":"../x"}}' '{"register":{"allow":"x=run"}}'; do
  expect 5 env KOMBINAT_CONFIG="$c" "$root/ca" config
done

# ---- a made-up fleet, worker and caller -----------------------------------------------------
mkdir -p "$root/modules" "$root/config" "$root/state"
cp -R "$here" "$root/modules/capabilities"
diff <("$bin" --json config show capabilities | jq -S .) <("$root/ca" config | jq -S .) >/dev/null || fail "config.default.toml and src/cli/config.go disagree"
fake() { # NAME GRANTS-JSON: the module around a cli read from stdin
  local d=$root/modules/$1
  mkdir -p "$d/src" "$d/locales"
  jq -n --arg n "$1" --argjson g "$2" '{name: $n, display_name: $n, version: "0.1.0", description: "Made up.", depends: [],
    provides: {api: [], events: [], capabilities: [], config: []}, entrypoints: {api: false, cli: true, ui: false, worker: false},
    locales: ["en", "pl"], grants: $g, log_stdout: false}' >"$d/module.json"
  printf '# %s\n' "$1" | tee "$d/MODULE.md" >"$d/ASSERTIONS.md"
  printf -- '---\nname: %s\n---\n' "$1" >"$d/SKILL.md"
  printf 'enabled = true\n' >"$d/config.default.toml"
  printf '{"module.%s.title": "x"}' "$1" | tee "$d/locales/en.json" >"$d/locales/pl.json"
  cat >"$d/src/cli.sh"
}
{
  printf 'state=%q\n' "$root/state"
  cat <<'SH'
echo "$*" >>"$state/calls"
case $2 in
  agents) jq '{agents: ., warnings: []}' "$state/agents.json" ;;
  show) jq -e --arg n "$3" '.[] | select(.name == $n)' "$state/agents.json" || { echo "fleet: no agent $3 in the registry" >&2; exit 3; } ;;
  probes) [ ! -e "$state/broken" ] || { echo "fleet: worker: down" >&2; exit 1; }; cat "$state/probes.json" ;;
  *) exit 2 ;;
esac
SH
} | fake fleet '[]'
fake worker '[]' <<'SH'
[ "$2" = config ] || exit 2
echo '{"tools": {"servers": [{"set": "", "name": ""}, {"set": "cad", "name": "a", "env": ["HOST=hidden-value"]}, {"set": "cad", "name": "b"}]}}'
SH
fake caller '["modules.call"]' <<'SH'
curl -sS --unix-socket "$KOMBINAT_BUS" -H 'Content-Type: application/json' \
  -d "{\"entrypoint\": \"cli\", \"args\": [\"--json\", \"may\", \"$1\", \"$2\"]}" http://bus/modules/capabilities/run
SH
cat >"$root/state/agents.json" <<'J'
[{"name": "reader", "source": "config", "driver": "claude", "access": "read", "tier": "read", "model": "small", "models": ["big"], "efforts": ["high"], "shares_prompts": false, "found": true},
 {"name": "coder", "source": "config", "driver": "claude", "access": "full", "tier": "exec", "model": "", "models": [], "shares_prompts": true, "found": true},
 {"name": "gone", "source": "discovered", "driver": "codex", "access": "full", "tier": "exec", "found": false, "missing": "codex is not\u001b[31m on PATH"},
 {"name": "probe-write-coder", "source": "probe:config", "driver": "", "access": "full", "tier": "exec", "found": true}]
J
# A fleet before 0.5.0: probes without a check.
printf '[{"id": 1, "agent": "coder", "verdict": "ready", "checked_at": "%s"}]' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$root/state/probes.json"
printf '[modules]\ngrants = ["capabilities:*", "caller:*"]\n' >"$root/config/core.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable capabilities >/dev/null 2>&1
ca() { "$bin" module run capabilities -- "$@"; }
may() { ca --json may "$@"; }

# ---- the question --------------------------------------------------------------------------
expect 0 may coder run
is '"\(.agent) \(.may) \(.state) \(.proof.probe)"' 'coder true verified 1'
expect 0 may coder files.write
is '"\(.may) \(.state) \(.registered) \(.by)"' 'true declared true fleet'
expect 7 may reader files.write
is '"\(.may) \(.state) \(.registered)"' 'false declared false'
[[ $err == *"refused: reader may not files.write"* ]] || fail "a refusal says so: $err"
expect 7 may reader conversation
is '"\(.may) \(.state) \(.registered)"' 'false unknown null'
expect 7 may reader mail.send
is '.state' unknown
expect 0 may reader private
expect 7 may coder private
expect 0 may reader model:big
expect 7 may reader model:huge
expect 7 may nobody run
is '"\(.may) \(.why)"' 'false the fleet has no such agent'
expect 7 may probe-write-coder commands
is '.why' 'the fleet has no such agent'
expect 7 may gone files.write
[[ $out == *"codex is not"* && $out != *$'\e'* && $out != *u001b* ]] || fail "missing: $out"
"$bin" log --action capabilities.refused >"$root/events"
[[ $(grep -c 'nobody may not run' "$root/events") -ge 1 ]] || fail "no event of a refusal"
grep -q 'coder may not run' "$root/events" && fail "a yes was logged as a refusal"

# ---- a fleet with checks ----------------------------------------------------------------------
jq -n --arg t "$(date -u +%Y-%m-%dT%H:%M:%SZ)" '[
  {id: 6, agent: "coder", check: "network", verdict: "pending"},
  {id: 5, agent: "coder", check: "network", verdict: "no", checked_at: $t},
  {id: 4, agent: "coder", check: "write", verdict: "yes", checked_at: $t},
  {id: 3, agent: "reader", check: "write", verdict: "yes", checked_at: $t},
  {id: 2, agent: "coder", check: "smell", verdict: "no", checked_at: $t}]' >"$root/state/probes.json"
expect 0 may coder files.write
is '.state' verified
expect 7 may coder network
is '"\(.state) \(.proof.probe) \(.proof.can)"' 'contradicted 5 false'
expect 7 may reader files.write
is '.state' contradicted

# ---- the human's words -------------------------------------------------------------------------
cat >"$root/config/capabilities.toml" <<'T'
[register]
allow = ["driver:claude=conversation", "reader=tools:cad", "coder=tools", "coder=mail.send", "*=private"]
deny = ["coder=commands"]
[require]
verified = ["files.write", "run"]
T
expect 0 may reader conversation
is '.by' config
expect 7 may gone conversation
expect 0 may reader tools:cad
expect 7 may coder tools:other
is '.state' contradicted
expect 7 may coder commands
is '"\(.by) \(.registered)"' 'config false'
expect 0 may coder mail.send
expect 7 may coder private
expect 0 may coder files.write
expect 7 may coder run
[[ $(jq -r .why <<<"$out") == *require.verified* ]] || fail "must be verified: $out"

# ---- the table, and what it reads -----------------------------------------------------------------
expect 0 ca --json table coder
is '[.agents[0].capabilities[] | select(.may) | .capability] | join(" ")' 'files.read files.write conversation tools:cad mail.send'
is '.problems | length' 0
[[ $out != *hidden-value* ]] || fail "the worker's config leaked"
expect 0 ca table reader
[[ $out == *"model:big"*yes* && $out == *CAPABILITY* ]] || fail "table of one agent: $out"
expect 3 ca table nobody
expect 0 ca table
[[ $(grep -E '^coder ' <<<"$out" | tr -s ' ') == "coder no yes yes+ no ! yes ! tools:cad mail.send" ]] || fail "table: $out"
[[ $out != *$'\e'* ]] || fail "an escape reached the terminal"
grep -vqE '^--json (agents --all|show [a-z-]+|probes --limit 1000)$' "$root/state/calls" && fail "it asked the fleet for more than reading: $(sort -u "$root/state/calls")"

# ---- another module asks -----------------------------------------------------------------------------
expect 0 "$bin" module run caller -- coder files.write
is '"\(.ok) \(.data.exit_code) \(.data.stdout | fromjson | .may)"' 'true 0 true'
expect 0 "$bin" module run caller -- coder network
is '"\(.ok) \(.data.exit_code) \(.data.stdout | fromjson | .may)"' 'true 7 false'

# ---- others that do not answer -------------------------------------------------------------------------
touch "$root/state/broken"
expect 7 may coder files.write
[[ $(jq -r .why <<<"$out") == *"could not be read"* ]] || fail "unread probes: $out"
expect 0 may reader model:big
expect 0 ca --json table
is '.problems | length' 1
rm "$root/state/broken"
"$bin" module disable worker >/dev/null 2>&1
expect 7 may reader tools:cad
is '.state' unknown
expect 0 ca table
[[ $err == *"tool sets:"* ]] || fail "a missing worker is named: $err"
echo '{}' >"$root/state/probes.json"
expect 7 may coder files.write
"$bin" module disable fleet >/dev/null 2>&1
expect 1 may coder files.write
[[ -z $out ]] || fail "no fleet, no answer: $out"
printf '[modules]\ngrants = []\n' >"$root/config/core.toml"
expect 5 may coder files.write
printf '✓ capabilities\n'
