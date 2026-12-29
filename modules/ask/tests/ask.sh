#!/usr/bin/env bash
# Ask tests: standalone, then in a mesh with the core's own fleet and worker and made-up agents.
# Run by the repository's check with KOMBINAT_BIN set to a core built in its checkout.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
core=$(cd "$(dirname "$(readlink -f "$bin")")/../modules" && pwd)
root=$(mktemp -d)
pid=
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  rm -rf "$root"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_BUS
fail() { printf '✗ ask: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }
has() { [[ $out$err == *"$1"* ]] || fail "no \"$1\" in: $out$err"; }

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/ask" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
expect 0 "$root/ask" help
expect 2 "$root/ask" nope
expect 5 "$root/ask" list
expect 5 env KOMBINAT_CONFIG='{"wait":{"seconds":60}}' "$root/ask" config
mkdir "$root/data"
expect 0 env KOMBINAT_DATA="$root/data" "$root/ask" list
expect 4 env KOMBINAT_DATA="$root/data" "$root/ask" show 1
expect 5 env KOMBINAT_DATA="$root/data" "$root/ask" ask echo hi
has 'modules.call'
expect 2 env KOMBINAT_DATA="$root/data" "$root/api" <<<'nonsense'
expect 2 env KOMBINAT_DATA="$root/data" "$root/api" <<<'{"op":"wait","id":1}'

# ---- mesh ------------------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config"
for m in fleet worker; do
  [[ -d $core/$m ]] || fail "the core checkout has no $m module: $core"
  cp -R "$core/$m" "$root/modules/$m"
done
cp -R "$here/../approvals" "$root/modules/approvals"
cp -R "$here" "$root/modules/ask"
diff <("$bin" --json config show ask | jq -S .) <("$root/ask" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/ak/config.go disagree"
printf '[api]\nport = 0\n[modules]\ngrants = ["ask:*", "worker:*", "fleet:*"]\n' >"$root/config/core.toml"
printf '[history]\nkeep = 5\n' >"$root/config/ask.toml"
printf '[run]\npoll_ms = 100\n' >"$root/config/worker.toml"
agent() { printf '[[agents]]\nname = "%s"\nkind = "%s"\ntier = "%s"\ncommand = %s\n' "$@"; }
{
  agent plain test read '["cat"]'
  agent loud harness read '["tr", "a-z", "A-Z"]'
  agent spent local read '["sh", "-c", "echo usage limit reached >&2; exit 1"]'
  agent slow local read '["sh", "-c", "sleep 4; echo late"]'
  agent broken local read '["sh", "-c", "echo oops >&2; exit 4"]'
  agent free api read '["cat"]'
  agent writer harness write '["cat"]'
  agent absent local read '["no-such-program-here"]'
  # shellcheck disable=SC1003 # a TOML string
  agent tricky local read '["printf", "a\\033[31mb<b>c"]'
  agent long local read '["sh", "-c", "head -c 50000 /dev/zero | tr \\\\0 x"]'
} >"$root/config/fleet.toml"
# In a fleet that knows the access look, such an agent reads the web or folders: it is no agent without tools.
if grep -rq '"look"' "$root/modules/fleet/src"; then
  printf '[[agents]]\nname = "looker"\nkind = "harness"\ntier = "read"\ndriver = "claude"\naccess = "look"\n' >>"$root/config/fleet.toml"
fi
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
for m in fleet worker approvals ask; do "$bin" module enable "$m" >/dev/null 2>&1 || fail "enable $m"; done
ask() { "$bin" module run ask -- "$@"; }
api() { "$bin" module run ask -- --json "$@"; }

expect 0 api agents
is '[.data.agents[] | .name + "=" + .place] | sort | join(" ")' 'absent=local broken=local free=shared long=local loud=provider plain=local slow=local spent=local tricky=local'
is '.data.agents[] | select(.name == "absent") | .available' false
expect 0 ask agents
has 'SHARED WITH THIRD PARTIES'

# refused as a whole, before anything is kept or sent
expect 2 ask ask plain,writer hi
expect 2 ask ask plain,looker hi
expect 2 ask ask plain,absent hi
expect 2 ask ask plain,nobody hi
expect 2 ask ask plain,free hi
has 'free shares questions with third parties'
expect 2 ask ask plain ' '
expect 2 ask ask plain hi --wait
expect 0 api list
is '.data.questions | length' 0
expect 0 "$bin" module run worker -- --json list
is 'length' 0

# no worker runs yet: waiting ends at once and says why
expect 3 api ask plain,loud 'first question'
is '.data.question | [.id, .state, .prompt] | join("|")' '1|waiting|first question'
SECONDS=0
expect 3 ask wait 1
has 'no worker is running'
has 'kombinat module run ask -- wait 1'
((SECONDS < 10)) || fail "waited $SECONDS s for a worker that is not there"

"$bin" serve >"$root/serve.log" 2>&1 &
pid=$!
for _ in {1..150}; do [[ $("$bin" module run worker -- --json status | jq '.workers | length') == 0 ]] || break; sleep 0.2; done
expect 0 ask wait 1
has '== loud'
has 'FIRST QUESTION'
expect 0 api show 1
is '[.data.question.answers[].text] | join("|")' 'first question|FIRST QUESTION'

# a failure, a late answer, and the order 3 before 1
expect 3 ask ask broken,slow,spent 'second'
expect 3 ask wait 2 1
expect 1 ask wait 2
has 'late'
has 'failed'
is_open() { "$bin" --json log --action ask --tail 50 | jq -e "$1" >/dev/null; }
is_open '[.[] | select(.action == "ask.finished" and .subject == "question/2")] | length == 1 and .[0].payload.answered == 1' || fail "ask.finished must be there once"

# a usage limit in plain words
if grep -q '"limit_until' -r "$root/modules/worker/src"; then
  expect 1 api show 2
  is '.data.question.answers[] | select(.agent == "spent") | [.state, .limit] | join("|")' 'failed|true'
  has 'usage limit of its service is used up'
fi

# consent, stdin, a text no terminal obeys, a long answer
expect 0 ask ask --share --wait free 'for others'
has 'shared with third parties'
# shellcheck disable=SC2016 # not for this shell
odd='quotes " and $(touch nothing) `x` \ żółw'
expect 0 "$bin" module run --stdin ask -- --json ask --wait plain,tricky - <<<"$odd"
is '.data.question.answers[0].text' "$odd"
is '.data.question.answers[1].text' 'a[31mb<b>c'
expect 0 api ask --wait long 'how long?'
is '.data.question.answers[0] | [(.text | length), .cut, .bytes] | map(tostring) | join("|")' '32000|true|50000'
expect 0 api answer 5 long
is '.data.text | length' 50000
expect 4 ask answer 5 plain

# the worker forgets, ask does not; the limit drops the oldest finished question
jq '.jobs = []' "$root"/var/modules/worker/jobs.json >"$root/jobs" && cat "$root/jobs" >"$root"/var/modules/worker/jobs.json
expect 0 api show 1
is '.data.question.answers[1].text' 'FIRST QUESTION'
expect 3 api ask slow 'forget me'
job=$(jq -r '.data.question.answers[0].job' <<<"$out")
jq --argjson j "$job" '.jobs |= map(select(.id != $j))' "$root"/var/modules/worker/jobs.json >"$root/jobs" && cat "$root/jobs" >"$root"/var/modules/worker/jobs.json
expect 1 ask show 6
has 'no longer has this job'
expect 4 ask show 1
expect 0 api list --limit 3
is '[.data.questions[].id] | join(",")' '6,5,4'
is '.data.questions[0].prompt // "none"' none

# a gated tier waits for the human and is never stamped here
printf '[run]\npoll_ms = 100\n[gate]\ntiers = ["read", "exec"]\n' >"$root/config/worker.toml"
printf '[gate]\ntiers = ["read", "write", "exec"]\n' >"$root/config/approvals.toml"
SECONDS=0
expect 3 api ask --wait plain 'may I?'
is '.data.question.answers[0].state' pending_approval
((SECONDS < 15)) || fail "waited $SECONDS s for a stamp"
approval=$(jq -r '.data.question.answers[0].approval' <<<"$out")
expect 3 ask show 7
has "waits for approval $approval"
"$bin" module run approvals -- reject "$approval" --reason "not now" >/dev/null
for _ in {1..50}; do rc=0; ask show 7 >/dev/null || rc=$?; [[ $rc == 3 ]] || break; sleep 0.2; done
expect 1 ask show 7
has 'cancelled'

# a missing worker is a note on what is known, and a reason on what is asked
expect 3 api ask plain 'last'
"$bin" module disable worker >/dev/null 2>&1
expect 3 api show 8
[[ $(jq -r '.data.question.note' <<<"$out") == *"worker cannot be reached"* ]] || fail "no note: $out"
expect 1 ask ask plain 'nobody runs this'
has 'not sent: worker cannot be reached'
"$bin" module disable fleet >/dev/null 2>&1
expect 5 ask ask plain 'nobody lists this'

"$bin" --json log --tail 1000 | jq -e '[.[] | select((.action | startswith("ask.")) or .subject == "ask")] | length > 20 and (tostring | contains("touch nothing") or contains("FIRST QUESTION") | not)' >/dev/null || fail "a question or an answer reached the log through ask"
[[ -z $(find "$root/var/modules/ask/questions" -type f ! -perm 600) ]] || fail "a kept file is readable for others"
printf '✓ ask: standalone, consent, answers, waiting, history and failure tests passed\n'
