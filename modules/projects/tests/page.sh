#!/usr/bin/env bash
# Page test: both language packs hold the same keys, the page asks for no other, never writes HTML, reaches no
# module but review and only reads there, and its colours are the panel's tokens. Needs no core.
set -euo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
page=$here/ui/page.js css=$here/ui/page.css
fail() { printf '✗ projects page: %s\n' "$*" >&2; exit 1; }
keys() { jq -r 'keys[]' "$here/locales/$1.json"; }
diff <(keys en) <(keys pl) >/dev/null || fail "en.json and pl.json hold different keys"
want=$(
  grep -oE "'(ui|draft|form)\.[a-z.]*[a-z]'" "$page" | tr -d "'"
  printf '%s\n' title description ui.files.{one,few,many,other} field.{title,about,shape,folders,exclude,may,never,knowledge} \
    work.{open,later,accepted,fix,answered,withdrawn} shape.{house,bug,cube,crack,tower}
)
[[ $(wc -l <<<"$want") -gt 60 ]] || fail "no texts found in the page"
while read -r k; do
  keys pl | grep -qxF "module.projects.$k" || fail "no text for $k"
done <<<"$want"
while read -r k; do
  grep -qxF "${k#module.projects.}" <<<"$want" || fail "nothing uses $k"
done < <(keys en)
if grep -nE 'innerHTML|outerHTML|insertAdjacentHTML|document\.write|new Image|url\(' "$page" "$css"; then fail "the page writes HTML or loads an address"; fi
calls=$(grep -oE "ctx\.call\('[a-z-]+'|review\('[a-z]+'" "$page" | sort -u | tr '\n' ' ')
[[ $calls == "ctx.call('review' review('counts' review('list' " ]] || fail "the page reaches further than it may: $calls"
grep -q "op, name: p.name, stamp: p.stamp" "$page" || fail "a decision must name the proposal that was read"
if grep -nE '#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(' "$css"; then fail "a colour that is no token"; fi
# the page's own reckoning, when a JavaScript runtime is there
if command -v node >/dev/null; then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  cp "$page" "$tmp/page.mjs"
  cat >"$tmp/test.mjs" <<'JS'
import assert from 'node:assert/strict';
import { changes, shownPath, slug } from './page.mjs';
assert.equal(slug('Żółty dom 2!', []), 'zolty-dom-2');
assert.equal(slug('Dom', ['dom', 'dom-2']), 'dom-3');
assert.equal(slug('…', []), 'project');
assert.equal(shownPath('/mnt/c/Work/a b'), 'C:\\Work\\a b');
assert.equal(shownPath('/mnt/d'), 'D:\\');
assert.equal(shownPath('/srv/a'), '/srv/a');
const card = { title: 'A', about: '', shape: 'cube', folders: ['/a'], exclude: [], may: ['x', 'y'], never: [], knowledge: [] };
assert.deepEqual(changes(card, { ...card, about: 'b', may: ['y', 'z'] }), [{ key: 'about', gone: [], added: ['b'] }, { key: 'may', gone: ['x'], added: ['z'] }]);
assert.deepEqual(changes(null, card).map((x) => x.key), ['title', 'shape', 'folders', 'may']);
assert.deepEqual(changes(card, card), []);
JS
  node "$tmp/test.mjs" || fail "the page's own reckoning"
fi
echo "✓ projects page"
