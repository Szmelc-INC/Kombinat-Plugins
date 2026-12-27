#!/usr/bin/env bash
# Proposals tests: the cli standalone, then the mesh with the fleet and the
# worker: a scheduled tick, fake agents (a canned answer, an answer without
# JSON, an exec agent), the human's verdicts, the feedback in the next pack,
# the denylist, the redaction and a git repository.
# Run by `make modules-test` with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
mods=$(cd "$here/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_CONFIG KOMBINAT_BUS KOMBINAT_ACTOR
fail() {
  printf '✗ proposals: %s\n' "$*" >&2
  exit 1
}
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}

# ---- standalone ----------------------------------------------------------------------
(cd "$here" && go vet ./... && go test ./... >/dev/null) || fail "go vet / go test"
(cd "$here" && CGO_ENABLED=0 go build -o "$root/pr" ./src/cli)
pr() { (cd "$here" && KOMBINAT_DATA="$root/sa" "$root/pr" "$@"); }
expect 0 pr help
expect 0 pr add "Standalone idea" --category build --tag "Two Words"
[[ $out == "proposal 1 (new, build): Standalone idea" ]] || fail "add: $out"
KOMBINAT_ACTOR=claude expect 7 pr approve 1
KOMBINAT_ACTOR=claude expect 0 pr --json add "An agent's idea" --category wild
[[ $(jq -r .proposed_by <<<"$out") == claude ]] || fail "agent add: $out"
expect 2 pr reject 2 --reason no
expect 0 pr reject 2 --reason "not this year"
expect 0 pr purge 2
expect 3 pr show 2
[[ $err == *"was purged"*"not this year"* ]] || fail "purged show: $err"
expect 5 pr propose
[[ $err == *"module bus"* ]] || fail "propose without a bus: $err"
[[ $(stat -c %a "$root/sa/proposals.json") == 600 ]] || fail "state file mode"
expect 5 env KOMBINAT_CONFIG='{"gates": {"agent_tiers": ["root"]}}' "$root/pr" list
# a project directory: absolute or ~/, checked in shape only; edit --project "" clears it
KOMBINAT_ACTOR=claude expect 7 pr add "Agent project" --category build --project /srv/x
expect 2 pr add "Relative project" --category build --project some/dir
[[ $err == *"absolute, clean path"* ]] || fail "relative project: $err"
# shellcheck disable=SC2088 # the literal ~/ is the input under test
expect 0 pr --json add "Project idea" --category build --project "~/src/app"
[[ $(jq -r .project <<<"$out") == "$HOME/src/app" ]] || fail "home-relative project: $out"
pid=$(jq -r .id <<<"$out")
expect 0 pr show "$pid"
[[ $out == *"project     ~/src/app"* ]] || fail "show project: $out"
expect 0 pr --json edit "$pid" --project ""
[[ $(jq -r '"\(.proposal.project)|\(.changes.project.before)"' <<<"$out") == "|$HOME/src/app" ]] || fail "clear project: $out"

# ---- mesh ------------------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config" "$root/secrets" "$root/projects"
for m in fleet worker proposals; do cp -R "$mods/$m" "$root/modules/$m"; done
core_cfg=$("$bin" --json config show proposals)
for k in lenses proposer modules gates pack keep categories; do
  diff <(jq -S ".$k" <<<"$core_cfg") <("$root/pr" config | jq -S ".$k") >/dev/null || fail "config.default.toml and the Go defaults disagree on $k"
done
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
for m in fleet worker proposals; do "$bin" module enable "$m" >/dev/null 2>&1; done
printf '[modules]\ngrants = ["worker:*", "fleet:*", "proposals:*"]\n' >"$root/config/core.toml"

# the canned answer: two good items, a repeat, a bad category, one over the count
cat >"$root/answer.json" <<'EOF'
Here are my ideas:
```json
{"proposals": [
 {"title": "Sound of the event log", "summary": "Turn a day of events into a short piece of music.", "why": "The log is never looked at.", "first_step": "Map actions to notes.", "category": "art", "horizon": "new", "effort": "S", "impact": 2, "agent_hint": "code", "tags": ["sound"], "sources": ["log"], "project": "/etc"},
 {"title": "A glitch gallery made of the log!", "summary": "s", "why": "w", "first_step": "f", "category": "art", "horizon": "new", "effort": "S", "impact": 2},
 {"title": "Cook dinner", "summary": "s", "why": "w", "first_step": "f", "category": "cooking", "horizon": "new", "effort": "S", "impact": 1},
 {"title": "Revive the forgotten app", "summary": "Ship the smallest release of app.", "why": "It was close.", "first_step": "Run its tests.", "category": "upkeep", "horizon": "continue", "effort": "M", "impact": 3, "agent_hint": "code", "sources": ["projects/app"], "project": "app"},
 {"title": "One more beyond the count", "summary": "s", "why": "w", "first_step": "f", "category": "wild", "horizon": "new", "effort": "S", "impact": 1}
]}
```
EOF
cat >"$root/config/fleet.toml" <<EOF
[[agents]]
name = "fake"
command = ["cat", "$root/answer.json"]
tier = "read"

[[agents]]
name = "nojson"
command = ["echo", "I have no ideas today."]
tier = "read"

[[agents]]
name = "boss"
command = ["cat"]
tier = "exec"
EOF
# sources: a file with a secret-looking line, a denied file, a git repository
printf '# Root notes\napi_key = SHOULDNOTLEAK123\nThe plain line stays.\n' >"$root/NOTES.md"
printf 'TOPSECRETVALUE\n' >"$root/secrets/token-x"
ln -s "$root/secrets/token-x" "$root/innocent.md"
if command -v git >/dev/null; then
  git -c init.defaultBranch=main init -q "$root/projects/app"
  printf '# App\nA tiny app for the test.\n' >"$root/projects/app/README.md"
  git -C "$root/projects/app" add README.md
  GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid \
    git -C "$root/projects/app" commit -q -m "first commit of app"
fi
cat >"$root/config/proposals.toml" <<EOF
[proposer]
agent = "fake"
count = 2
every_hours = 1
seed = 7

[modules]
tasks = ""

[pack]
project_roots = ["$root/projects"]

[[pack.files]]
path = "NOTES.md"

[[pack.files]]
path = "secrets/token-x"

[[pack.files]]
path = "innocent.md"
EOF
run() { "$bin" module run proposals -- "$@"; }
wk() { "$bin" module run worker -- "$@"; }

expect 0 run add "Glitch gallery made of the log" --category art --summary "Events as glitch art."
expect 0 run --json tick
[[ $(jq -r .started <<<"$out") == 1 ]] || fail "a due tick starts run 1: $out"
expect 0 run --json tick
[[ $(jq -r .why <<<"$out") == "run 1 is still thinking" ]] || fail "second tick: $out"
expect 4 run propose
expect 0 run --json run 1
[[ $(jq -r '"\(.status):\(.job):\(.agent):\(.lenses | length)"' <<<"$out") == "thinking:1:fake:3" ]] || fail "run 1: $out"
manifest=$out
[[ $(jq -r '.manifest[] | select(.name | endswith("secrets/token-x")) | .note' <<<"$manifest") == refused* ]] || fail "denied file: $manifest"
[[ $(jq -r '.manifest[] | select(.name | endswith("innocent.md")) | .note' <<<"$manifest") == refused* ]] || fail "link to a denied file: $manifest"
[[ $(jq -r '.manifest[] | select(.name == "log") | .items' <<<"$manifest") -gt 0 ]] || fail "log digest: $manifest"
prompt=$(wk --json show 1 | jq -r .prompt)
[[ $prompt == *"<<<DATA feedback"*"Glitch gallery made of the log"* ]] || fail "feedback block"
[[ $prompt == *"The plain line stays."* && $prompt != *SHOULDNOTLEAK123* ]] || fail "redaction of NOTES.md"
[[ $prompt != *TOPSECRETVALUE* ]] || fail "a denied file reached the pack"
[[ $prompt == *"proposals 0.2.0"* ]] || fail "module list: $(grep -c . <<<"$prompt") lines"
if command -v git >/dev/null; then
  [[ $prompt == *"## app ("*"first commit of app"*"A tiny app for the test."* ]] || fail "git repository digest"
  [[ $prompt == *"and project ("* ]] || fail "the prompt asks for no project"
  expect 0 run --json run 1
  [[ $(jq -r '.projects | join(",")' <<<"$out") == "$root/projects/app" ]] || fail "run 1 projects: $out"
fi
(($(printf %s "$prompt" | wc -c) <= 12000)) || fail "pack over the worker's cap"
[[ $(wk --json show 1 | jq -r .requested_by) == module:proposals ]] || fail "job requester"

expect 0 wk run --once
expect 0 run --json list
[[ $(jq -r '[.[] | "\(.id):\(.proposed_by):\(.category)"] | join(",")' <<<"$out") == "3:proposer:upkeep,2:proposer:art,1:cli:art" ]] || fail "kept proposals: $out"
expect 0 run --json run 1
[[ $(jq -r '"\(.status):\(.kept | join("+")):\(.skipped | length)"' <<<"$out") == "done:2+3:3" ]] || fail "run 1 done: $out"
reasons=$(jq -r '[.skipped[].reason] | join("|")' <<<"$out")
[[ $reasons == *"repeats proposal 1"* && $reasons == *cooking* && $reasons == *"over the 2 asked for"* ]] || fail "skip reasons: $reasons"
if command -v git >/dev/null; then
  expect 0 run --json show 3
  [[ $(jq -r .project <<<"$out") == "$root/projects/app" ]] || fail "an agent's project resolves to the listed repository: $out"
  expect 0 run --json show 2
  [[ $(jq -r '"\(.project)|\(.history[0].data.project_dropped)"' <<<"$out") == "|/etc: not a repository the pack named" ]] || fail "an unlisted project is dropped and noted: $out"
fi
expect 0 run --json sync
[[ $(jq -r .checked <<<"$out") == 0 ]] || fail "a finished run is not read twice: $out"

# runs by hand: tiers, unknown agents, an answer without JSON
expect 7 run propose --agent boss
[[ $err == *"tier \"exec\""* ]] || fail "exec agent: $err"
expect 3 run propose --agent nobody
expect 0 run --json propose --agent nojson --count 1 --focus "the weekend"
[[ $(jq -r '"\(.id):\(.status):\(.focus)"' <<<"$out") == "2:thinking:the weekend" ]] || fail "run 2: $out"
expect 0 wk run --once
expect 0 run --json run 2
[[ $(jq -r '"\(.status):\(.error)"' <<<"$out") == "failed:the answer holds no JSON object with proposals" ]] || fail "run 2 failed: $out"

# the human's verdicts and what the proposer learns
expect 2 run reject 2
[[ $err == *"say why"* ]] || fail "reject without a reason: $err"
expect 0 run reject 2 --reason "music is not my thing"
expect 0 run approve 3
expect 0 run edit 3 --impact 5 --title "Revive the forgotten app, gently"
expect 0 run --json show 3
[[ $(jq -r '"\(.original.title):\(.impact):\(.status)"' <<<"$out") == "Revive the forgotten app:5:approved" ]] || fail "edit keeps the original: $out"
expect 0 run purge 2
expect 0 run --json pack --count 2
pk=$(jq -r .prompt <<<"$out")
[[ $pk == *"music is not my thing"* && $pk == *"title: Revive the forgotten app → Revive the forgotten app, gently"* && $pk == *"- Sound of the event log"* ]] || fail "feedback in the next pack"
expect 0 run --json status
[[ $(jq -r '"\(.counts.new):\(.counts.approved):\(.purged)"' <<<"$out") == "1:1:1" ]] || fail "status: $out"

# the log: one event per action, no pack and no answer
log=$("$bin" --json log --action proposals)
[[ $(jq -r '[.[].action] | join(",")' <<<"$log") == "proposals.added,proposals.run.started,proposals.added,proposals.added,proposals.run.done,proposals.run.started,proposals.run.failed,proposals.rejected,proposals.approved,proposals.edited,proposals.purged" ]] ||
  fail "events: $(jq -r '[.[].action] | join(",")' <<<"$log")"
[[ $(jq -r '[.[] | select(.action == "proposals.rejected")][0].payload.reason' <<<"$log") == "music is not my thing" ]] || fail "reject payload"
if "$bin" --json log | grep -q -e '<<<DATA' -e 'I have no ideas today' -e 'Map actions to notes'; then fail "a pack or an answer reached the log"; fi

# the worker's caps: its prompt cap bounds the pack, a stamped tier is refused
printf '[queue]\nprompt_max_bytes = 4000\n' >"$root/config/worker.toml"
expect 0 run --json pack --count 2
[[ $(jq -r '"\(.limit):\(.bytes <= 4000)"' <<<"$out") == "4000:true" ]] || fail "worker cap: $(jq -c '{limit, bytes}' <<<"$out")"
printf '[gate]\ntiers = ["read", "exec"]\n' >"$root/config/worker.toml"
expect 7 run propose --agent fake
[[ $err == *"stamps tier \"read\""* ]] || fail "gated tier: $err"
rm "$root/config/worker.toml"

# a scheduled tick waits for the interval
expect 0 run --json tick
[[ $(jq -r .why <<<"$out") == "the last run started at"* ]] || fail "tick within the interval: $out"
echo "✓ proposals"
