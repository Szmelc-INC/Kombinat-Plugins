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
  printf 'who.%s\n' user agent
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
# a refusal of the worker never reaches the human as the worker's own flag
grep -q "way.args, '--prompt', said).catch((err) => refused(open, err))" "$page" || fail "a refused message must be put in plain words"
for lang in en pl; do
  jq -e '.["module.sessions.ui.send.workflows"] | test("Workflows|Przepływy pracy")' "$here/locales/$lang.json" >/dev/null || fail "$lang: a stage must say where remarks go"
done
# who may write on, when a JavaScript runtime is there
if command -v node >/dev/null; then
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  cp "$page" "$tmp/page.mjs"
  cat >"$tmp/test.mjs" <<'JS'
import assert from 'node:assert/strict';
import { turnsOf } from './page.mjs';
const job = (id, by, reply, more = {}) => ({ id, session: 's', requested_by: by, started_at: 'x', state: 'done', reply, ...more });
const other = { ok: false, why: 'requester' };
assert.equal(turnsOf([job(1, 'web')], 'another'), null);
// a job from the command line: the worker says that the panel may answer it
let t = turnsOf([job(53, 'cli', { ok: true, gated: true })], 's');
assert.deepEqual([t.from.id, t.theirs], [53, false]);
// a stage of a workflow, also while it waits
assert.equal(turnsOf([job(1, 'module:workflows', other)], 's').theirs, true);
assert.equal(turnsOf([job(1, 'module:workflows', other, { state: 'pending_approval', started_at: undefined })], 's').theirs, true);
// the worker's word counts, not a list of names here
assert.equal(turnsOf([job(1, 'cli', other)], 's').theirs, true);
// a turn that never ran: a message goes on from the one before it
t = turnsOf([job(3, 'cli', { ok: false, why: 'unstarted' }, { state: 'cancelled', started_at: undefined }), job(2, 'web', { ok: true }), job(1, 'cli', { ok: false, why: 'later' })], 's');
assert.deepEqual([t.last.id, t.from.id, t.theirs], [3, 2, false]);
// a worker that does not say it: by the requester, as before
assert.equal(turnsOf([job(1, 'cli')], 's').theirs, false);
assert.equal(turnsOf([job(1, 'module:assistant')], 's').theirs, true);
JS
  node "$tmp/test.mjs" || fail "who may write on"
fi
echo "✓ sessions page"
