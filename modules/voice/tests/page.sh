#!/usr/bin/env bash
# Page test: every text the page asks for is in both language packs, it never writes HTML, and, where
# node is there, its notices and its ear behave in a made-up browser (page.mjs, ear.mjs). Needs no core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
page=$here/ui/page.js
fail() { printf '✗ voice page: %s\n' "$*" >&2; exit 1; }
keys() { jq -r 'keys[]' "$here/locales/$1.json"; }
diff <(keys en) <(keys pl) >/dev/null || fail "en.json and pl.json hold different keys"
want=$(
  { grep -oE "\bt\('ui\.[a-z_.]*[a-z]'" "$page" || true; } | cut -d"'" -f2
  printf 'ui.%s\n' notice.{,count.}{info,attention,done,error,elevated} notice.{look,again,ask,card} ear.{waiting,open,checking,hearing,thinking,asleep}
)
[[ $(wc -l <<<"$want") -gt 40 ]] || fail "no texts found in the page"
while read -r k; do
  keys pl | grep -qxF "module.voice.$k" || fail "no text for $k"
done <<<"$want"
if grep -nE 'innerHTML|outerHTML|insertAdjacentHTML|document\.write' "$page"; then fail "the page writes HTML"; fi
if ! command -v node >/dev/null; then
  echo "✓ voice page: texts (without node its notices and its ear are not tested)"
  exit 0
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp "$page" "$tmp/page.mjs"
cp "$here/tests/page.mjs" "$tmp/test.mjs"
cp "$here/tests/ear.mjs" "$tmp/ear.mjs"
node "$tmp/test.mjs" "$here/locales/pl.json" || fail "the notices are wrong"
node "$tmp/ear.mjs" || fail "the ear is wrong"
echo "✓ voice page: texts, notices, ear"
