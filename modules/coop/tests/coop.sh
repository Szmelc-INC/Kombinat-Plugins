#!/usr/bin/env bash
# Co-op tests: standalone, then two throwaway instances with their own cores that meet on loopback.
# Run by the repository's check with KOMBINAT_BIN set to the built core. The attacks on the
# connection itself (wrong key, recorded traffic, oversized requests) are in src/internal/co/co_test.go.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
declare -A pids=()
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$root"
}
trap cleanup EXIT
export NO_COLOR=1
unset KOMBINAT_ROOT KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_BUS KOMBINAT_EVENTS KOMBINAT_DATA
fail() { printf '✗ coop: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }

# ---- standalone: gates, cards, permissions -------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/co" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
sa() { (cd "$here" && env KOMBINAT_DATA="$root/$1" "${@:2}"); }
one() { sa one "$root/co" "$@"; }
expect 0 "$root/co" help
expect 5 "$root/co" status
expect 2 one nope
expect 5 env KOMBINAT_CONFIG='{"listen":{"address":"0.0.0.0"}}' "$root/co" config
expect 0 one --json card
is '.data.card | contains("@")' false
mine=$(jq -r .data.card <<<"$out")
expect 0 sa two "$root/co" --json card
theirs=$(jq -r .data.card <<<"$out")
[[ $mine != "$theirs" ]] || fail "two instances have one key"
[[ $(stat -c %a "$root/one/identity.json") == 600 ]] || fail "the key can be read by others"
expect 2 one pair Me "$mine"
expect 2 one pair 'x;y' "$theirs"
expect 2 one pair Ola "${theirs%?}"
expect 7 sa one env KOMBINAT_ACTOR=api "$root/co" pair Ola "$theirs"
expect 0 one --json pair Ola "$theirs"
is '.data.peer.allow | [.messages, .their_agents, .goals, .my_agents_read] | map(tostring) | join(" ")' 'true false edit false'
other=${theirs%?}0; [[ $other != "$theirs" ]] || other=${theirs%?}1
expect 4 one pair ola "$other"
expect 4 one pair Again "$theirs"
expect 2 one sync Ola # no address yet
for verb in 'send Ola hi' 'goal-add Ola goal' 'messages Ola' 'goals Ola' 'card' 'remove Ola' 'allow Ola my_agents_read on' 'address Ola 127.0.0.1:9' 'sync Ola' 'seen Ola 1'; do
  # shellcheck disable=SC2086 # words on purpose
  expect 7 sa one env KOMBINAT_ACTOR=module:other "$root/co" $verb
done
expect 0 sa one env KOMBINAT_ACTOR=module:other "$root/co" --json status
is '.data.peers[0] | has("fingerprint") or has("address")' false
expect 0 one --json send Ola hello
is '.data.message | [.by, .state] | join(" ")' 'human waiting'
expect 0 sa one env KOMBINAT_ACTOR=module:helper KOMBINAT_CONFIG='{"gates":{"send_actors":["module:helper"]}}' "$root/co" --json send Ola 'from an agent'
is .data.message.by agent
expect 2 one send Ola "$(printf '%09000d' 0)"
expect 2 one allow Ola goals write
expect 2 sa one "$root/api" <<<'{"op":"status","typo":1}'
expect 0 one remove Ola
expect 3 one messages Ola

# ---- two instances, each with a core of its own ------------------------------------------------
free() { ! (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }
port=$((20000 + RANDOM % 10000)); until free "$port"; do port=$((port + 1)); done
for x in ann ben; do
  mkdir -p "$root/$x/modules" "$root/$x/config"
  cp -R "$here" "$root/$x/modules/coop"
  # A stand-in for the module that notifies, which only writes down what it was told.
  m=$root/$x/modules/bell
  mkdir -p "$m/src" "$m/locales"
  printf '{"name": "bell", "display_name": "Bell", "version": "0.1.0", "description": "Test.", "depends": [], "provides": {"api": [], "events": [], "capabilities": [], "config": []}, "entrypoints": {"api": false, "cli": true, "ui": false, "worker": false}, "locales": ["en", "pl"], "log_stdout": false}\n' >"$m/module.json"
  printf '# Bell\n' | tee "$m/MODULE.md" >"$m/ASSERTIONS.md"; printf -- '---\nname: bell\n---\n' >"$m/SKILL.md"
  printf 'enabled = true\n' >"$m/config.default.toml"
  printf '{"module.bell.title": "B"}' | tee "$m/locales/en.json" >"$m/locales/pl.json"
  # shellcheck disable=SC2016 # the stand-in's own variables
  printf 'printf "%%s|" "$@" >>"$KOMBINAT_DATA/rung"; echo >>"$KOMBINAT_DATA/rung"\n' >"$m/src/cli.sh"
  printf '[api]\nport = 0\n[modules]\ngrants = ["coop:*"]\n' >"$root/$x/config/core.toml"
  printf '[sync]\nseconds = 5\n[notify]\nmodule = "bell"\n' >"$root/$x/config/coop.toml"
done
diff <(KOMBINAT_ROOT=$here/../.. "$bin" --json config show coop | jq -S .) <("$root/co" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/co/config.go disagree"
KOMBINAT_ROOT=$root/ann "$bin" module check >/dev/null 2>&1 || fail "module check: $(KOMBINAT_ROOT=$root/ann "$bin" module check 2>&1)"
# Ben listens; Ann only connects. That is enough for both directions.
printf '[listen]\nenabled = true\nport = %s\n' "$port" >>"$root/ben/config/coop.toml"
on() { KOMBINAT_ROOT=$root/$1 "$bin" module run coop -- --json "${@:2}"; }
start() { KOMBINAT_ROOT=$root/$1 "$bin" serve >>"$root/$1.log" 2>&1 & pids[$1]=$!; }
stop() { kill "${pids[$1]}"; wait "${pids[$1]}" 2>/dev/null || true; unset "pids[$1]"; }
wait_for() { for _ in {1..150}; do "$@" && return 0; sleep 0.2; done; fail "never came: $*; $(on ann status); $(on ben status); $(cat "$root"/*.log)"; }
sees() { [[ $(on "$1" "$2" "$3" | jq -r "$4") == "$5" ]]; } # WHO OP PEER FILTER VALUE
peer() { [[ $(on "$1" status | jq -r "$2") == "$3" ]]; }
for x in ann ben; do KOMBINAT_ROOT=$root/$x "$bin" module enable coop >/dev/null 2>&1; start "$x"; done
wait_for peer ben '.data.service.listen' "127.0.0.1:$port"
wait_for peer ann '.data.service | [.running, .listen] | map(tostring) | join(" ")' 'true '

# Paired on one side only: nothing gets through.
expect 0 on ben card
is '.data.card | contains("@")' false
bens=$(jq -r .data.card <<<"$out")
expect 0 on ann card
anns=$(jq -r .data.card <<<"$out")
expect 0 on ann pair Ben "$bens" --address "127.0.0.1:$port"
expect 0 on ann send Ben 'Hello Ben <b>'
wait_for peer ann '.data.peers[0].problem' not_accepted
peer ben '.data.peers | length' 0 || fail "a stranger became a peer"
expect 0 on ben pair Ann "$anns"

# Both ways over Ann's connection.
expect 0 on ben send Ann 'Hello Ann'
wait_for sees ben messages Ann '[.data.messages[] | select(.mine | not) | .text] | join("|")' 'Hello Ben <b>'
wait_for sees ann messages Ben '[.data.messages[] | "\(.text) \(.state)"] | sort | join("|")' 'Hello Ann received|Hello Ben <b> delivered'
wait_for sees ben messages Ann '[.data.messages[].state] | sort | join(" ")' 'delivered received'
wait_for grep -qs 'send|attention|Message from Ann|' "$root/ben/var/modules/bell/rung"
expect 0 on ben goal-add Ann 'Paint the shed' --owner them
goal=$(jq -r .data.goal.id <<<"$out")
wait_for sees ann goals Ben '.data.goals[0] | "\(.title) \(.state) \(.owner)"' 'Paint the shed open me'
expect 0 on ann goal-set Ben "$goal" --state doing
wait_for sees ben goals Ann '.data.goals[0] | "\(.state) \(.by) \(.mine)"' 'doing human false'

# An offline peer: what is written waits, also over a restart of the sender, and comes once.
stop ben
expect 0 on ann send Ben 'while you were away'
wait_for peer ann '.data.peers[0].problem' unreachable
stop ann; start ann
peer ann '.data.peers[0].waiting' 1 || fail "the waiting message is gone"
start ben
expect 0 on ann goal-set Ben "$goal" --state 'done'
wait_for peer ann '.data.peers[0].waiting' 0
sees ben messages Ann '[.data.messages[] | select(.text == "while you were away")] | length' 1 || fail "not exactly once: $(on ben messages Ann)"

# A removed peer is out at once, and its next message stays with it.
expect 0 on ben remove Ann
expect 0 on ann send Ben 'one more thing'
wait_for peer ann '.data.peers[0].problem' not_accepted
peer ben '.data.peers | length' 0 || fail "the removed peer is back"
if grep -rqs 'one more thing' "$root/ben/var"; then fail "a removed peer's message was kept"; fi

# The log knows that something came, never what; and nothing a peer sent ran anything.
for x in ann ben; do
  log=$(KOMBINAT_ROOT=$root/$x "$bin" --json log --tail 500)
  if grep -qE 'Hello|while you|Paint|one more' <<<"$log"; then fail "words of a message reached the log of $x"; fi
  jq -e 'any(.[]; .action == "coop.received")' <<<"$log" >/dev/null || fail "$x: no event for what came"
done
jq -e 'any(.[]; .action == "coop.stranger") and any(.[]; .action == "coop.removed")' <<<"$log" >/dev/null || fail "no event for the stranger or the removal"
if grep -qE 'Hello|away' "$root/ben/var/modules/bell/rung"; then fail "a notification carried the text"; fi
printf '✓ coop: gates, pairing, both directions, goals, an offline and a removed peer passed\n'
