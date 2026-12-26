#!/usr/bin/env bash
# One question to an OpenAI-compatible service: the prompt on stdin, the answer on stdout, a non-zero exit on
# failure with the reason as the last line of stderr. The model gets no tools. The worker runs it as
#   bash adapter.sh --url URL --model MODEL [--timeout SECONDS] [--key-file FILE]
# With --models instead of --model it prints how many models the service lists.
# The key is read here, at call time, and reaches curl through a pipe: never an argument, a file or a message.
# shellcheck disable=SC2016 # the single-quoted programs are jq, not shell
set -euo pipefail
LC_ALL=C # ranges such as [!-~] mean ASCII, whatever the locale
umask 077
die() { # die CODE TEXT
  printf 'tokens-router: %s\n' "$2" >&2
  exit "$1"
}
url='' model='' timeout=300 key_file='' key='' list=false
while (($#)); do
  if [[ $1 == --models ]]; then
    list=true
    shift
    continue
  fi
  (($# >= 2)) || die 2 "$1 needs a value"
  case $1 in
    --url) url=$2 ;;
    --model) model=$2 ;;
    --timeout) timeout=$2 ;;
    --key-file) key_file=$2 ;;
    *) die 2 "unknown argument" ;;
  esac
  shift 2
done
path='(/[A-Za-z0-9._~-]+)*'
local_re="^http://(127\\.0\\.0\\.1|localhost|\\[::1\\]):[0-9]{1,5}$path\$"
public_re="^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$path\$"
# Plain http only on this machine: a key and a prompt never cross a network unencrypted.
[[ $url =~ $local_re || $url =~ $public_re ]] || die 2 "the URL must be https, or http on this machine"
[[ $timeout =~ ^[1-9][0-9]{0,3}$ ]] || die 2 "--timeout must be 1-9999 seconds"
$list || [[ $model =~ ^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$ ]] || die 2 "--model is missing or refused"
for tool in jq curl; do command -v "$tool" >/dev/null || die 1 "$tool is not on PATH"; done

if [[ -n $key_file ]]; then
  # Only this module's own files: the core's tokens lie in the same directory.
  [[ $key_file =~ ^/.*/secrets/tokens-router(-[a-z0-9]+)*$ ]] || die 2 "the key file must be secrets/tokens-router or secrets/tokens-router-NAME"
  [[ -f $key_file && -r $key_file ]] || die 1 "no key in secrets/${key_file##*/}"
  [[ -z $(find -L "$key_file" -maxdepth 0 -perm /077) ]] || die 1 "secrets/${key_file##*/} must be readable by its owner only (chmod 600)"
  IFS= read -r key <"$key_file" || [[ -n $key ]] || die 1 "secrets/${key_file##*/} is empty"
  key=${key%$'\r'}
  [[ $key =~ ^[!-~]{1,1000}$ ]] || die 1 "secrets/${key_file##*/} does not hold a key on its first line"
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
headers() {
  printf 'Content-Type: application/json\n'
  [[ -z $key ]] || printf 'Authorization: Bearer %s\n' "$key"
}
# No .curlrc, no proxy, no redirects.
ask() {
  curl -q -g -sS --noproxy '*' --proto '=http,https' --connect-timeout 10 --max-time "$timeout" \
    --max-filesize 4194304 -o "$tmp/body" -w '%{http_code}' -H @<(headers) "$@" 2>"$tmp/err"
}
rc=0
if $list; then
  code=$(ask "$url/models") || rc=$?
else
  jq -Rsc --arg model "$model" '{model: $model, stream: false, messages: [{role: "user", content: .}]}' >"$tmp/request"
  jq -e '.messages[0].content | test("\\S")' "$tmp/request" >/dev/null || die 2 "the prompt is empty"
  code=$(ask --data-binary "@$tmp/request" "$url/chat/completions") || rc=$?
fi
case $rc in
  0) ;;
  7) die 1 "nothing answers at $url" ;;
  28) die 1 "no answer from $url within $timeout seconds" ;;
  63) die 1 "the answer from $url is larger than 4 MiB" ;;
  *) die 1 "the request to $url failed (curl $rc)" ;;
esac

# What the service says about a failure is its text: one short line, without control characters or the key.
if [[ $code != 2* ]]; then
  why=$(jq -r '[.error.message?, .message?, .error?, .detail?] | map(strings) | .[0] // ""' "$tmp/body" 2>/dev/null) || why=''
  [[ -z $key ]] || why=${why//"$key"/[key]}
  why=$(printf '%s' "$why" | tr -s '[:cntrl:][:space:]' ' ')
  why=${why:0:200}
  case $code in
    3*) die 1 "HTTP $code: $url wants to send the request elsewhere; refused" ;;
    401 | 403) die 1 "HTTP $code: the key is missing or refused${why:+: $why}" ;;
    429) die 1 "HTTP 429: rate limit${why:+: $why}" ;;
    *) die 1 "HTTP $code${why:+: $why}" ;;
  esac
fi
if $list; then
  jq -er '.data | arrays | length' "$tmp/body" 2>/dev/null || die 1 "$url answers, but not with a list of models"
  exit 0
fi
jq -r '.choices[0].message.content
  | if type == "array" then map(.text? // "" | strings) | join("") elif type == "string" then . else "" end' \
  "$tmp/body" >"$tmp/answer" 2>/dev/null || die 1 "$url did not answer in the expected shape"
if ! grep -q '[^[:space:]]' "$tmp/answer"; then
  if jq -e '.choices[0].message.tool_calls | arrays | length > 0' "$tmp/body" >/dev/null 2>&1; then
    die 1 "the model asked for a tool; these agents have none"
  fi
  die 1 "the model returned no answer"
fi
cat "$tmp/answer"
if [[ $(jq -r '.choices[0].finish_reason // ""' "$tmp/body") == length ]]; then
  printf 'tokens-router: the model stopped at its length limit; the answer is cut\n' >&2
fi
