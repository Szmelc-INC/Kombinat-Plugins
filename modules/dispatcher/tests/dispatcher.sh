#!/usr/bin/env bash
# Dispatcher tests: the cli standalone, then the mesh with the fleet, the
# worker, the proposals and the schedule: the pick and its parts, catalog
# entries the fleet cannot take, a retry on another agent under the same id,
# an agent the caller chose, waiting and blocking, cancel, the schedule
# sending through the dispatcher, and the events.
# Run by `make modules-test` with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
mods=$(cd "$here/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1 TZ=UTC
unset KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_CONFIG KOMBINAT_BUS KOMBINAT_ACTOR
fail() {
  printf '✗ dispatcher: %s\n' "$*" >&2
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
(cd "$here" && CGO_ENABLED=0 go build -o "$root/dp" ./src/cli)
dp() { (cd "$here" && KOMBINAT_DATA="$root/sa" "$root/dp" "$@"); }
expect 0 dp help
expect 0 dp list
[[ $out == "no dispatches" ]] || fail "empty list: $out"
expect 5 dp enqueue auto --prompt "Say hi"
[[ $err == *"module bus"* ]] || fail "enqueue without a bus: $err"
expect 4 dp enqueue auto --prompt "Fix the build" --hint code
[[ $err == *"changes files"* ]] || fail "code work is held: $err"
expect 4 dp enqueue auto --prompt "Call mum" --hint human
expect 2 dp enqueue auto --prompt "x" --dir /tmp
[[ $err == *"needs full"* ]] || fail "a dir goes with work that changes files: $err"
expect 2 dp enqueue auto --prompt "x" --hint code --dir tmp
KOMBINAT_ACTOR=module:schedule expect 7 dp enqueue auto --prompt "x" --hint code --dir /tmp
[[ $err == *"gates.dir_actors"* ]] || fail "a module gives no dir unless listed: $err"
KOMBINAT_ACTOR=module:schedule KOMBINAT_CONFIG='{"gates": {"dir_actors": ["module:schedule"]}}' expect 5 dp enqueue auto --prompt "x" --hint code --dir /tmp
[[ $err == *"module bus"* ]] || fail "a listed actor passes the gate: $err"
expect 2 dp enqueue auto --prompt "x" --stdin
expect 2 dp enqueue auto --prompt "x" --size XXL
expect 2 dp enqueue auto --prompt "x" --role code --hint write
expect 3 dp show 1
KOMBINAT_ACTOR=claude expect 7 dp tick
expect 5 env KOMBINAT_CONFIG='{"retry": {"max_attempts": 0}}' "$root/dp" list
expect 5 env KOMBINAT_CONFIG='{"catalog": [{"id": "auto-x", "agent": "x", "tier": 1, "tools": "none", "where": "cloud"}]}' "$root/dp" list
expect 5 env KOMBINAT_CONFIG='{"weights": {"luck": 1}}' "$root/dp" list

# ---- mesh ------------------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config"
for m in fleet worker proposals schedule dispatcher; do cp -R "$mods/$m" "$root/modules/$m"; done
core_cfg=$("$bin" --json config show dispatcher)
diff <(jq -S . <<<"$core_cfg") <("$root/dp" config | jq -S .) >/dev/null || fail "config.default.toml and the Go defaults disagree: $(diff <(jq -S . <<<"$core_cfg") <("$root/dp" config | jq -S .) | head -20)"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
for m in fleet worker proposals schedule dispatcher; do "$bin" module enable "$m" >/dev/null 2>&1; done
printf '[modules]\ngrants = ["worker:*", "fleet:*", "proposals:*", "schedule:*", "dispatcher:*"]\n' >"$root/config/core.toml"
# bad fails every job and wins the first pick (a tie goes by name); good answers;
# ghost is not installed; claude is known to the catalog but lists no models.
cat >"$root/config/fleet.toml" <<'EOF'
[[agents]]
name = "bad"
command = ["false"]
tier = "read"
[[agents]]
name = "good"
command = ["cat"]
tier = "read"
[[agents]]
name = "ghost"
command = ["kombinat-no-such-program"]
tier = "read"
[[agents]]
name = "claude"
command = ["cat"]
tier = "read"
[[agents]]
name = "echo"
driver = "echo"
tier = "read"
EOF
run() { "$bin" module run dispatcher -- "$@"; }
runin() { "$bin" module run --stdin dispatcher -- "$@"; }
wk() { "$bin" module run worker -- "$@"; }

expect 0 run --json pick
pick=$out
[[ $(jq -r '"\(.pick.agent):\(.pick.entry):\(.pick.required_tier)"' <<<"$pick") == "bad:auto-bad:3" ]] || fail "pick: $pick"
why() { jq -r --arg e "$1" '.pick.candidates[] | select(.entry == $e) | .why // "ok"' <<<"$pick"; }
[[ $(why auto-good) == ok ]] || fail "good is a candidate: $pick"
[[ $(why auto-ghost) == *"not on PATH"* ]] || fail "ghost is missing: $(why auto-ghost)"
[[ $(why auto-echo) == "a test agent" ]] || fail "echo is a test agent: $(why auto-echo)"
[[ $(why claude-sonnet-medium) == "params: model sonnet is not in the agent's models (fleet)" ]] || fail "catalog params: $(why claude-sonnet-medium)"
[[ $(why auto-claude) == ok ]] || fail "claude gets an automatic entry: $(why auto-claude)"
[[ $(jq -r '.pick.parts | keys | join(",")' <<<"$pick") == "cost,fit,good_at,headroom" ]] || fail "parts: $pick"
expect 0 run pick --role chat --complexity 1
[[ $out == "role chat, complexity 1, needs none → tier 1;"* ]] || fail "pick text: $out"
expect 4 run pick --role code --needs full
expect 4 run pick --agent nobody-here

# A failed job goes to another agent under the same dispatch id, one tier stronger.
expect 0 runin --json enqueue auto --stdin --title "Write the guide" --size M <<<"Write a short guide."
[[ $(jq -r '"\(.id):\(.state):\(.agent):\(.job):\(.status)"' <<<"$out") == "1:queued:bad:1:sent" ]] || fail "enqueue: $out"
[[ $(wk --json show 1 | jq -r '"\(.agent):\(.requested_by):\(.title)"') == "bad:module:dispatcher:Write the guide" ]] || fail "job 1: $(wk --json show 1)"
expect 0 wk run --once
expect 0 run --json show 1
[[ $(jq -r '"\(.id):\(.state):\(.agent):\(.job):\(.attempts | length):\(.attempts[0].job_state)"' <<<"$out") == "1:queued:claude:2:2:failed" ]] || fail "retry: $out"
[[ $(jq -r '.attempts[1].reason' <<<"$out") == *"attempt 2 → tier 4"* ]] || fail "retry asks one tier more: $out"
[[ $(wk --json show 2 | jq -r .prompt) == "Write a short guide." ]] || fail "the work order reaches the retry"
expect 0 wk run --once
expect 0 run --json show 1
[[ $(jq -r '"\(.state):\(.status):\(.agent)"' <<<"$out") == "done:done:claude" ]] || fail "done: $out"
[[ ! -e "$root/var/modules/dispatcher/orders/1.txt" ]] || fail "a final dispatch keeps its work order"

# The caller's agent: that one or none, never retried elsewhere.
expect 0 run --json enqueue bad --prompt "Try once"
[[ $(jq -r '"\(.id):\(.forced):\(.job)"' <<<"$out") == "2:bad:3" ]] || fail "forced: $out"
expect 0 wk run --once
expect 0 run --json show 2
[[ $(jq -r '"\(.state):\(.attempts | length)"' <<<"$out") == "failed:1" ]] || fail "forced fails once: $out"
[[ $(jq -r .error <<<"$out") == *"no retry elsewhere"* ]] || fail "forced reason: $out"
expect 0 run --json enqueue echo --prompt "A test agent when named"
[[ $(jq -r .agent <<<"$out") == echo ]] || fail "a named test agent: $out"

# Nobody can take it: the dispatch waits (callers see queued), and fails once blocked.
printf 'exclude = ["*"]\n[retry]\nmax_postpones = 1\n' >"$root/config/dispatcher.toml"
expect 0 run --json enqueue auto --prompt "Wait for me"
[[ $(jq -r '"\(.id):\(.state):\(.status):\(.job // 0)"' <<<"$out") == "4:queued:waiting:0" ]] || fail "waiting: $out"
[[ $(jq -r .reason <<<"$out") == "no agent can take it now"*"excluded in config (exclude)"* ]] || fail "waiting reason: $out"
expect 0 run cancel 4 --reason "not needed"
expect 4 run cancel 4
printf 'exclude = ["*"]\n[retry]\nmax_postpones = 0\n' >"$root/config/dispatcher.toml"
expect 0 run --json enqueue auto --prompt "Blocked"
[[ $(jq -r '"\(.state):\(.error)"' <<<"$out") == "failed:blocked after 1 tries: no agent can take it now"* ]] || fail "blocked: $out"
rm "$root/config/dispatcher.toml"

# Cancel a sent dispatch: its job is cancelled at the worker.
expect 0 run --json enqueue auto --prompt "Cancel me"
job=$(jq -r .job <<<"$out")
KOMBINAT_ACTOR=claude KOMBINAT_DATA="$root/var/modules/dispatcher" expect 7 "$root/dp" cancel 6
expect 0 run --json cancel 6
[[ $(wk --json show "$job" | jq -r .state) == cancelled ]] || fail "the job is cancelled: $(wk --json show "$job")"
# A job cancelled at the worker (as a rejected stamp does) ends the dispatch: never retried elsewhere.
expect 0 run --json enqueue auto --prompt "Stamp refused"
job=$(jq -r .job <<<"$out")
expect 0 wk cancel "$job" --reason "approval rejected"
expect 0 run --json show 7
[[ $(jq -r '"\(.state):\(.attempts | length)"' <<<"$out") == "cancelled:1" ]] || fail "a cancelled job is final: $out"
expect 0 run --json list
[[ $(jq length <<<"$out") == 1 ]] || fail "open dispatches: $out"
expect 0 run tick

# Three failed jobs: bad's success rate now costs it the pick.
expect 0 run --json pick
[[ $(jq -r '[.pick.candidates[] | select(.entry == "auto-bad") | .parts.success < 0] | .[0]' <<<"$out") == true ]] || fail "success part: $out"

# The schedule sends through the dispatcher: its job id is the dispatch's.
cat >"$root/config/schedule.toml" <<'EOF'
mode = "plan"
[send]
agent = "auto"
[modules]
worker = "dispatcher"
EOF
pr() { "$bin" module run proposals -- "$@"; }
sc() { "$bin" module run schedule -- "$@"; }
pr add "Sum up the week" --category research --impact 3 --effort S --hint write --summary "A summary." >/dev/null
pr approve 1 >/dev/null
sc plan >/dev/null
expect 0 sc --json send 1
[[ $(jq -r '"\(.status):\(.job):\(.sent_agent)"' <<<"$out") == "sent:8:auto" ]] || fail "schedule send: $out"
expect 0 run --json show 8
[[ $(jq -r '"\(.requested_by):\(.agent)"' <<<"$out") == "module:schedule:claude" ]] || fail "dispatch from the schedule: $out"
expect 0 wk run --once
expect 0 sc --json sync
expect 0 sc --json show 1
[[ $(jq -r '"\(.status):\(.job):\(.job_state)"' <<<"$out") == "done:8:done" ]] || fail "the slot follows the dispatch: $out"

log=$("$bin" --json log --action dispatcher --tail 200 | jq "[.[].action]")
want='dispatcher.queued,dispatcher.sent,dispatcher.sent,dispatcher.done,dispatcher.queued,dispatcher.sent,dispatcher.failed,dispatcher.queued,dispatcher.sent,dispatcher.queued,dispatcher.postponed,dispatcher.cancelled,dispatcher.queued,dispatcher.failed,dispatcher.queued,dispatcher.sent,dispatcher.cancelled,dispatcher.queued,dispatcher.sent,dispatcher.cancelled,dispatcher.queued,dispatcher.sent,dispatcher.done'
[[ $(jq -r 'join(",")' <<<"$log") == "$want" ]] || fail "events: $(jq -r 'join(",")' <<<"$log")"
sent=$("$bin" --json log --action dispatcher.sent --tail 200 | jq -c ".[0].payload")
[[ $(jq -r '"\(.agent):\(.attempt):\(.parts.fit)"' <<<"$sent") == "bad:1:3" ]] || fail "sent payload: $sent"

# Work that changes files, in a directory: a full-access agent, stamped at the worker.
proj=$(mktemp -d) # the human's projects, outside the Kombinat root
trap 'rm -rf "$root" "$proj"' EXIT
mkdir -p "$proj/app" "$root/fakebin"
proj=$(cd "$proj" && pwd -P)
printf '#!/bin/sh\ncat >/dev/null\npwd\n' >"$root/fakebin/claude"
chmod 755 "$root/fakebin/claude"
export PATH="$root/fakebin:$PATH"
cp -R "$mods/approvals" "$root/modules/approvals"
"$bin" module enable approvals >/dev/null 2>&1 || fail "enable approvals"
printf '[[agents]]\nname = "coder"\ndriver = "claude"\naccess = "full"\ntier = "exec"\n' >>"$root/config/fleet.toml"
expect 4 run enqueue auto --prompt "Fix it" --hint code
expect 0 run --json enqueue auto --prompt "Fix it" --hint code --dir "$proj/app"
[[ $(jq -r '"\(.state):\(.agent):\(.attempts | length):\(.dir)"' <<<"$out") == "failed:coder:1:$proj/app" ]] || fail "the worker's actors refuse the dispatcher once, no retry: $out"
[[ $(jq -r .error <<<"$out") == *"workdir.actors"* ]] || fail "dir refusal reason: $out"
printf '[workdir]\nroots = ["%s"]\nactors = ["cli", "web", "tui", "module:dispatcher"]\n' "$proj" >"$root/config/worker.local.toml"
expect 0 run --json enqueue auto --prompt "Fix it" --hint code --dir /tmp
[[ $(jq -r '"\(.state):\(.attempts | length)"' <<<"$out") == "failed:1" && $(jq -r .error <<<"$out") == *"workdir.roots"* ]] || fail "a dir outside the roots: $out"
expect 0 run --json enqueue auto --prompt "Fix it" --hint code --dir "$proj/app"
[[ $(jq -r '"\(.state):\(.agent):\(.dir)"' <<<"$out") == "pending_approval:coder:$proj/app" ]] || fail "dir dispatch: $out"
id=$(jq -r .id <<<"$out")
job=$(jq -r .job <<<"$out")
[[ $(wk --json show "$job" | jq -r '"\(.state):\(.dir):\(.requested_by)"') == "pending_approval:$proj/app:module:dispatcher" ]] || fail "the job runs in the dir after a stamp: $(wk --json show "$job")"
expect 0 run show "$id"
[[ $out == *"directory: $proj/app"* ]] || fail "show names the dir: $out"
[[ $("$bin" --json log --action dispatcher.sent --tail 1 | jq -r '.[0].payload.dir') == "$proj/app" ]] || fail "the sent event names the dir"
echo "✓ dispatcher"
