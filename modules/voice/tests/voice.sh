#!/usr/bin/env bash
# Voice tests: standalone, then in a mesh with the core's own tasks module, a stand-in for the
# assistant and a stand-in for the recogniser. Nothing here records, recognises or speaks.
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
fail() { printf '✗ voice: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }
has() { [[ $out$err == *"$1"* ]] || fail "no \"$1\" in: $out$err"; }
le() { local n=$1 i; for ((i = 0; i < $2; i++)); do printf '%b' "\\x$(printf %02x $((n >> (8 * i) & 255)))"; done; }
# wav SECONDS BYTE: every sample is BYTE BYTE, so \0 is silence and \1 (0x0101) a clear sound.
wav() {
  local n=$(($1 * 32000))
  printf 'RIFF'; le $((n + 36)) 4; printf 'WAVEfmt '; le 16 4; le 1 2; le 1 2; le 16000 4; le 32000 4; le 2 2; le 16 2
  printf 'data'; le "$n" 4
  head -c "$n" /dev/zero | tr '\0' "$2"
}
wav 2 '\1' >"$root/word.wav"
wav 1 '\0' >"$root/silence.wav"
wav 24 '\1' >"$root/long.wav"
wav 25 '\1' >"$root/toolong.wav"

# ---- the stand-in recogniser: keeps its arguments and what it got, answers what the test wants ----
cat >"$root/whisper" <<'SH'
#!/bin/sh
here=$(dirname "$0")
printf '%s\n' "$@" >"$here/args"
env >"$here/env"
sha256sum >"$here/got"
[ -f "$here/slow" ] && sleep 5
[ -f "$here/broken" ] && { echo "a secret sentence"; echo "loading" >&2; echo "no memory" >&2; exit 3; }
# like the real one: sound from a pipe gives text only with -otxt
case " $* " in *" -otxt "*) cat "$here/text" ;; esac
SH
chmod +x "$root/whisper"
echo model >"$root/model.bin"
printf ' Dodaj zadanie:\n kup żółtą farbę.\n' >"$root/text"

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go build -o "$root/voice" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api)
conf() { jq -cn --arg p "$root/whisper" --arg m "$root/model.bin" "{recognition: ({program: \$p, model: \$m, speech_model: \"\"} + ${1:-{\}})}"; }
v() { KOMBINAT_CONFIG=$(conf "${config:-}") "$root/voice" "$@"; }
expect 0 "$root/voice" help
expect 2 "$root/voice" nope
expect 5 env KOMBINAT_CONFIG='{"record":{"max_seconds":25}}' "$root/voice" status
expect 5 env KOMBINAT_CONFIG='{"recognition":{"program":"whisper"}}' "$root/voice" status
expect 5 env KOMBINAT_CONFIG='{"notices":{"levels":["loud"]}}' "$root/voice" status
expect 5 env KOMBINAT_CONFIG='{"notices":{"quiet_from":"24:00"}}' "$root/voice" status
expect 3 env HOME="$root" "$root/voice" status
has 'the program is missing'
expect 5 env HOME="$root" "$root/voice" hear "$root/word.wav"
has 'Setup in MODULE.md'
expect 0 v status
has 'recognition: ready'
has 'voice:modules.call'
expect 0 v hear "$root/word.wav"
[[ $out == 'Dodaj zadanie: kup żółtą farbę.' ]] || fail "heard: $out"
[[ $(cut -d' ' -f1 "$root/got") == $(sha256sum <"$root/word.wav" | cut -d' ' -f1) ]] || fail "the recogniser got other sound"
[[ $(tail -n 2 "$root/args" | tr '\n' ' ') == '-f - ' ]] || fail "the sound must come through a pipe"
grep -qx pl "$root/args" || fail "no language"
! grep -qx -- --vad "$root/args" || fail "speech is looked for without its model"
has 'Dodaj'
echo model >"$root/vad.bin"
config="{speech_model: \"$root/vad.bin\"}" expect 0 v hear "$root/word.wav"
[[ $(grep -x -A2 -- --vad "$root/args" | tr '\n' ' ') == "--vad -vm $root/vad.bin " ]] || fail "speech is not looked for"
expect 3 v hear "$root/silence.wav"
has 'nothing heard'
echo 'Dziękuję za oglądanie!' >"$root/text"
expect 3 v hear "$root/word.wav"
echo 'Pełne nagranie' >"$root/text"
expect 0 v hear "$root/long.wav"
expect 2 v hear "$root/toolong.wav"
expect 2 v hear "$root/text"
expect 4 v hear "$root/absent.wav"
touch "$root/broken"
expect 1 v hear "$root/word.wav"
has 'exit 3'
has 'no memory'
[[ $err != *secret* ]] || fail "recognised text in an error"
rm "$root/broken"
touch "$root/slow"
SECONDS=0
config='{timeout_seconds: 1}' expect 1 v hear "$root/word.wav"
has 'longer than 1 s'
((SECONDS < 5)) || fail "the time limit took $SECONDS s"
rm "$root/slow"
expect 5 v task 'no bus'
has 'modules.call'
expect 2 "$root/api" <<<'nonsense'
expect 2 "$root/api" <<<'{"op":"confirm","action":"1"}'

# ---- mesh ------------------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config" "$root/secrets"
cp -R "$core/tasks" "$root/modules/tasks"
cp -R "$here" "$root/modules/voice"
diff <("$bin" --json config show voice | jq -S .) <("$root/voice" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/vo/config.go disagree"
a=$root/modules/assistant
mkdir -p "$a/src" "$a/locales"
for f in MODULE.md ASSERTIONS.md; do echo '# Stand-in' >"$a/$f"; done
printf -- '---\nname: assistant\ndescription: A stand-in.\n---\n# Stand-in\n' >"$a/SKILL.md"
echo 'enabled = false' >"$a/config.default.toml"
for l in en pl; do echo '{"module.assistant.title":"A","module.assistant.description":"A"}' >"$a/locales/$l.json"; done
echo '{"name":"assistant","display_name":"Stand-in","version":"0.0.1","description":"Answers like the contract says.","depends":[],"provides":{"api":[],"events":[],"capabilities":[],"config":["enabled"]},"entrypoints":{"api":true,"cli":false,"ui":false,"worker":false},"locales":["en","pl"],"log_stdout":false}' >"$a/module.json"
cat >"$a/src/api.sh" <<'SH'
#!/bin/sh
# Keeps what it was asked; the first look at a turn is still pending.
req=$(cat); printf '%s %s\n' "$KOMBINAT_ACTOR" "$req" >>"$KOMBINAT_DATA/asked"
op=$(printf %s "$req" | jq -r .op); say() { printf '{"ok":true,"op":"%s","data":%s}\n' "$op" "$1"; }
case $op in
say) if printf %s "$req" | grep -q zajęte; then printf '{"ok":false,"op":"say","error":{"code":"busy","message":"one at a time"}}\n'; exit 4; fi
  say '{"turn":"t1","conversation":"voice:main","state":"pending"}' ;;
turn) if [ -f "$KOMBINAT_DATA/seen" ]; then say '{"turn":"t1","state":"done","answer":"**Mogę** dodać <b>zadanie</b>.","speech":"Mogę dodać zadanie.","actions":[{"id":"a1","kind":"task.add","title":"Dodaj zadanie: kup farbę","details":"tytuł: kup farbę","risk":"low","state":"proposed","result":"","digest":"abcd","expires":"2030-01-01T00:00:00Z"},{"id":"a2","kind":"task.send","title":"Wyślij","details":"","risk":"high","state":"proposed","result":"","digest":"ef01","expires":"2030-01-01T00:00:00Z"}],"problem":""}'
  else touch "$KOMBINAT_DATA/seen"; say '{"turn":"t1","state":"pending","answer":"","speech":"","actions":[],"problem":""}'; fi ;;
forget) say '{}' ;;
confirm) say '{"action":{"id":"a1","state":"done","result":"zadanie 7"}}' ;;
esac
SH
printf '[api]\nport = 0\n[modules]\ngrants = ["voice:*"]\n' >"$root/config/core.toml"
printf '[recognition]\nprogram = "%s/whisper"\nmodel = "%s/model.bin"\n' "$root" "$root" >"$root/config/voice.toml"
(umask 077; echo web-token-of-this-test-0123456789abcdef >"$root/secrets/token-web")
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
for m in tasks voice; do "$bin" module enable "$m" >/dev/null 2>&1 || fail "enable $m"; done
"$bin" serve >"$root/serve.log" 2>&1 &
pid=$!
for _ in {1..100}; do [[ ! -s $root/var/run/api.json ]] || break; sleep 0.1; done
# as ACTOR's token REQUEST-FILE: the way the panel runs a module; the answer is the module's document.
as() {
  jq -Rs '{entrypoint: "api", stdin: .}' <"$2" >"$root/body"
  curl -sS -H "Authorization: Bearer $(cat "$root/secrets/$1")" -H 'Content-Type: application/json' --data-binary @"$root/body" \
    "http://127.0.0.1:$(jq .port "$root/var/run/api.json")/api/modules/voice/run" | jq -r .data.stdout
}
web() { printf '%s' "$1" >"$root/req"; as token-web "$root/req"; }

# the longest recording passes through the core; its text comes back and stays out of the log
printf '{"op":"hear","audio":"%s"}' "$(base64 -w0 "$root/long.wav")" >"$root/req"
expect 0 as token-web "$root/req"
is '.data | [.text, .seconds, .silent] | join("|")' 'Pełne nagranie|24|false'
! grep -q '^KOMBINAT_' "$root/env" || fail "the recogniser sees the module's environment"

# the wake word: without it the text goes nowhere, not even its length
printf '{"op":"hear","wake":"check","audio":"%s"}' "$(base64 -w0 "$root/long.wav")" >"$root/req"
expect 0 as token-web "$root/req"
is '.data | [.text, .woken, .silent] | join("|")' '|false|false'
grep -qx -- -ac "$root/args" || fail "the check looks at all 30 seconds"
[[ $(cut -d' ' -f1 "$root/got") != $(sha256sum <"$root/long.wav" | cut -d' ' -f1) ]] || fail "the check got the whole recording"
echo 'Hej Klot, pełne nagranie' >"$root/text"
expect 0 as token-web "$root/req"
is '.data | [.text, .woken] | join("|")' 'pełne nagranie|true'
echo 'Claude.' >"$root/text"
expect 0 as token-web "$root/req"
is '.data | [.text, .woken, .silent] | join("|")' '|true|false'
printf '{"op":"hear","wake":"strip","audio":"%s"}' "$(base64 -w0 "$root/word.wav")" >"$root/req"
echo 'bez hasła' >"$root/text"
expect 0 as token-web "$root/req"
is '.data | [.text, .woken] | join("|")' 'bez hasła|false'
expect 0 web '{"op":"hear","wake":"always","audio":""}'
is .error.code invalid

# the shared token, like an agent, does not speak for the human
expect 0 as api_token "$root/req"
is .error.code forbidden
web '{"op":"status"}' >"$root/st"
printf '{"op":"status"}' >"$root/req"
expect 0 as api_token "$root/req"
is '.data | [.ready, .assistant.state, .tasks.state] | join("|")' 'true|off|ok'

# without the assistant: a task, whole when its title is cut
expect 0 web '{"op":"say","text":"Co nowego?"}'
is '.error.code' config
expect 0 web '{"op":"task","text":"Kup żółtą farbę"}'
id=$(jq .data.task.id <<<"$out")
expect 0 "$bin" module run tasks -- --json show "$id"
is '.data.task | [.title, .status] | join("|")' 'Kup żółtą farbę|idea'
long=$(printf 'słowo %.0s' {1..60})
expect 0 web "{\"op\":\"task\",\"text\":\"$long\"}"
expect 0 "$bin" module run tasks -- --json show "$(jq .data.task.id <<<"$out")"
is '.data.task.body.prompt | length' 359
expect 0 web '{"op":"task","text":"  "}'
is .error.code invalid

# with the assistant: pending, then an answer with an action nobody can confirm from here
"$bin" module enable assistant >/dev/null 2>&1 || fail "enable assistant"
expect 0 web '{"op":"say","text":"Dodaj zadanie kup farbę","locale":"en"}'
is '.data | [.turn, .state] | join("|")' 't1|pending'
expect 0 web '{"op":"turn","turn":"t1"}'
is .data.state pending
expect 0 web '{"op":"turn","turn":"t1"}'
is '.data | [.state, .speech, .actions[0].state, (.actions[0] | has("digest"))] | join("|")' 'done|Mogę dodać zadanie.|proposed|false'
# turn waits for the answer: the log wakes it, and without news it gives up in time
asked=$root/var/modules/assistant/asked
rm "$root/var/modules/assistant/seen"
before=$(wc -l <"$asked")
(sleep 2; curl -sS -o /dev/null -H "Authorization: Bearer $(cat "$root/secrets/token-web")" -H 'Content-Type: application/json' -d '{"action":"assistant.answered","subject":"conversation/voice:main","summary":"x"}' \
  "http://127.0.0.1:$(jq .port "$root/var/run/api.json")/api/events") &
SECONDS=0
expect 0 web '{"op":"turn","turn":"t1","wait":15}'
wait $!
is .data.state 'done'
((SECONDS >= 1 && SECONDS < 8)) || fail "the answer took $SECONDS s"
[[ $(wc -l <"$asked") == $((before + 2)) ]] || fail "the assistant was asked $(($(wc -l <"$asked") - before)) times"
rm "$root/var/modules/assistant/seen"
SECONDS=0
expect 0 web '{"op":"turn","turn":"t1","wait":3}'
is .data.state pending
((SECONDS >= 2 && SECONDS < 8)) || fail "it waited $SECONDS s"
expect 0 web '{"op":"turn","turn":"t1","wait":21}'
is .error.code invalid
expect 0 web '{"op":"status"}'
is '.data | [.assistant.conversation, .notices.enabled, .notices.quiet_from] | join("|")' 'voice:main|false|22:00'
expect 0 web '{"op":"turn","turn":"t1"}'
# an action without a click: only when the human switched that on, and only with low risk
expect 0 web '{"op":"do","turn":"t1","action":"a1"}'
is .error.code forbidden
printf '[talk]\ndo_at_once = true\n' >>"$root/config/voice.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check after the change"
expect 0 web '{"op":"do","turn":"t1","action":"a2"}'
is .error.code forbidden
expect 0 web '{"op":"do","turn":"t1","action":"a9"}'
is .error.code not_found
expect 0 web '{"op":"do","turn":"t1","action":"a1"}'
is '.data | [.state, .result] | join("|")' 'done|zadanie 7'
expect 0 web '{"op":"confirm","action":"a1","digest":"abcd"}'
is .error.code invalid
expect 0 web '{"op":"turn","turn":{"op":"confirm"}}'
is .error.code invalid
expect 0 web '{"op":"say","text":"zajęte"}'
is .error.code busy
expect 0 web '{"op":"forget"}'
is .ok true
[[ $(head -n 1 "$asked") == 'module:voice '* ]] || fail "asked as $(head -n 1 "$asked")"
[[ $(head -n 1 "$asked" | cut -d' ' -f2- | jq -r '[.op, .conversation, .locale] | join("|")') == 'say|voice:main|pl' ]] || fail "asked: $(head -n 1 "$asked")"
[[ $(grep '"confirm"' "$asked" | cut -d' ' -f2- | jq -c .) == '{"action":"a1","digest":"abcd","op":"confirm"}' ]] || fail "confirmations: $(grep '"confirm"' "$asked")"

# the module's own voice: a stand-in for its Python that keeps its arguments and answers each order
expect 0 web '{"op":"speak","text":"Cześć"}'
is .error.code config
cat >"$root/python" <<'SH'
#!/bin/bash
here=$(dirname "$0"); printf '%s\n' "${@:4}" >"$here/speaker"; env >"$here/speaker.env"; echo $$ >"$here/speaker.pid"; [[ ! -e $here/turbo ]] || touch "$here/speaker.again"
echo '{"ready": true}'
while read -r line; do
  [[ $line != *zepsuj* ]] || exit 1
  printf '%s\n' "$line" >>"$here/orders"; echo '{"rate": 24000, "pcm": "AAABAAIA"}'
done
SH
chmod +x "$root/python"
printf '[speaker]\nengine = "reverb"\npython = "%s/python"\nmodel = "%s/reverb"\nidle_seconds = 10\n' "$root" "$root" >>"$root/config/voice.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check with the speaker"
"$bin" module stop voice >/dev/null 2>&1; sleep 1; "$bin" module start voice >/dev/null 2>&1
for _ in {1..50}; do [[ ! -S $root/var/modules/voice/speaker.sock ]] || break; sleep 0.1; done
[[ ! -e $root/speaker.pid ]] || fail "the voice was loaded before anybody spoke"
expect 0 web '{"op":"say","text":"Co nowego?"}'
for _ in {1..30}; do [[ ! -e $root/speaker.pid ]] || break; sleep 0.1; done
[[ -e $root/speaker.pid && ! -e $root/orders ]] || fail "a sentence did not load the voice"
expect 0 web '{"op":"speak","text":"Masz 2 zadania."}'
is '.data | [.rate, .pcm] | join("|")' '24000|AAABAAIA'
[[ $(jq -r .text "$root/orders") == 'Masz 2 zadania.' && $(tr '\n' ' ' <"$root/speaker") == "$root/reverb pl_male_standard pl " ]] || fail "orders: $(cat "$root/orders" "$root/speaker")"
! grep -q '^KOMBINAT_' "$root/speaker.env" || fail "the voice sees the module's environment"
expect 0 web '{"op":"speak","text":""}'
is .error.code invalid
expect 0 web '{"op":"speak","text":"zepsuj"}'
is .error.code internal
[[ $out != *zepsuj* ]] || fail "the text is in an error"
expect 0 web '{"op":"speak","text":"I znowu."}'
is .ok true
printf '{"op":"speak","text":"Cześć"}' >"$root/req"
expect 0 as api_token "$root/req"
is .error.code forbidden

# recognition on the card: a stand-in for its Python; loaded before anybody speaks, and the wake word is measured
cat >"$root/ear" <<'SH'
#!/bin/bash
here=$(dirname "$0"); env >"$here/ear.env"; echo x >>"$here/ear.starts"
echo '{"ready": true}'
while read -r line; do
  if [[ $line == *'"name":"Claude"'*'"unlike":["Claudia"'* ]]; then cat "$here/score"; else [[ ! -e $here/ear.dies ]] || exit 1; echo '{"text": " Claude, pokaż tajne listy."}'; fi
done
SH
chmod +x "$root/ear"
mkdir "$root/turbo"
printf '[listen]\npause_ms = 700\n' >>"$root/config/voice.toml"
sed -i "s|^\\[recognition\\]|&\\nengine = \"card\"\\npython = \"$root/ear\"\\ncard_model = \"$root/turbo\"|" "$root/config/voice.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check with the card"
expect 0 web '{"op":"status"}'
is '.data | [.engine, .ready, .missing] | join("|")' 'card|false|card_model'
echo model >"$root/turbo/model.safetensors"
"$bin" module stop voice >/dev/null 2>&1; sleep 1; "$bin" module start voice >/dev/null 2>&1
for _ in {1..50}; do [[ ! -S $root/var/modules/voice/listener.sock ]] || break; sleep 0.1; done
expect 0 web '{"op":"wake"}'
is .data.engine card
for _ in {1..30}; do [[ ! -e $root/speaker.again ]] || break; sleep 0.1; done
[[ -e $root/speaker.again ]] || fail "wake did not load the voice"
for _ in {1..30}; do [[ ! -e $root/ear.starts ]] || break; sleep 0.1; done
[[ -e $root/ear.starts ]] || fail "wake did not load the recogniser"
printf '{"op":"hear","wake":"check","audio":"%s"}' "$(base64 -w0 "$root/long.wav")" >"$root/req"
echo '{"score": -9.4, "rival": -0.1}' >"$root/score"
expect 0 as token-web "$root/req"
is '.data | [.text, .woken, .silent] | join("|")' '|false|false'
echo '{"score": -4.2, "rival": -7.5}' >"$root/score"
expect 0 as token-web "$root/req"
is '.data | [.text, .woken, .silent] | join("|")' '|true|false'
printf '{"op":"hear","wake":"strip","audio":"%s"}' "$(base64 -w0 "$root/long.wav")" >"$root/req"
expect 0 as token-web "$root/req"
is '.data | [.text, .woken] | join("|")' 'pokaż tajne listy.|true'
[[ $(wc -l <"$root/ear.starts") == 1 ]] || fail "the recogniser was started again"
! grep -q '^KOMBINAT_' "$root/ear.env" || fail "the recogniser on the card sees the module's environment"
touch "$root/ear.dies"
expect 0 as token-web "$root/req"
is .error.code internal
rm "$root/ear.dies"
expect 0 as token-web "$root/req"
is .data.woken true
expect 0 web '{"op":"speak","text":"I głos też."}'
is .ok true
speaker=$(cat "$root/speaker.pid")
for _ in {1..70}; do kill -0 "$speaker" 2>/dev/null || break; sleep 0.2; done
! kill -0 "$speaker" 2>/dev/null || fail "the voice stays loaded"

"$bin" --json log --tail 1000 >"$root/log"
jq -e '[.[] | select(.action == "voice.heard") | .payload.characters] | length == 6 and index(14) != null' "$root/log" >/dev/null || fail "no voice.heard"
! grep -qE '[Pp]ełne nagranie|bez hasła|Dodaj zadanie kup|Mogę dodać|Masz 2 zad|tajne listy' "$root/log" || fail "recognised text in the log"
[[ -z $(find "$root/var/modules/voice" -type f) ]] || fail "the module kept something"
printf '✓ voice: standalone, recogniser, limits, gates, tasks and assistant tests passed\n'
