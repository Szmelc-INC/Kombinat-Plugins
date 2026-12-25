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
    n=$(($(find . -name '*.job' | wc -l) + 1))
    cat >"$n.prompt"
    title='' dir=''
    agent=$2
    while [ $# -gt 0 ]; do case $1 in --title) title=$2 ;; --dir) dir=$2 ;; esac; shift; done
    jq -nc --argjson id "$n" --arg title "$title" --arg dir "$dir" --arg agent "$agent" '{id: $id, title: $title, dir: $dir, agent: $agent, state: "queued"}' | tee "$n.job" ;;
  show)
    if [ -n "$(jq -r .dir "$2.job")" ] && [ ! -e stamped ]; then jq -c '.state = "pending_approval" | .approval = 5' "$2.job"; else jq -c '.state = "done"' "$2.job"; fi ;;
  output) jq -nc --arg id "$2" '{output: ("For the human: fine\n\nreport \($id)")}' ;;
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
printf '✓ workflows: standalone, gates, restart and project tests passed\n'
