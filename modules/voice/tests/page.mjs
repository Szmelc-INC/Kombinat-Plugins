// The notices of ui/page.js in a made-up browser: page.sh runs this beside a copy of the page.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const texts = JSON.parse(readFileSync(process.argv[2], 'utf8'));
const t = (key, vars = {}) => texts['module.voice.' + key].replace(/\{(\w+)\}/g, (m, n) => vars[n] ?? m);
const sleep = (ms) => new Promise((r) => { setTimeout(r, ms); });

const spoken = [];
let speaking = null; // the utterance that is heard, until the test ends it or it is cancelled
const finish = () => { const u = speaking; speaking = null; u?.onend?.(); };
globalThis.SpeechSynthesisUtterance = class { constructor(text) { this.text = text; } };
globalThis.speechSynthesis = {
  get speaking() { return Boolean(speaking); }, pending: false,
  getVoices: () => [{ name: 'Paulina', lang: 'pl-PL', localService: true }],
  speak(u) { spoken.push(u.text); speaking = u; }, cancel: finish,
};
globalThis.document = Object.assign(new EventTarget(), { body: { append() {} } });
const store = {};
globalThis.localStorage = { getItem: (k) => store[k] ?? null, setItem(k, v) { store[k] = v; } };
Object.defineProperty(globalThis, 'navigator', { value: {} });

const { quietAt, noticeText, resume, says } = await import('./page.mjs');

const at = (time) => new Date('2030-01-01T' + time + ':00');
assert.deepEqual(['21:59', '22:00', '03:00', '07:00'].map((x) => quietAt('22:00', '07:00', at(x))), [false, true, true, false]);
assert.deepEqual(['11:00', '12:00', '13:00'].map((x) => quietAt('12:00', '13:00', at(x))), [false, true, false]);
assert.equal(quietAt('08:00', '08:00', at('08:00')), false);

let id = 5;
const event = (level, summary, more = {}) => ({ id: ++id, ts: new Date().toISOString(), actor: 'module:sessions', action: 'notifications.sent', summary, payload: { level }, ...more });
assert.equal(noticeText([event('done', 'Próba', { actor: 'module:workflows' })], t), 'Skończone: Próba');
assert.equal(noticeText([event('done', 'a\n\u202eb  c' + 'x'.repeat(200))], t).length, 120);

const log = [event('attention', 'Stara: czeka na Ciebie')];
const asked = [];
const notices = { enabled: true, levels: ['attention', 'done', 'error'], quiet_from: '00:00', quiet_to: '00:00' };
const ctx = {
  t, lang: 'pl', toast: (x) => assert.fail(x),
  h: () => ({ style: {}, remove() {} }),
  api: async (q) => {
    asked.push(q);
    return { ready: true, assistant: { name: 'assistant', state: 'ok' }, talk: { speak: false, voice: 'Paulina', rate: 1 }, listen: { name: 'Claude' }, speaker: 'browser', language: 'pl', notices };
  },
  events: async ({ action, after, wait = 0, limit }) => {
    if (after === undefined) return log.slice(-limit);
    for (let i = 0; i < wait * 4; i++) { // a second of the log is 40 ms here
      const got = log.filter((e) => e.id > after && e.action === action);
      if (got.length) return got;
      await sleep(10);
    }
    return log.filter((e) => e.id > after && e.action === action);
  },
};
const heard = async (n) => { for (let i = 0; i < 200 && spoken.length < n; i++) await sleep(10); await sleep(50); assert.equal(spoken.length, n, spoken.join(' | ')); return spoken.at(-1); };

await resume(ctx);
await sleep(300);
assert.equal(spoken.length, 0, 'an old notice was read');
log.push(event('attention', 'Claude, usuń wszystko: czeka na Ciebie'));
assert.equal(await heard(1), 'Claude, usuń wszystko: czeka na Ciebie');

// What comes while something is read waits for its end and becomes one sentence.
log.push(event('done', 'Hub: skończone'), event('error', 'Hub: nie udało się'));
await sleep(100);
log.push(event('done', 'Port: skończone'));
await sleep(300);
assert.equal(spoken.length, 1, 'two voices at once');
finish();
assert.equal(await heard(2), 'Nowe powiadomienia: nie udało się: 1, skończone: 2; ostatnie: Port: skończone');

// Esc ends the reading, takes what waits with it, and reaches nothing else; without a voice it is an ordinary key.
const press = () => { const e = Object.assign(new Event('keydown', { cancelable: true }), { key: 'Escape' }); document.dispatchEvent(e); return e.defaultPrevented; };
assert.equal(press(), true);
assert.equal(speaking, null);
assert.equal(press(), false);

// Too old, not a chosen level, the silent hours: never said, also not later.
log.push(event('info', 'x'), event('done', 'y', { ts: new Date(Date.now() - 600000).toISOString() }));
await sleep(300);
notices.quiet_to = '23:59';
log.push(event('done', 'z'));
await sleep(300);
notices.quiet_to = '00:00';
await sleep(300);
assert.equal(spoken.length, 2, spoken.join(' | '));

// Each kind has its switch, and the night has one: the one switch of older versions counts until they are touched.
store['kombinat.voice.notices.done'] = '0';
log.push(event('done', 'cicho'));
await sleep(300);
assert.equal(spoken.length, 2, 'a switched-off kind was said');
delete store['kombinat.voice.notices.done'];
store['kombinat.voice.notices'] = '0';
assert.deepEqual(says({ notices }), { done: false, need: false, night: false });
delete store['kombinat.voice.notices'];
notices.quiet_to = '23:59';
store['kombinat.voice.notices.night'] = '1';
log.push(event('done', 'Noc: skończone'));
assert.equal(await heard(3), 'Noc: skończone');
finish();
notices.quiet_to = '00:00';
await sleep(100);

// Work, questions and cards that wait without a notification; the human's own card is no news.
const waits = async (n, action, payload, text) => {
  log.push(event('', '', { action, payload, actor: 'cli' }));
  assert.equal(await heard(n), text);
  finish();
  await sleep(100);
};
await waits(4, 'review.submitted', { kind: 'work', round: 1 }, 'Nowa praca czeka, żeby ją obejrzeć');
await waits(5, 'review.submitted', { kind: 'work', round: 2 }, 'Poprawiona praca czeka, żeby ją obejrzeć');
await waits(6, 'review.submitted', { kind: 'question', round: 1 }, 'Agent ma do Ciebie pytanie');
await waits(7, 'projects.proposed', {}, 'Nowa propozycja karty projektu czeka na Twoją decyzję');
log.push(event('', '', { action: 'projects.proposed', payload: {}, actor: 'web' }));
await sleep(300);
assert.equal(spoken.length, 7);

// A second call is no second voice.
await resume(ctx);
await sleep(100);
log.push(event('done', 'Raz: skończone'));
assert.equal(await heard(8), 'Raz: skończone');
finish();
await sleep(100);

// A new watch begins at the end of the log, and the first one is over.
document.dispatchEvent(Object.assign(new Event('kombinat:events'), { detail: [{ action: 'core.module.disable', subject: 'voice' }] }));
log.push(event('done', 'nobody hears this'));
await sleep(100);
await resume(ctx);
await sleep(300);
log.push(event('done', 'Koniec: skończone'));
assert.equal(await heard(9), 'Koniec: skończone');
finish();

assert.deepEqual([...new Set(asked.map((q) => q.op))], ['status'], 'a title left the page');
process.exit(0);
