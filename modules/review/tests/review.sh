#!/usr/bin/env bash
# Review tests: standalone, then through the core. Pictures are made here. go test covers marks, pictures and drawing.
# Run by the repository's check with KOMBINAT_BIN set to a core built in its checkout.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
root=$(mktemp -d)
trap 'rm -rf "$root"' EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
unset KOMBINAT_ACTOR KOMBINAT_CONFIG KOMBINAT_DATA KOMBINAT_EVENTS KOMBINAT_BUS
fail() { printf '✗ review: %s\n' "$*" >&2; exit 1; }
expect() {
  local want=$1 rc=0
  shift
  out=$("$@" 2>"$root/.stderr") || rc=$?
  err=$(cat "$root/.stderr")
  [[ $rc == "$want" ]] || fail "$* exited $rc, want $want; stdout: $out; stderr: $err"
}
is() { [[ $(jq -r "$1" <<<"$out") == "$2" ]] || fail "$1 is $(jq -r "$1" <<<"$out"), want $2: $out"; }
has() { [[ $out$err == *"$1"* ]] || fail "no \"$1\" in: $out$err"; }
base64 -d >"$root/one.png" <<<'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII='

# ---- standalone ------------------------------------------------------------------------
(cd "$here" && CGO_ENABLED=0 go test ./... >"$root/.gotest" 2>&1 && CGO_ENABLED=0 go build -o "$root/review" ./src/cli && CGO_ENABLED=0 go build -o "$root/api" ./src/api) || fail "go: $(cat "$root/.gotest")"
expect 0 "$root/review" help
expect 2 "$root/review" nope
expect 5 "$root/review" list
expect 5 env KOMBINAT_CONFIG='{"review":{"later_hours":0}}' "$root/review" config
mkdir "$root/data"
expect 0 env KOMBINAT_DATA="$root/data" "$root/review" list
expect 4 env KOMBINAT_DATA="$root/data" "$root/review" show 1
expect 2 env KOMBINAT_DATA="$root/data" "$root/api" <<<'nonsense'

# ---- through the core --------------------------------------------------------------------
mkdir -p "$root/modules" "$root/config"
cp -R "$here" "$root/modules/review"
diff <("$bin" --json config show review | jq -S .) <("$root/review" config | jq -S .) >/dev/null || fail "config.default.toml and src/internal/rv/config.go disagree"
"$bin" module check >/dev/null 2>&1 || fail "module check: $("$bin" module check 2>&1)"
"$bin" module enable review >/dev/null 2>&1 || fail "enable"
rv() { "$bin" module run review -- --json "$@" </dev/null; }
submit() { "$bin" module run --stdin review -- --json submit <<<"$1"; }

expect 0 submit '{"project":"cabin","title":"Secret light","after":"'"$root"'/one.png","job":7}'
is '[.data.item.id, .data.item.state, .data.item.round] | join(" ")' '1 open 1'
expect 0 submit '{"project":"cabin","kind":"question","title":"Which map first?","options":[{"label":"Cabin"},{"label":"Mill"}]}'
expect 2 submit '{"title":"no such picture","after":"'"$root"'/none.png"}'
expect 0 rv counts
is '.data.cabin' 2
expect 0 rv mark 1 after 0.5 0.5 'secret remark'
expect 0 rv decide 1 fix 'secret note'
is '.data.item.state' fix
has 'secret remark'
expect 0 rv decide 2 answer Cabin
expect 0 rv answers --project cabin
is '.data.answers | length' 2
expect 0 "$bin" module run review -- answers --project cabin
has 'Cabin'
expect 0 rv undo 2
expect 0 submit '{"project":"cabin","title":"Secret light","after":"'"$root"'/one.png","replaces":1}'
is '[.data.item.id, .data.item.state, .data.item.round, .data.item.past[0].marks[0].text] | join(" ")' '1 open 2 secret remark'
expect 0 rv image 1 after
expect 0 rv withdraw 2
expect 0 rv counts
is '.data.cabin' 1

# the log tells what happened and nothing of what was said
expect 0 "$bin" --json log
has 'review.submitted'
has 'review.decided'
[[ ${out,,} != *secret* && $out != *one.png* ]] || fail "the log holds content"
echo "✓ review"
