#!/usr/bin/env bash
# Discord tests: a stand-in for Discord on 127.0.0.1 (tests/fake), the bot supervised by a throwaway
# core with the approvals and tasks modules. Nothing here ever contacts Discord.
# Run by the repository's check with KOMBINAT_BIN set to the built core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
mods=$(cd "$here/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
pids=()
# shellcheck disable=SC2329 # called by the trap
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$root"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_BUS
fail() {
  printf '✗ discord: %s\n' "$*" >&2
  sed 's/^/   bot: /' "$root/var/log/modules/discord.log" >&2 2>/dev/null || true
  exit 1
}
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
wait_for() { for _ in {1..150}; do "$@" && return 0; sleep 0.1; done; return 1; }

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/dc" ./src/cli && CGO_ENABLED=0 go build -o "$root/fake" ./tests/fake)
expect 0 "$root/dc" help
expect 2 "$root/dc" nope
expect 2 "$root/dc" status extra
expect 5 "$root/dc" check
[[ $out == *"discord.guild_id is empty"* && $out == *"owner.ids is empty"* ]] || fail "check must name what is missing: $out"
for bad in '{"discord":{"api_url":"https://example.org"}}' '{"owner":{"ids":["me"]}}' '{"approve":{"tiers":["all"]}}' '{"notify":{"failures":["core.module.run"]}}'; do
  expect 5 env KOMBINAT_CONFIG="$bad" "$root/dc" config
done

# ---- a core, the stand-in and a bot without its token -----------------------------------
token="test$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
hook="hook$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')"
"$root/fake" "$token" "$root/addr" &
pids+=("$!")
wait_for test -s "$root/addr" || fail "the stand-in did not start"
url=http://$(cat "$root/addr")
mkdir -p "$root/modules" "$root/config" "$root/secrets"
cp -R "$mods/discord" "$root/modules/discord"
# approvals 0.2.0 has the gate; the copy beside this plugin may be older than the core's own
core=$(cd "$(dirname "$bin")/.." && pwd)
[[ -d $core/modules/approvals ]] || core=$here/../..
for m in approvals tasks; do cp -R "$core/modules/$m" "$root/modules/$m"; done
diff <("$bin" --json config show discord | jq -S .) <("$root/dc" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/dc/config.go disagree"
grant() { printf '[api]\nport = 0\n[modules]\ngrants = [%s]\n' "$1" >"$root/config/core.toml"; }
settings() { # settings TIERS
  cat >"$root/config/discord.toml" <<EOF
[discord]
guild_id = "10000001"
api_url = "$url/api"
[owner]
ids = ["20000001"]
[channels]
controls = "30000001"
logs = "30000002"
[approve]
tiers = $1
EOF
}
settings '[]'
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable discord >/dev/null 2>&1
state() { [[ $("$bin" module run discord -- --json status | jq -r .state) == "$1" ]]; }
detail() { "$bin" module run discord -- --json status | jq -e --arg d "$1" '.detail | contains($d)' >/dev/null; }
problems() { [[ $("$bin" --json log --tail 1000 --action discord.problem | jq length) -ge "$1" ]]; }
only() { ! problems "$(($1 + 1))"; }
for g in '"discord:worker"' '"discord:worker", "discord:events.read"' '"discord:worker", "discord:modules.call"'; do
  grant "$g"
  "$bin" serve >"$root/serve.log" 2>&1 &
  core=$!
  wait_for detail "grant" || fail "with $g the bot must name what is missing"
  "$bin" --json log --action core.module.worker.exit | jq -e 'length == 0' >/dev/null || fail "a missing grant must not end the bot"
  kill "$core"
  wait "$core" || true
  rm "$root/var/modules/discord/status.json"
done
# three starts, each with another problem than the one before
wait_for problems 3 || fail "every new problem must be recorded: $("$bin" log --action discord.problem)"

# ---- not set up yet: one event, however often the core or the bot starts ---------------------
cp "$root/config/discord.toml" "$root/settings"
: >"$root/config/discord.toml"
grant '"discord:*"'
online() { "$bin" --json log --tail 1000 --action discord.online; }
starts() { [[ $("$bin" --json log --tail 1000 --action core.module.worker.start | jq length) == "$1" ]]; }
for n in 4 5 6; do
  "$bin" serve >"$root/serve.log" 2>&1 &
  core=$!
  wait_for starts "$n" || fail "the bot did not start"
  wait_for detail "owner.ids is empty" || fail "status must show what is missing"
  wait_for problems 4 || fail "a new problem must be recorded"
  sleep 1
  only 4 || fail "an unchanged problem was recorded again: $("$bin" log --action discord.problem)"
  [[ $n == 6 ]] && break
  kill "$core"
  wait "$core" || true
  rm "$root/var/modules/discord/status.json"
done
# a setting is filled in, the bot stopped and started as MODULE.md says: another problem
cp "$root/settings" "$root/config/discord.toml"
"$bin" module stop discord >/dev/null 2>&1
sleep 2
"$bin" module start discord >/dev/null 2>&1
wait_for detail "does not exist" || fail "with the settings the token must be missing"
wait_for problems 5 || fail "a changed problem must be recorded"
kill "$core"
wait "$core" || true
rm "$root/var/modules/discord/status.json"
"$bin" serve >"$root/serve.log" 2>&1 &
pids+=("$!")
wait_for state setup || fail "without a token the bot must wait"
[[ $(curl -s "$url/ctl/calls") == null ]] || fail "a bot without a token called Discord"
(umask 022; printf '%s\n' "$token" >"$root/secrets/discord_bot_token")
expect 5 "$bin" module run discord -- check
[[ $out == *"chmod 600"* ]] || fail "a readable token file must be refused: $out"
chmod 600 "$root/secrets/discord_bot_token"
expect 0 "$bin" module run discord -- check
wait_for state online || fail "the bot did not connect"
solved() { online | jq -e --arg p "$1" '.[-1].payload.solved | contains($p)' >/dev/null; }
wait_for solved "does not exist" || fail "the end of a problem must be recorded: $(online)"
only 5 || fail "problems: $("$bin" log --action discord.problem)"

# ---- helpers over the stand-in --------------------------------------------------------------
calls() { curl -s "$url/ctl/calls" | jq -c "[.[] | select($1)]"; }
# shellcheck disable=SC2016 # jq's own variables
has() { [[ $(calls "$1" | jq length) -ge ${2:-1} ]]; }
seq=0
press() { # press USER CHANNEL GUILD TYPE DATA [MESSAGE]; sets id
  seq=$((seq + 1))
  id=4000000$seq
  jq -nc --arg id "$id" --arg t "$hook$seq" --arg u "$1" --arg c "$2" --arg g "$3" --argjson k "$4" --argjson d "$5" --arg m "${6:-}" \
    '{id:$id,application_id:"900000000000000001",type:$k,token:$t,guild_id:$g,channel_id:$c,member:{user:{id:$u}},data:$d,message:{id:$m}}' >"$root/it.json"
  curl -s --data-binary @"$root/it.json" "$url/ctl/interaction"
}
own() { press 20000001 30000001 10000001 "$@"; }
command() { own 2 "$(jq -nc --arg n "$1" --argjson o "${2:-[]}" '{name:"kombinat",options:[{name:$n,type:1,options:$o}]}')"; }
answer() { # the last answer to interaction number $seq
  wait_for has ".method == \"PATCH\" and (.path | contains(\"/$hook$seq/\"))" || fail "no answer to interaction $seq"
  ans=$(calls ".method == \"PATCH\" and (.path | contains(\"/$hook$seq/\"))" | jq -c '.[-1].body')
}
says() { answer; [[ $(jq -r '.embeds[0].description' <<<"$ans") == *"$1"* ]] || fail "want \"$1\" in: $ans"; }

# ---- connection: no intents, commands, heartbeats, resume ---------------------------------------
[[ $(calls '.path == "identify"' | jq -c '[.[].body]') == '[{"intents":0}]' ]] || fail "identify: $(calls '.method == "GW"')"
wait_for has '.method == "PUT" and .path == "/applications/900000000000000001/guilds/10000001/commands"' || fail "commands were not registered"
beats() { [[ $(curl -s "$url/ctl/beats") -ge $1 ]]; }
wait_for beats 3 || fail "no heartbeats"
curl -s -X POST "$url/ctl/gateway/drop"
command status # sent while the bot is away: the resume brings it
says "Modules running: 1 of 3"
[[ $(calls '.path == "resume"' | jq -r '.[0].body.session') == sess ]] || fail "a dropped connection must resume"
curl -s -X POST "$url/ctl/gateway/reconnect"
wait_for has '.path == "resume"' 2 || fail "opcode 7 must resume"
curl -s -X POST "$url/ctl/mode/deaf"
wait_for has '.path == "resume"' 3 || fail "a connection without heartbeat answers must be left"
curl -s -X POST "$url/ctl/gateway/invalid"
wait_for has '.path == "identify"' 2 || wait_for has '.path == "identify"' 2 || fail "an ended session must identify again"
wait_for state online || fail "not online again"

command waiting
says "\`approvals\` does not answer"
command status
says "\`tasks\` does not answer"
for m in approvals tasks; do "$bin" module enable "$m" >/dev/null 2>&1; done

# ---- strangers get nothing ------------------------------------------------------------------------
before=$(calls '.method != "GW"' | jq length)
data='{"name":"kombinat","options":[{"name":"add","type":1,"options":[{"name":"title","value":"evil"}]}]}'
press 66666666 30000001 10000001 2 "$data" # another user
press 20000001 30000002 10000001 2 "$data" # another channel
press 20000001 30000001 99999999 2 "$data" # another server
press 66666666 30000001 10000001 3 '{"custom_id":"review:1"}'
press "" 30000001 10000001 3 '{"custom_id":"approve:x"}'
ignored() { [[ $("$bin" module run discord -- --json status | jq .ignored) == 5 ]]; }
wait_for ignored || fail "strangers were not counted"
[[ $(calls '.method != "GW"' | jq length) == "$before" ]] || fail "a stranger got an answer: $(calls '.method != "GW"' | jq -c ".[$before:]")"
[[ $("$bin" module run tasks -- --json list | jq ".data.tasks | length") == 0 ]] || fail "a stranger added a task"

# ---- commands ---------------------------------------------------------------------------------------
# shellcheck disable=SC2016 # not an expansion
command add '[{"name":"title","value":"Paint @everyone `x` in /home/me/secret/place"}]'
says "**#1** idea \`Paint @everyone 'x' in [path]\`"
command tasks
says "**#1** idea"
command add '[{"name":"title","value":"   "}]'
says "Nothing was added"
curl -s --data-binary @"$root/it.json" "$url/ctl/interaction" # the same interaction again
command status
says "Waiting for your approval: 0"
command tasks '[{"name":"state","value":"idea"}]'
answer
[[ $(jq -r '.embeds[0].description' <<<"$ans") != *"#2"* ]] || fail "a refused or repeated command added a task"
[[ $(calls ".path | contains(\"/$hook$seq/callback\")" | jq -c '.[0].body') == '{"data":{"flags":64},"type":5}' ]] || fail "answers must be private"

# ---- notifications ------------------------------------------------------------------------------------
ask() { "$bin" module run approvals -- request "$@" --requester worker >/dev/null || fail "request $*"; }
ask exec "Run agent painter" "very private prompt"
posted() { calls ".method == \"POST\" and .path == \"/channels/$1/messages\""; }
wait_for has '.path == "/channels/30000001/messages"' || fail "no message about a waiting request"
note=$(posted 30000001 | jq -c '.[0].body')
[[ $note == *"Run agent painter"* && $note != *"very private"* && $(jq -c .components <<<"$note") == '[]' ]] || fail "waiting: $note"
own 3 '{"custom_id":"review:1"}' # a forged button while approving is off
says "not decided in Discord"
[[ $ans != *"very private"* ]] || fail "the text left although approving is off"
own 3 '{"custom_id":"approve:1"}'
says "no longer work"
curl -s -X POST "$url/ctl/mode/limit"
curl -s -X POST "$url/ctl/mode/broken"
ask exec "Second" "x"
wait_for has '.path == "/channels/30000001/messages" and (.body | tostring | contains("Second"))' 3 || fail "a rate limit and a fault must be waited out"
curl -s -X POST "$url/ctl/mode/forbidden"
ask exec "Third" "x"
ask exec "Fourth" "x"
wait_for has '.path == "/channels/30000001/messages" and (.body | tostring | contains("Fourth"))' || fail "a refused message must not block later ones"

# ---- approving, turned on for write only ----------------------------------------------------------------
"$bin" module stop discord >/dev/null 2>&1
stopped() { "$bin" --json log --action core.module.worker.stop | jq -e "length == $1" >/dev/null; }
wait_for stopped 8 || fail "the bot did not stop" # the core looks once a second
settings '["write"]'
printf '[notify]\nmax_age_minutes = 60\n' >>"$root/config/discord.toml"
ask write "While away" "make away"
"$bin" module start discord >/dev/null 2>&1
wait_for has '.path == "/channels/30000001/messages" and (.body | tostring | contains("While away"))' || fail "an event from the pause was lost"
posted 30000001 | jq -e '.[-1].body.components[0].components[0].custom_id == "review:5"' >/dev/null || fail "no review button: $(posted 30000001 | jq -c '.[-1].body')"
wait_for state online || fail "not online after a restart"
"$bin" --json log --action discord.online | jq -e 'length == 2' >/dev/null || fail "one online event a start"
stateof() { "$bin" module run approvals -- --json show "$1" | jq -r '.data.request.state'; }
review() { # review ID; sets key and msg
  own 3 "{\"custom_id\":\"review:$1\"}"
  says "$2"
  key=$(jq -r '.components[0].components[0].custom_id // "" | sub("approve:"; "")' <<<"$ans")
  msg=msg-$hook$seq
}
command waiting
answer
[[ $(jq -c '[.components[].components[].custom_id]' <<<"$ans") == '["review:5"]' ]] || fail "only the allowed tier gets a button: $ans"
own 3 '{"custom_id":"review:2"}'
says "not decided in Discord"
review 5 $'```text\nmake away\n```'
press 66666666 30000001 10000001 3 "{\"custom_id\":\"approve:$key\"}" "$msg"
own 3 "{\"custom_id\":\"approve:$key\"}" msg-other
says "no longer work"
[[ $(stateof 5) == pending ]] || fail "a wrong press stamped"
own 3 "{\"custom_id\":\"approve:$key\"}" "$msg"
says "does not let the bot stamp"
[[ $(stateof 5) == pending ]] || fail "stamped without the human's word in approvals"
printf '[gates]\nhuman_actors = ["cli", "web", "tui", "module:discord"]\n' >"$root/config/approvals.local.toml"
sleep 2 # a running core reads the config once a second
review 5 $'```text\nmake away\n```'
own 3 "{\"custom_id\":\"approve:$key\"}" "$msg"
says "Approved."
[[ $(jq -c .components <<<"$ans") == '[]' && $(stateof 5) == approved ]] || fail "approve: $ans"
own 3 "{\"custom_id\":\"approve:$key\"}" "$msg"
says "no longer work"
"$bin" --json log --action approvals.approve | jq -e 'length == 1 and .[0].actor == "module:discord" and .[0].payload.by == "discord" and .[0].payload.user == "20000001"' >/dev/null || fail "exactly one stamp, by discord"
"$bin" --json log --action discord.stamped | jq -e 'length == 1 and .[0].subject == "approval/5" and .[0].payload.user == "20000001"' >/dev/null || fail "the stamp is not recorded"

ask write "Say no" "make mess"
review 6 "make mess"
own 3 "{\"custom_id\":\"reject:$key\"}" "$msg"
form=".path | contains(\"/$hook$seq/callback\")"
wait_for has "$form" || fail "no form"
[[ $(calls "$form" | jq -r '.[0].body | "\(.type) \(.data.custom_id)"') == "9 reason:$key" ]] || fail "form: $(calls "$form")"
own 5 "{\"custom_id\":\"reason:$key\",\"components\":[{\"type\":18,\"component\":{\"type\":4,\"custom_id\":\"reason\",\"value\":\"too messy\"}}]}" "$msg"
says "Rejected."
"$bin" --json log --action approvals.reject | jq -e '.[0].payload.reason == "too messy"' >/dev/null || fail "the reason was lost"

ask write "Decided elsewhere" "make other"
review 7 "make other"
"$bin" module run approvals -- withdraw 7 >/dev/null
own 3 "{\"custom_id\":\"approve:$key\"}" "$msg"
says "Not saved"
ask write "Holds a key" "deploy api_key=hunter2hunter2"
own 3 '{"custom_id":"review:8"}'
says "so it was not sent"

# ---- a refused token stops the bot until there is a new one ------------------------------------------------
new="next$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
curl -s --data-binary "$new" "$url/ctl/token"
curl -s -X POST "$url/ctl/gateway/4004"
wait_for state failed || fail "a refused token must be final"
n=$(calls true | jq length)
sleep 3
[[ $(calls true | jq length) == "$n" ]] || fail "the bot kept knocking with a refused token"
printf '%s' "$new" >"$root/secrets/discord_bot_token"
wait_for state online || fail "a new token must be tried"
only 6 || fail "a refused token is one problem: $("$bin" log --action discord.problem)"
wait_for solved "refused the bot token" || fail "a new token ends the problem"
online | jq -e '[.[] | select(.payload.solved)] | length == 2' >/dev/null || fail "every end is recorded once: $(online)"

# ---- nothing secret anywhere -------------------------------------------------------------------------------
"$bin" module stop discord >/dev/null 2>&1
wait_for has '.path == "closed" and .body == 1000' || fail "a stop must say goodbye"
[[ $(calls '.auth and ((.path | startswith("/interactions")) or (.path | startswith("/webhooks")))' | jq length) == 0 ]] || fail "the bot token was sent where it is not needed"
if curl -s "$url/ctl/calls" | grep -qE "$token|very private|hunter2|/home/me"; then fail "something private was sent"; fi
grep -rlaE "$token|$new|$hook" "$root/var" "$root/serve.log" && fail "a token was written down"
printf '✓ discord: setup, connection, strangers, commands, notifications, approving and token tests passed\n'
