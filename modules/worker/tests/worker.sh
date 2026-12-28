#!/usr/bin/env bash
# Worker tests: standalone, then the mesh with the tasks and approvals modules
# (gate, claim, task sync), limits, cancel, abandoned jobs and the supervised
# loop under kombinat serve. Run by `make modules-test` with KOMBINAT_BIN set
# to the built core; the throwaway server binds 127.0.0.1 only.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
mods=$(cd "$here/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
proj=$(mktemp -d) # a human's projects, outside the Kombinat root
server_pid=""
cleanup() {
  if [[ -n $server_pid ]]; then kill "$server_pid" 2>/dev/null || true; fi
  rm -rf "$root" "$proj"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_CONFIG KOMBINAT_BUS
fail() {
  printf '✗ worker: %s\n' "$*" >&2
  if [[ -f $root/serve.log ]]; then sed 's/^/   serve: /' "$root/serve.log" >&2; fi
  exit 1
}
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
run() { "$bin" module run worker -- "$@"; }
job() { run --json show "$1" | jq -r ".$2"; }

# ---- standalone ----------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/wk" ./src/cli)
expect 0 "$root/wk" help
expect 5 "$root/wk" list
mkdir -p "$root/sa"
agents='{"agents": [{"name": "echo", "command": ["cat"], "tier": "read"}, {"name": "gated", "command": ["cat"], "tier": "exec"}]}'
sa() { KOMBINAT_DATA="$root/sa" KOMBINAT_CONFIG=$agents "$root/wk" "$@"; }
expect 3 sa enqueue nobody --prompt hi
expect 2 sa enqueue echo --prompt '   '
expect 2 sa enqueue echo
expect 5 sa enqueue gated --prompt hi
[[ $err == *"modules.call"* ]] || fail "a gated tier without a bus must name the grant: $err"
expect 0 sa enqueue echo --prompt 'hello api_key=SECRETVALUE'
[[ $out == *"[redacted]"* && $out != *SECRETVALUE* ]] || fail "the title must be redacted: $out"
expect 0 sa run --once
expect 0 sa output 1
[[ $out == "hello api_key=[redacted]" ]] || fail "standalone answer: $out"
expect 5 env KOMBINAT_CONFIG='{"agents": [{"name": "x", "command": ["cat"], "tier": "read", "pass_env": ["GITHUB_TOKEN"]}]}' KOMBINAT_DATA="$root/sa" "$root/wk" list
expect 5 env KOMBINAT_CONFIG='{"limits": {"max_parallel": 0}}' KOMBINAT_DATA="$root/sa" "$root/wk" list

# ---- mesh: worker, tasks and approvals ---------------------------------------------
mkdir -p "$root/modules" "$root/config"
for m in worker tasks approvals; do cp -R "$mods/$m" "$root/modules/$m"; done
core_cfg=$("$bin" --json config show worker)
for k in limits run queue gate tasks redact fleet workdir agents; do
  diff <(jq -S ".$k" <<<"$core_cfg") <("$root/wk" config | jq -S ".$k") >/dev/null || fail "config.default.toml and the Go defaults disagree on $k"
done
cat >"$root/config/worker.toml" <<'EOF'
[limits]
max_parallel = 4
per_agent = 1
[run]
poll_ms = 100
[[agents]]
name = "echo"
command = ["cat"]
tier = "read"
[[agents]]
name = "shout"
command = ["tr", "a-z", "A-Z"]
tier = "exec"
[[agents]]
name = "broken"
command = ["sh", "-c", "echo 'boom password=hunter2' >&2; exit 3"]
tier = "read"
[[agents]]
name = "nap"
command = ["sh", "-c", "sleep 1; cat"]
tier = "read"
[[agents]]
name = "slow"
command = ["sleep", "30"]
tier = "read"
timeout_seconds = 1
[[agents]]
name = "hang"
command = ["sleep", "30"]
tier = "read"
[[agents]]
name = "env"
command = ["env"]
tier = "read"
EOF
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
for m in worker tasks approvals; do "$bin" module enable "$m" >/dev/null 2>&1; done

expect 5 run enqueue shout --prompt hi
[[ $err == *"modules.call"* ]] || fail "ungranted gate: $err"
printf '[modules]\ngrants = ["worker:*"]\n' >"$root/config/core.toml"

expect 0 run agents
[[ $out == *"shout"*"exec (approval)"* ]] || fail "agents: $out"

# a read job: answer stored, events carry its hash only
expect 0 run --json enqueue echo --prompt 'plain words'
[[ $(jq -r .state <<<"$out") == queued ]] || fail "read job state: $out"
expect 0 run run --once
expect 0 run output 1
[[ $out == "plain words" ]] || fail "answer: $out"
log=$("$bin" --json log --action worker --subject job/1)
[[ $(jq -r '[.[].action] | join(",")' <<<"$log") == "worker.enqueued,worker.started,worker.done" ]] || fail "events of job 1: $log"
[[ $(jq -r '.[-1].payload.output_sha256' <<<"$log") == "$(printf 'plain words' | sha256sum | cut -d' ' -f1)" ]] || fail "done event hash: $log"
if grep -q 'plain words' <<<"$(jq -c '[.[] | select(.action == "worker.done")]' <<<"$log")"; then fail "the answer leaked into an event"; fi

# the adapter's environment is minimal
expect 0 run enqueue env --prompt x
expect 0 run run --once
expect 0 run output 2
[[ $out == *KOMBINAT_JOB=2* && $out == *KOMBINAT_WORKDIR=* ]] || fail "adapter env: $out"
if grep -Eq '^KOMBINAT_(CONFIG|BUS|DATA|EVENTS|ACTOR)=' <<<"$out"; then fail "core variables reached the adapter: $out"; fi
wd=$(grep '^KOMBINAT_WORKDIR=' <<<"$out" | cut -d= -f2-)
[[ ! -e $wd ]] || fail "work dir $wd must be removed"
if "$bin" --json log --tail 100 | grep -q 'KOMBINAT_WORKDIR='; then fail "a printed answer reached the log (log_stdout)"; fi

# failure: exit code, redacted stderr tail
expect 0 run enqueue broken --prompt x
expect 0 run run --once
[[ $(job 3 state) == failed && $(job 3 exit_code) == 3 ]] || fail "broken job: $(run --json show 3)"
[[ $(job 3 error) == *"code 3"*"[redacted]"* && $(job 3 stderr_tail) != *hunter2* ]] || fail "broken job error: $(run --json show 3)"

# timeout kills the group
expect 0 run enqueue slow --prompt x
expect 0 run run --once
[[ $(job 4 error) == "time limit exceeded (1 s)" ]] || fail "timeout: $(run --json show 4)"

# the gate: exec waits for a stamp, the claim spends it
expect 0 run --json enqueue shout --prompt 'make me loud'
[[ $(jq -r .state <<<"$out") == pending_approval ]] || fail "gated job: $out"
ap=$(jq -r .approval <<<"$out")
expect 0 run run --once
[[ $(job 5 state) == pending_approval ]] || fail "a gated job ran without a stamp"
expect 0 "$bin" module run approvals -- approve "$ap"
expect 0 run run --once
[[ $(job 5 state) == "done" ]] || fail "stamped job: $(run --json show 5)"
expect 0 run output 5
[[ $out == "MAKE ME LOUD" ]] || fail "stamped answer: $out"
[[ $("$bin" module run approvals -- --json show "$ap" | jq -r .data.request.state) == claimed ]] || fail "the approval must be claimed"
expect 0 run --json enqueue shout --prompt 'no'
ap=$(jq -r .approval <<<"$out")
expect 0 "$bin" module run approvals -- reject "$ap" --reason 'not now'
expect 0 run run --once
[[ $(job 6 state) == cancelled && $(job 6 error) == *rejected* ]] || fail "rejected job: $(run --json show 6)"

# tasks: prompt from the task, status follows the job, one active job per task
expect 0 "$bin" module run tasks -- --json add 'Say hi' --status planned
tid=$(jq -r .data.task.id <<<"$out")
expect 0 run enqueue nap --task "$tid"
[[ $("$bin" module run tasks -- --json show "$tid" | jq -r .data.task.status) == queued ]] || fail "task must be queued"
expect 4 run enqueue echo --task "$tid"
expect 3 run enqueue echo --task 999
expect 0 run run --once
[[ $("$bin" module run tasks -- --json show "$tid" | jq -r .data.task.status) == "done" ]] || fail "task must be done"
expect 0 run output 7
[[ $out == *"# Task"*"Say hi"* ]] || fail "task prompt: $out"

# limits: per_agent 1 runs two nap jobs one after the other
expect 0 run enqueue nap --prompt one
expect 0 run enqueue nap --prompt two
expect 0 run enqueue echo --prompt three --priority 5
expect 0 run status
[[ $out == *"job 9 (nap): agent nap runs"* ]] || fail "status must say why job 9 waits: $out"
expect 0 run run --once
order=$("$bin" --json log --action worker --tail 50 | jq -r '[.[] | select(.subject == "job/8" or .subject == "job/9" or .subject == "job/10") | select(.action == "worker.started" or .action == "worker.done") | "\(.action | ltrimstr("worker."))-\(.subject | ltrimstr("job/"))"] | join(" ")')
[[ $order == "started-10 started-8 "* ]] || fail "priority must start job 10 first: $order"
[[ $order == *"done-8"*"started-9"* ]] || fail "per_agent must start job 9 after job 8 ended: $order"

# cancel: a queued job at once; a finished one is a conflict
expect 0 run enqueue echo --prompt later
expect 0 run cancel 11 --reason 'changed my mind'
[[ $(job 11 state) == cancelled && $(job 11 error) == *"changed my mind"* ]] || fail "cancel: $(run --json show 11)"
expect 4 run cancel 1
expect 3 run show 99

# abandoned: a running job of a dead worker fails; one of a live worker stays
data=$root/var/modules/worker
expect 0 run enqueue echo --prompt orphan
expect 0 run enqueue echo --prompt kept
jq '(.jobs[] | select(.id == 12)) |= (.state = "running" | .worker = "w-dead")
  | (.jobs[] | select(.id == 13)) |= (.state = "running" | .worker = "w-live")' "$data/jobs.json" >"$data/jobs.json.new"
mv "$data/jobs.json.new" "$data/jobs.json"
touch "$data/run/w-live.alive"
expect 0 run run --once
[[ $(job 12 state) == failed && $(job 12 error) == *"abandoned: worker w-dead"* ]] || fail "abandoned: $(run --json show 12)"
[[ $(job 13 state) == running ]] || fail "a live worker's job was touched: $(run --json show 13)"
"$bin" --json log --action worker.failed --subject job/12 | jq -e '.[-1].payload.abandoned == true' >/dev/null || fail "abandoned event"
rm "$data/run/w-live.alive"

# ---- the supervised loop under kombinat serve --------------------------------------
printf '[api]\nport = 0\n' >"$root/config/core.local.toml"
"$bin" serve >"$root/serve.log" 2>&1 &
server_pid=$!
for ((step = 0; step < 100; step++)); do
  [[ -s $root/var/run/api.json ]] && break
  kill -0 "$server_pid" 2>/dev/null || fail "server exited early"
  sleep 0.1
done
expect 0 run --json enqueue shout --prompt 'from the loop'
ap=$(jq -r .approval <<<"$out")
expect 0 "$bin" module run approvals -- approve "$ap"
for ((step = 0; step < 100; step++)); do
  [[ $(job 14 state) == "done" ]] && break
  sleep 0.1
done
[[ $(job 14 state) == "done" ]] || fail "the supervised worker did not run job 14: $(run --json show 14); $(cat "$root/var/log/modules/worker.log" 2>/dev/null)"
[[ $(job 14 worker) =~ ^w[0-9]+$ ]] || fail "worker name: $(job 14 worker)"
expect 0 run status
[[ $out == "workers: w"* ]] || fail "status must list the live worker: $out"
expect 0 run enqueue hang --prompt x
for ((step = 0; step < 50; step++)); do
  [[ $(job 15 state) == running ]] && break
  sleep 0.1
done
expect 0 run cancel 15
for ((step = 0; step < 50; step++)); do
  [[ $(job 15 state) == cancelled ]] && break
  sleep 0.1
done
[[ $(job 15 state) == cancelled && $(job 15 error) == "stopped by cli" ]] || fail "cancel of a running job: $(run --json show 15)"
kill -TERM "$server_pid"
wait "$server_pid" || fail "server exited non-zero on SIGTERM"
server_pid=""

# ---- the fleet registry: snapshots, per-job values, a chosen directory ----------------
# Until now no fleet module was installed, so every agent came from the worker's list.
cp -R "$mods/fleet" "$root/modules/fleet"
"$bin" module enable fleet >/dev/null 2>&1 || fail "enable fleet"
printf '[modules]\ngrants = ["worker:*", "fleet:*"]\n' >"$root/config/core.toml"
mkdir -p "$root/fakebin" "$proj/app"
proj=$(cd "$proj" && pwd -P)
echo mine >"$proj/app/keep.txt"
# a fake claude: leaves a file and answers with where it ran and its flags
cat >"$root/fakebin/claude" <<'EOF'
#!/bin/sh
cat >/dev/null
echo made >made.txt
printf '%s|' "$(pwd)" "$@"
EOF
chmod 755 "$root/fakebin/claude"
export PATH="$root/fakebin:$PATH"
cat >"$root/config/fleet.toml" <<'EOF'
[[agents]]
name = "coder"
driver = "claude"
access = "full"
tier = "exec"
model = "sonnet"
models = ["opus"]
efforts = ["high"]
[[agents]]
name = "plain"
driver = "echo"
tier = "read"
EOF
printf '[workdir]\nroots = ["%s"]\n[gate]\ntiers = []\n' "$proj" >"$root/config/worker.local.toml"

expect 0 run --json enqueue plain --prompt 'from the registry'
fid=$(jq -r .id <<<"$out")
[[ $(jq -r .source <<<"$out") == fleet:config && $(jq -r '.command[0]' <<<"$out") == */fleet/adapters/echo.sh ]] || fail "fleet agent snapshot: $out"
expect 0 run run --once
[[ $(job "$fid" state) == "done" && $(run output "$fid") == "from the registry" ]] || fail "fleet agent run: $(run --json show "$fid")"
expect 3 run enqueue nobody --prompt hi
[[ $err == *"fleet registry"* ]] || fail "the fleet's not-found is final: $err"
expect 3 run enqueue shout --prompt hi # only in the worker's list: the fleet answered, so it is not used
# a disabled fleet cannot answer: the worker's own list stands in
"$bin" module disable fleet >/dev/null 2>&1 || fail "disable fleet"
expect 0 run --json enqueue echo --prompt 'own list'
[[ $(jq -r .source <<<"$out") == worker && $err == *"did not answer"* ]] || fail "fallback with the fleet disabled: $out; $err"
expect 0 run cancel "$(jq -r .id <<<"$out")"
"$bin" module enable fleet >/dev/null 2>&1 || fail "enable fleet"
expect 2 run enqueue coder --prompt x --model haiku
[[ $err == *"allowed: opus"* ]] || fail "model allow-list: $err"
expect 2 run enqueue plain --prompt x --model opus
expect 2 run enqueue plain --prompt x --dir "$proj/app"
expect 5 run enqueue coder --prompt x --dir "$root"
expect 5 run enqueue coder --prompt x --dir /
expect 2 run enqueue coder --prompt x --dir app

# gate.tiers is empty, yet a job in a chosen directory waits for a stamp
ln -s "$proj/app" "$proj/link"
expect 0 run --json enqueue coder --prompt 'build it' --model opus --effort high --dir "$proj/link"
cid=$(jq -r .id <<<"$out")
ap=$(jq -r .approval <<<"$out")
[[ $(jq -r .state <<<"$out") == pending_approval && $(jq -r .dir <<<"$out") == "$proj/app" ]] || fail "dir job: $out"
[[ $(jq -c '.command[1:]' <<<"$out") == '["--access","full","--model","opus","--effort","high"]' ]] || fail "one flag each: $out"
detail=$("$bin" module run approvals -- --json show "$ap" | jq -r .data.request.detail)
[[ $detail == *"directory: $proj/app"* && $detail == *'"--model","opus"'* ]] || fail "the stamp must show the directory and command: $detail"
# a later change in the fleet changes nothing that was stamped
sed -i 's/models = \["opus"\]/models = ["haiku"]/; s/model = "sonnet"/model = "haiku"/' "$root/config/fleet.toml"
expect 0 "$bin" module run approvals -- approve "$ap"
expect 0 run run --once
[[ $(job "$cid" state) == "done" ]] || fail "dir job: $(run --json show "$cid")"
[[ $(run output "$cid") == "$proj/app|-p|--no-session-persistence|--dangerously-skip-permissions|--model|opus|--effort|high|" ]] || fail "dir job ran as: $(run output "$cid")"
[[ $(cat "$proj/app/keep.txt") == mine && -f $proj/app/made.txt ]] || fail "the chosen directory must stay as the agent left it"
pl=$("$bin" --json log --action worker.enqueued | jq -c --argjson id "$cid" 'map(select(.payload.job == $id))[0].payload')
[[ $(jq -r '"\(.dir):\(.model):\(.source)"' <<<"$pl") == "$proj/app:opus:fleet:config" ]] || fail "enqueued payload: $pl"
# a directory swapped after the stamp is refused at claim
expect 0 run --json enqueue coder --prompt again --dir "$proj/link"
sid=$(jq -r .id <<<"$out")
expect 0 "$bin" module run approvals -- approve "$(jq -r .approval <<<"$out")"
mkdir "$proj/other"
mv "$proj/app" "$proj/app.old"
ln -s "$proj/other" "$proj/app"
expect 0 run run --once
[[ $(job "$sid" state) == failed && $(job "$sid" error) == *"changed since the job was queued"* ]] || fail "swapped dir: $(run --json show "$sid")"
[[ ! -e $proj/other/made.txt ]] || fail "the swapped directory was used"
printf '✓ worker: standalone, gate, tasks, limits, cancel, abandoned, supervised loop and fleet tests passed\n'
