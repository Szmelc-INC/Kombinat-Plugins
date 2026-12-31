#!/usr/bin/env bash
# Workflows tests: standalone, and in the mesh with a supervised engine and a made-up worker.
# Run by the repository's check with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
pid=
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  [[ -z $pid ]] || kill "$pid" 2>/dev/null || true
  wait 2>/dev/null || true
  rm -rf "$root"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_BUS KOMBINAT_EVENTS
fail() { printf '✗ workflows: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/wf" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
sa() { (cd "$here" && env KOMBINAT_DATA="$root/data" "$@"); }
expect 0 "$root/wf" help
expect 2 sa "$root/wf" nope
expect 5 "$root/wf" list
expect 5 env KOMBINAT_CONFIG='{"limits":{"parallel":0}}' "$root/wf" config
expect 0 sa "$root/wf" --json definitions
is '[.data.definitions[] | select(.source == "built-in")] | length' 5
expect 0 sa "$root/wf" definition staged-project
printf '%s' "$out" >"$root/staged.json"
expect 0 sa "$root/wf" validate --file "$root/staged.json"
expect 2 sa "$root/wf" validate --file staged.json
jq '.steps[0].review = "yes"' "$root/staged.json" >"$root/bad.json"
expect 2 sa "$root/wf" save --file "$root/bad.json"
jq '.name = "mine"' "$root/staged.json" >"$root/mine.json"
expect 0 sa "$root/wf" save --file "$root/mine.json"
expect 0 sa "$root/wf" forget mine
expect 3 sa "$root/wf" forget mine
expect 2 sa "$root/wf" definition ../../data
expect 2 sa "$root/wf" create staged-project --set goal=x --start
[[ $err == *directory* ]] || fail "a project without its directory: $err"
expect 2 sa "$root/wf" create staged-project --set nothing=x
expect 7 sa env KOMBINAT_ACTOR=module:other "$root/wf" create research --set task=x --start
expect 0 sa env KOMBINAT_ACTOR=module:other "$root/wf" --json create research --set task=x
is '.data.status' draft
expect 7 sa env KOMBINAT_ACTOR=module:other "$root/wf" start 1
expect 2 sa "$root/api" <<<'nonsense'
expect 2 sa "$root/api" <<<'{"op":"list","typo":1}'
expect 0 sa "$root/api" <<<'{"op":"list"}'
is '.data.waiting' 1

# ---- mesh: defaults, a made-up worker, a project from start to end ---------------------------
mkdir -p "$root/modules" "$root/config" "$root/house"
cp -R "$here" "$root/modules/workflows"
diff <("$bin" --json config show workflows | jq -S .) <("$root/wf" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/wf/config.go disagree"
w=$root/modules/hands
mkdir -p "$w/src" "$w/locales"
cat >"$w/module.json" <<'JSON'
{"name": "hands", "display_name": "Hands", "version": "0.1.0", "description": "Test worker.", "depends": [],
 "provides": {"api": [], "events": [], "capabilities": [], "config": []},
 "entrypoints": {"api": false, "cli": true, "ui": false, "worker": false}, "locales": ["en", "pl"], "log_stdout": false}
JSON
printf '# Hands\n' | tee "$w/MODULE.md" >"$w/ASSERTIONS.md"; printf -- '---\nname: hands\n---\n' >"$w/SKILL.md"
printf 'enabled = true\n' >"$w/config.default.toml"
printf '{"module.hands.title": "H"}' | tee "$w/locales/en.json" >"$w/locales/pl.json"
# A job that names a gate file waits for a stamp until the file is there.
cat >"$w/src/cli.sh" <<'SH'
cd "$KOMBINAT_DATA" || exit 1
shift
case $1 in
  enqueue)
    case " $* " in *" --continue "*) [ ! -e lost ] || { echo 'hands: --continue: the conversation is gone' >&2; exit 4; } ;; esac
    n=$(($(find . -name '*.job' | wc -l) + 1))
    printf '%s ' "$@" >"$n.args"
    cat >"$n.prompt"
    title='' dir=''
    agent=$2
    while [ $# -gt 0 ]; do case $1 in --title) title=$2 ;; --dir) dir=$2 ;; esac; shift; done
    jq -nc --argjson id "$n" --arg title "$title" --arg dir "$dir" --arg agent "$agent" '{id: $id, title: $title, dir: $dir, agent: $agent, state: "queued"}' | tee "$n.job" ;;
  show)
    if [ -n "$(jq -r .dir "$2.job")" ] && [ ! -e stamped ]; then jq -c '.state = "pending_approval" | .approval = 5' "$2.job"; else jq -c '.state = "done"' "$2.job"; fi ;;
  output) jq -nc --arg id "$2" '{output: ("For the human: fine\n\nreport \($id)")}' ;;
  runstamp) # one approval, number 9, that waits until the file run-stamped is there
    state=pending
    [ ! -e run-stamped ] || state=active
    stamp=$(jq -nc --arg state "$state" '{approval: 9, state: $state, until: "2099-01-01T00:00:00Z", max_jobs: 30}')
    case $2 in
      ask) cat >plan; jq -c --argjson stamp "$stamp" '{stamp: $stamp, steps: [.steps[] | {id, cover: "run"}]}' plan ;;
      show) printf '%s\n' "$stamp" ;;
      end) printf '%s ' "$@" >run-ended; echo '{"ended": []}' ;;
    esac ;;
  list) cat ./*.job | jq -sc . ;;
esac
SH
printf '[api]\nport = 0\n[modules]\ngrants = ["workflows:*"]\n' >"$root/config/core.toml"
printf '[agents]\ntext = "thinker"\nfull = "maker"\n[modules]\nworker = "hands"\nnotifications = ""\n[engine]\nrecheck_seconds = 5\n' >"$root/config/workflows.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable workflows >/dev/null 2>&1
run() { "$bin" module run workflows -- --json "$@"; }
expect 0 run create staged-project --title House --dir "$root/house" --set goal='A house' --set keep='The old tree'
serve() { "$bin" serve >>"$root/serve.log" 2>&1 & pid=$!; }
serve
state() { [[ $(run get 1 | jq -r "$1") == "$2" ]]; }
wait_for() { for _ in {1..150}; do "$@" && return 0; sleep 0.2; done; fail "never came: $*; $(run get 1 | jq -c '[.data.status, .data.steps[:2]]'); $(cat "$root/serve.log")"; }
alive() { run status | jq -e .data.engine >/dev/null; }
wait_for alive
[[ ! -e $root/var/modules/hands/1.job ]] || fail "a draft sent a job"
expect 0 run start 1
wait_for state '.data.waits[0].what' stamp
# The run survives a killed core, and its engine ends with it.
kill -9 "$pid"; wait "$pid" 2>/dev/null || true
for _ in {1..50}; do pgrep -f "$root/var/.*workflows-worker" >/dev/null || break; sleep 0.2; done
if pgrep -f "$root/var/.*workflows-worker" >/dev/null; then fail "the engine outlived its core"; fi
serve
hands=$(dirname "$(find "$root/var" -name 1.job)")
jobs_before=$(find "$hands" -name '*.job' | wc -l)
touch "$hands/stamped"
wait_for state '.data.steps[0].status' review
[[ $(find "$hands" -name '*.job' | wc -l) -le $((jobs_before + 1)) ]] || fail "a restart sent the stage again"
grep -q 'The old tree' "$root/house/_kombinat/run-1/HANDOFF.md" || fail "no handoff"
wait_for grep -qs '^report ' "$root/house/_kombinat/run-1/reports/survey.md"
expect 0 run reject 1 survey --note 'Look in the cellar'
second() { state '.data.steps[0] | "\(.status) \(.round)"' 'review 2'; }
wait_for second
grep -lq 'word for word: Look in the cellar' "$hands"/*.prompt || fail "the remarks never reached the agent"
expect 0 run approve 1
wait_for state '.data.steps[1].status' review
expect 0 run approve 1 plan --note 'Go ahead'
wait_for state '.data.steps[2].status' start
"$bin" --json log --action workflows.waiting --tail 20 | jq -e 'any(.[]; .payload.step == "survey" and .payload.what == "review")' >/dev/null || fail "no event for the waiting stage"
if "$bin" --json log --tail 200 | grep -q 'old tree\|the cellar'; then fail "words of the human or a prompt reached the log"; fi
expect 0 run stop 1
is '.data.status' stopped

# Tools and a kept conversation: the flags reach the worker, a lost conversation waits for the human.
cat >"$root/draw.json" <<'JSON'
{"name": "draw", "title": "Draw", "steps": [{"id": "model", "review": true, "tools": "cad", "keep_session": true, "prompt": "Draw a house"}]}
JSON
step2() { [[ $(run get 2 | jq -r '.data.steps[0] | "\(.status) \(.round)"') == "$1" ]]; }
last() { cat "$hands/$(find "$hands" -name '*.job' | wc -l).args"; }
expect 0 run create --file "$root/draw.json"
is '.data.id' 2
is '.data.steps[0].tools' cad
expect 0 run start 2
wait_for step2 'review 1'
[[ $(last) == *"--tools cad --keep-session "* ]] || fail "first round: $(last)"
first=$(find "$hands" -name '*.job' | wc -l)
expect 0 run reject 2 --note 'A red roof'
wait_for step2 'review 2'
[[ $(last) == *"--tools cad --continue $first "* ]] || fail "second round: $(last)"
touch "$hands/lost"
jobs_before=$(find "$hands" -name '*.job' | wc -l)
expect 0 run reject 2 --note 'A blue door'
wait_for step2 'failed 3'
[[ $(run get 2 | jq -r '.data.steps[0].error') == *"the conversation is gone. Trying again starts a new conversation"* ]] || fail "no reason: $(run get 2)"
[[ $(find "$hands" -name '*.job' | wc -l) == "$jobs_before" ]] || fail "a new conversation began by itself"
expect 0 run retry 2
wait_for step2 'review 3'
[[ $(last) == *"--tools cad --keep-session "* ]] || fail "after the retry: $(last)"
expect 0 run stop 2
if [[ -e $hands/plan || -e $hands/run-ended ]]; then fail "an approval of a whole run without the setting"; fi

# One approval for the whole run: asked for once, every job names it, and stop ends it at once.
printf '[gates]\nrun_stamp = true\n' >"$root/config/workflows.local.toml"
kill "$pid"; wait "$pid" 2>/dev/null || true
serve
wait_for alive
rm "$hands/lost"
step3() { [[ $(run get 3 | jq -r "$1") == "$2" ]]; }
jobs_before=$(find "$hands" -name '*.job' | wc -l)
expect 0 run create --file "$root/draw.json"
expect 0 run start 3
wait_for step3 '.data.waits[0] | "\(.what) \(.approval)"' 'stamp 9'
[[ $(find "$hands" -name '*.job' | wc -l) == "$jobs_before" ]] || fail "a job before the approval"
[[ $(jq -c '[.run, .title, .max_jobs, .steps]' "$hands/plan") == '["3","Draw",30,[{"id":"model","title":"model","agent":"thinker","model":"","effort":"","dir":"","tools":"cad"}]]' ]] || fail "what the human is asked: $(cat "$hands/plan")"
touch "$hands/run-stamped"
wait_for step3 '.data.steps[0].status' review
[[ $(last) == *"--tools cad --keep-session --run-stamp 9 --run 3 --step model "* ]] || fail "under the approval: $(last)"
expect 0 run reject 3 --note 'A green door'
wait_for step3 '.data.steps[0] | "\(.status) \(.round)"' 'review 2'
[[ $(last) == *" --run-stamp 9 --run 3 --step model "* ]] || fail "a repeat under the approval: $(last)"
expect 0 run get 3
is '.data.stamp | "\(.state) \(.approval)"' 'active 9'
expect 0 run stop 3
[[ $(cat "$hands/run-ended") == "runstamp end --run 3 "* ]] || fail "stop must end the approval at once"
printf '✓ workflows: standalone, gates, restart, project, tools, conversation and run approval tests passed\n'
