#!/usr/bin/env bash
# Web interface tests: a real core and a real web server in a throwaway root.
# Run by `make modules-test` with KOMBINAT_BIN set to the built core; loopback only.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
bin=${KOMBINAT_BIN:?KOMBINAT_BIN must point at the built kombinat binary}
fail() { printf '✗ interfaces-web: %s\n' "$*" >&2; exit 1; }
if ! command -v go >/dev/null 2>&1; then
  [[ -z ${KOMBINAT_REQUIRE_RUNTIMES:-} ]] || fail "go is required (KOMBINAT_REQUIRE_RUNTIMES)"
  printf -- '- interfaces-web: skipped, go is missing\n'
  exit 0
fi
root=$(mktemp -d)
pids=()
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait
  rm -rf "$root"
}
trap cleanup EXIT
export KOMBINAT_ROOT=$root NO_COLOR=1
wait_for() { # wait_for FILE
  for _ in $(seq 100); do
    if [[ -s $1 ]]; then return 0; fi
    sleep 0.1
  done
  fail "no $1"
}

mkdir -p "$root/modules/hello" "$root/config"
cp -R "$here" "$root/modules/interfaces-web"
cp -R "$here/../hello/." "$root/modules/hello"
mkdir -p "$root/modules/hello/ui"
printf 'export default () => {};\n' >"$root/modules/hello/ui/page.js"
printf '[api]\nport = 0\n' >"$root/config/core.local.toml"
printf '[server]\nport = 0\n' >"$root/config/interfaces-web.local.toml"
"$bin" module check >/dev/null 2>&1 || fail "module check"
(cd "$here" && CGO_ENABLED=0 go build -o "$root/web" ./src/ui) || fail "build"

# Started before the core, the web server waits for it.
"$root/web" 2>"$root/web.log" &
pids+=($!)
"$bin" module enable interfaces-web >/dev/null 2>&1
"$bin" serve 2>"$root/core.log" &
core=$!
pids+=("$core")
data=$root/var/modules/interfaces-web
wait_for "$data/ui.json"
url=$(jq -r .url "$data/ui.json")
[[ $url == http://127.0.0.1:* ]] || fail "url: $url"
code() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
[[ $(code "$url/") == 200 ]] || fail "index"
for f in app.js lib.js szmelc.css panel.css signal.css signal-sans-latin.woff2 signal-mono-latin-ext.woff2 icon.svg; do [[ $(code "$url/static/$f") == 200 ]] || fail "static/$f"; done
[[ $(curl -sI "$url/static/signal-sans-latin.woff2") == *'font/woff2'* ]] || fail "font type"
[[ $(code -H 'Host: evil.example' "$url/") == 403 ]] || fail "foreign Host"
[[ $(code -H 'Origin: http://evil.example' "$url/") == 403 ]] || fail "foreign Origin"
[[ $(code "$url/api/modules") == 401 ]] || fail "a session is required"

# The link works once and gives a session; the core token never reaches the browser.
link=$("$bin" module run interfaces-web -- link)
[[ $link == "$url/#login="* ]] || fail "link: $link"
login() { curl -s -H 'Content-Type: application/json' -d "{\"code\":\"${link##*=}\"}" "$url/login"; }
session=$(login | jq -r .data.session)
[[ ${#session} == 64 ]] || fail "login"
[[ $(login | jq -r .ok) == false ]] || fail "the link must work once"
auth=(-H "Authorization: Bearer $session")
if grep -rq "$session" "$data"; then fail "the session is stored in plain text"; fi
[[ $(curl -s "${auth[@]}" "$url/api/modules" | jq '.data|length') == 2 ]] || fail "proxied modules"
[[ $(curl -s "${auth[@]}" "$url/boot" | jq -c '.data.pages') == '["hello"]' ]] || fail "boot pages"
[[ $(code "$url/doc/hello") == 401 ]] || fail "documentation needs a session"
[[ $(curl -s "${auth[@]}" "$url/doc/hello" | jq -r .data.text) == "# Hello"* ]] || fail "documentation"
for bad in nope ..%2fhello Hello; do [[ $(code "${auth[@]}" "$url/doc/$bad") == 404 ]] || fail "doc/$bad"; done
for path in / /boot /doc/hello /api/modules /api/config /api/events; do
  if curl -s "${auth[@]}" "$url$path" | grep -qF "$(cat "$root/secrets/api_token")"; then fail "the core token leaked in $path"; fi
done

# Lifecycle and runs through the panel, and module pages of running modules only.
post() { curl -s "${auth[@]}" -H 'Content-Type: application/json' -d "${2:-{\}}" "$url$1"; }
[[ $(code "$url/m/hello/page.js") == 404 ]] || fail "the page of a disabled module"
[[ $(post /api/modules/hello/enable | jq -r .ok) == true ]] || fail "enable"
[[ $(code "$url/m/hello/page.js") == 200 ]] || fail "the page of a running module"
[[ $(code "$url/m/hello/locales/pl.json") == 200 ]] || fail "module texts"
[[ $(code "$url/m/hello/module.json") == 404 ]] || fail "only the page and the texts are served"
[[ $(post /api/modules/hello/run '{"entrypoint":"cli","args":["Web"]}' | jq -r .data.stdout) == 'Hello, Web!' ]] || fail "run"
[[ $(code -X POST "${auth[@]}" "$url/api/modules/hello/disable") == 415 ]] || fail "JSON is required"
[[ $(post /api/events '{"action":"x.y"}' | jq -r .ok) == false ]] || fail "only listed routes are proxied"
actions=$("$bin" --json log --tail 50 | jq -r '[.[].action]|join(" ")')
for a in interfaces-web.start interfaces-web.link interfaces-web.login; do
  [[ " $actions " == *" $a "* ]] || fail "no event $a in: $actions"
done

# A module placed under the running core and web server has its page at once.
sed_name() { sed -i "s/hello\\./late./g; s/\"name\": \"hello\"/\"name\": \"late\"/; s/^name: hello$/name: late/" "$@"; }
cp -R "$root/modules/hello" "$root/modules/late"
sed_name "$root/modules/late/module.json" "$root/modules/late/SKILL.md" "$root"/modules/late/locales/*.json
[[ $(post /api/modules/late/enable | jq -r .ok) == true ]] || fail "enable a module placed later"
[[ $(curl -s "${auth[@]}" "$url/boot" | jq -c '.data.pages') == '["hello","late"]' ]] || fail "boot pages of a late module"
[[ $(code "$url/m/late/page.js?v=7") == 200 ]] || fail "the page of a late module"

# Logout, then the module off, then the core gone.
post /logout >/dev/null
[[ $(code "${auth[@]}" "$url/boot") == 401 ]] || fail "logout"
link=$("$bin" module run interfaces-web -- link)
session=$(login | jq -r .data.session)
auth=(-H "Authorization: Bearer $session")
"$bin" module disable interfaces-web >/dev/null 2>&1
sleep 2.1
[[ $(code "${auth[@]}" "$url/api/modules") == 503 ]] || fail "a disabled module must refuse"
if "$bin" module run interfaces-web -- link >/dev/null 2>&1; then fail "a disabled module must not run"; fi
kill "$core"
wait "$core" || true
sleep 2.1
[[ $(code "${auth[@]}" "$url/api/modules") == 502 ]] || fail "core offline"
printf '✓ interfaces-web: server, session, proxy, pages and lifecycle tests passed\n'
