#!/usr/bin/env bash
# Page test: ui/page.js asks only for texts both language packs hold, the packs hold the same keys,
# the page never writes HTML or loads a picture by address, reaches no module but the worker, and
# stamps nothing. Needs no core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
page=$here/ui/page.js
fail() { printf '✗ sessions page: %s\n' "$*" >&2; exit 1; }
keys() { jq -r 'keys[]' "$here/locales/$1.json"; }
diff <(keys en) <(keys pl) >/dev/null || fail "en.json and pl.json hold different keys"
# whole keys in the page, then the ones it builds from a value
want=$(
  grep -oE "'(ui|who|status|fact)\.[a-z_.]*[a-z]'" "$page" | tr -d "'" | grep -vxE 'ui\.(ops|opsbad)'
  printf 'ui.%s\n' talk files facts ops.{one,few,many,other} opsbad.{one,few,many,other} \
    job.{pending_approval,queued,running,"done",failed,cancelled}
  printf 'ui.tell.%s\n' now start sent "read" unread no.{actor,off,full,stopping,starting,settings,agent}
  printf 'who.%s\n' user agent order
  printf 'status.%s\n' waiting failed working ready "done" history
  printf 'fact.%s\n' dir host id pid version started since prompt reason
)
[[ $(wc -l <<<"$want") -gt 90 ]] || fail "no texts found in the page"
while read -r k; do
  keys pl | grep -qxF "module.sessions.$k" || fail "no text for $k"
done <<<"$want"
while read -r k; do
  grep -qxF "${k#module.sessions.}" <<<"$want" || fail "nothing uses $k"
done < <(keys en | grep -E '\.(ui|who|fact)\.')
# Polish plural forms of the operation count
for n in one few many; do jq -e --arg k "module.sessions.ui.ops.$n" '.[$k] | test("^\\{count\\} operacj")' "$here/locales/pl.json" >/dev/null || fail "ui.ops.$n"; done
if grep -nE 'innerHTML|outerHTML|insertAdjacentHTML|document\.write' "$page"; then fail "the page writes HTML"; fi
# pictures come as bytes and go onto a canvas, never by an address
if grep -nE 'new Image|createObjectURL|\.src *=|<img|url\(' "$page"; then fail "the page loads a picture by address"; fi
grep -q 'createImageBitmap(new Blob' "$page" || fail "pictures must be drawn from their bytes"
# the viewer fetches the whole picture again instead of enlarging the small one
grep -q 'await bitmap(place); // the whole picture again' "$page" || fail "the viewer must fetch the whole picture"
grep -q "Escape: close, ArrowLeft: () => step(-1), ArrowRight: () => step(1)" "$page" || fail "the viewer keys"
# the only other module is the worker, as the panel's own actor; nothing is stamped here
calls=$(grep -oE "ctx\.call\('[a-z-]+'" "$page" | sort -u)
[[ $calls == "ctx.call('worker'" ]] || fail "the page reaches other modules: $calls"
if grep -nE "'(approvals|approve|claim)'" "$page"; then fail "the page stamps"; fi
# a conversation open in a terminal is never written to
grep -q "if (s.live && !(s.entrypoint ?? '').startsWith('sdk')) return { why:" "$page" || fail "open conversations must be read only"
# the page at work, when a JavaScript runtime is there: who gets a box, and what becomes of a message
if command -v node >/dev/null; then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  cp "$page" "$tmp/page.mjs"
  node "$here/tests/page.test.mjs" "$tmp/page.mjs" || fail "the page at work"
fi
echo "✓ sessions page"
