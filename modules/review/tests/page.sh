#!/usr/bin/env bash
# Page test: both language packs hold the same keys, the page asks for no other and leaves none unused, never writes
# HTML or loads a picture by address, reaches only projects and worker, stamps nothing, takes its colours from the
# panel's tokens, and counts a mark from the picture and not from the frame around it. Needs no core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
page=$here/ui/page.js css=$here/ui/page.css
fail() { printf '✗ review page: %s\n' "$*" >&2; exit 1; }
keys() { jq -r 'keys[]' "$here/locales/$1.json"; }
diff <(keys en) <(keys pl) >/dev/null || fail "en.json and pl.json hold different keys"
jq -e --slurpfile en "$here/locales/en.json" 'to_entries | all(.key as $k | [.value | scan("\\{[a-z]+\\}")] | sort == ([$en[0][$k] | scan("\\{[a-z]+\\}")] | sort))' "$here/locales/pl.json" >/dev/null || fail "a text loses one of its values"
want=$(
  grep -ohE "'ui\.[a-z.]*[a-z]'" "$page" | tr -d "'"
  grep -ohE '"agent\.[a-z]+"' "$here"/src/internal/rv/request.go | tr -d '"'
  printf '%s\n' title description ui.{before,after} agent.{before,after} ui.send.{one,few,many,other} agent.place.{tl,t,tr,l,c,r,bl,b,br}
)
[[ $(wc -l <<<"$want") -gt 80 ]] || fail "no texts found in the page"
while read -r k; do
  keys pl | grep -qxF "module.review.$k" || fail "no text for $k"
done <<<"$want"
while read -r k; do
  grep -qxF "${k#module.review.}" <<<"$want" || fail "nothing uses $k"
done < <(keys en)
if grep -nE 'innerHTML|outerHTML|insertAdjacentHTML|document\.write|new Image|createObjectURL|\.src *=|<img|url\(' "$page" "$css"; then fail "the page writes HTML or loads an address"; fi
grep -q 'createImageBitmap(new Blob' "$page" || fail "pictures must be drawn from their bytes"
calls=$(grep -oE "other\('[a-z-]+', '[a-z]+'" "$page" | sort -u | tr '\n' ' ')
[[ $calls == "other('projects', 'list' other('worker', 'cancel' other('worker', 'enqueue' other('worker', 'list' other('worker', 'show' " ]] || fail "the page reaches further than it may: $calls"
if grep -nE "'(approvals|approve|claim)'" "$page"; then fail "the page stamps"; fi
if grep -nE '#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(' "$css"; then fail "a colour that is no token"; fi
# the page's own reckoning, when a JavaScript runtime is there
if command -v node >/dev/null; then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  cp "$page" "$tmp/page.mjs"
  cat >"$tmp/test.mjs" <<'JS'
import assert from 'node:assert/strict';
import { fit, frame, kindOf, place, spot } from './page.mjs';
// a wide picture on a square stage has margins above and below, a tall one at its sides
const wide = fit(2000, 1000, 800, 800);
assert.deepEqual(wide, { x: 0, y: 200, w: 800, h: 400 });
assert.deepEqual(spot(wide, 400, 400), { x: 0.5, y: 0.5 });
assert.deepEqual(spot(wide, 0, 200), { x: 0, y: 0 });
assert.deepEqual(spot(wide, 800, 600), { x: 1, y: 1 });
assert.equal(spot(wide, 400, 199), null, 'the margin is not the picture');
assert.deepEqual(spot(wide, 900, 700, true), { x: 1, y: 1 }, 'a frame is held in');
const tall = fit(1000, 2000, 800, 800);
assert.deepEqual(spot(tall, 300, 200), { x: 0.25, y: 0.25 });
assert.equal(spot(tall, 100, 400), null);
// zoomed and moved, the same point of the picture stays the same mark
assert.deepEqual(spot(fit(2000, 1000, 800, 800, 2, 100, -50), 400 + 100 - 400, 400 - 50), { x: 0.25, y: 0.5 });
assert.equal(fit(100, 100, 800, 800).w, 200, 'a small picture grows twice at most');
assert.deepEqual(frame({ x: 0.6, y: 0.5 }, { x: 0.2, y: 0.9 }), { x: 0.2, y: 0.5, w: 0.4, h: 0.4 });
assert.equal(place({ x: 0.9, y: 0.05, w: 0, h: 0 }), 'tr');
assert.equal(place({ x: 0, y: 0, w: 1, h: 1 }), 'c');
assert.equal(place({ x: 1, y: 1, w: 0, h: 0 }), 'br');
const bytes = (s) => Uint8Array.from(s, (c) => c.charCodeAt(0));
assert.equal(kindOf(bytes('\x89PNG\r\n\x1a\n0000')), 'image/png');
assert.equal(kindOf(bytes('\xff\xd8\xff\xe0')), 'image/jpeg');
assert.equal(kindOf(bytes('RIFF1234WEBPVP8 ')), 'image/webp');
assert.equal(kindOf(bytes('GIF89a')), '');
JS
  node "$tmp/test.mjs" || fail "the page's own reckoning"
fi
echo "✓ review page"
