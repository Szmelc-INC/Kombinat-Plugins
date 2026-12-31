// The ear and the growing answer of ui/page.js in a made-up browser: page.sh runs this beside a copy of the page.
import assert from 'node:assert/strict';

const sleep = (ms) => new Promise((r) => { setTimeout(r, ms); });
const tones = [];
let tap = null;
const node = () => ({ frequency: {}, gain: { setValueAtTime() {}, exponentialRampToValueAtTime() {} }, connect: (x) => x, stop() {}, start() { tones.push(this.frequency.value); } });
globalThis.AudioContext = class {
  constructor() { Object.assign(this, { state: 'running', currentTime: 0, destination: {}, audioWorklet: { addModule: async () => {} } }); }
  resume() { return Promise.resolve(); }
  close() {}
  createMediaStreamSource() { return node(); }
  createOscillator() { return node(); }
  createGain() { return node(); }
  createBuffer(n, length) { const data = new Float32Array(length); return { duration: 0.01, getChannelData: () => data }; }
  createBufferSource() { const s = { connect() {}, stop() {}, start() { setTimeout(() => s.onended(), 10); } }; return s; }
};
globalThis.AudioWorkletNode = class { constructor() { this.port = {}; tap = this.port; } };
globalThis.document = Object.assign(new EventTarget(), { body: { append() {} } });
globalThis.localStorage = { getItem: (k) => (k === 'kombinat.voice.listen' ? '1' : null), setItem() {} };
const track = { stop() {} };
Object.defineProperty(globalThis, 'navigator', { value: {
  permissions: { query: async () => ({ state: 'granted' }) },
  mediaDevices: { getUserMedia: async () => ({ getTracks: () => [track] }) },
} });

const { resume, Script, Cutter } = await import('./page.mjs');

// --- What grows is read once, sentence by sentence; a text that begins anew is read whole.
const s = new Script();
s.grow('Pierwsze zdanie.');
assert.equal(await s.piece(0), 'Pierwsze zdanie.');
s.grow('Pierwsze zdanie. Drugie zdanie.');
assert.equal(await s.piece(1), 'Drugie zdanie.');
const waiting = s.piece(2);
s.grow('Inna odpowiedź.');
assert.equal(await waiting, 'Inna odpowiedź.');
s.end();
assert.equal(await s.piece(3), null);
assert.equal(await new Script('').piece(0), null);

// --- The ear. The recogniser of this test hears the wake word where the first loud sample is 0.5.
const notices = { enabled: false, levels: ['done'], quiet_from: '00:00', quiet_to: '00:00' };
const log = [];
const asked = [];
const spoken = [];
let turns = [];
const wavOf = (q) => new Int16Array(Uint8Array.from(atob(q.audio), (c) => c.charCodeAt(0)).slice(44).buffer);
const wakes = (pcm) => Math.abs(pcm.find((x) => Math.abs(x) > 3000) ?? 0) > 13000;
const ctx = {
  t: (k) => k, lang: 'pl', toast: (x) => assert.fail(x), h: () => ({ style: {}, remove() {} }), events: async ({ action, after }) => {
    if (after === undefined) return log.slice(-1);
    await sleep(10);
    return log.filter((e) => e.id > after && e.action === action);
  },
  api: async (q) => {
    if (q.op === 'status') {
      return { ready: true, engine: 'card', assistant: { name: 'assistant', state: 'ok' }, talk: { speak: true, read: 'all', do_at_once: false, rate: 1 }, listen: { name: 'Claude', pause_ms: 640, follow_seconds: 0 }, record: { max_seconds: 24 }, speaker: 'reverb', language: 'pl', notices };
    }
    if (q.op === 'speak') { spoken.push(q.text); return { rate: 24000, pcm: 'AAAAAAAA' }; }
    if (q.op === 'say') return { turn: 't', state: 'pending', answer: '', speech: '', size: 0 };
    if (q.op === 'turn') { await sleep(20); return turns.shift(); }
    asked.push({ ...q, seconds: q.audio ? wavOf(q).length / 16000 : 0 });
    if (q.op !== 'hear') return {};
    const woken = q.wake === 'strip' || wakes(wavOf(q));
    return { woken, text: q.wake === 'strip' ? 'pokaż zadania' : '' };
  },
};
await resume(ctx);
await sleep(20);
assert.deepEqual(asked.splice(0).map((q) => q.op), ['wake']);
assert.ok(tap?.onmessage, 'the microphone is not open');

// say feeds seconds of sound at a level; the answers come between the pieces, as in life.
async function say(level, seconds) {
  for (let i = 0; i < Math.round(seconds * 125); i++) {
    tap.onmessage({ data: new Float32Array(128).map((_, n) => (n % 2 ? level : -level)) });
    if (i % 10 === 9) await sleep(1);
  }
}
const done = (answer) => ({ turn: 't', state: 'done', answer, speech: 'krótko', size: 9, actions: [] });
const calls = () => asked.splice(0).map((q) => [q.wake, q.op].join());

// Other talk: two looks for it and nothing more, no sound, no text.
await say(0, 1);
await say(0.2, 4);
await say(0, 1);
await sleep(30);
assert.deepEqual(calls(), ['check,hear', 'check,hear']);
assert.equal(tones.length, 0);

// The wake word is found and answered with a sound while the sentence goes on; the text is recognised once.
turns = [done('Masz dwa zadania.')];
await say(0.5, 1);
await say(0.4, 0.5);
assert.equal(tones.length, 2, 'no sound while the human still speaks');
await say(0.4, 1.5);
await say(0, 1);
await sleep(150);
assert.deepEqual(calls(), ['check,hear', 'strip,hear']);
assert.deepEqual(spoken.splice(0), ['Masz dwa zadania.']);
await sleep(350);

// In the middle of other talk, after a short pause: only what begins with it goes on.
turns = [{ turn: 't', state: 'pending', answer: 'Już sprawdzam.', speech: '', size: 15 }, { turn: 't', state: 'pending', answer: 'Są trzy.', speech: '', size: 9 }, done('Są trzy. Jedno czeka.')];
await say(0.2, 3);
await say(0, 0.4);
await say(0.5, 2);
await say(0, 1);
await sleep(300);
const last = asked.at(-1);
assert.equal(last.wake, 'strip');
assert.ok(last.seconds < 3.4, 'the talk before the wake word went along: ' + last.seconds);
assert.deepEqual(spoken.splice(0), ['Już sprawdzam.', 'Są trzy.', 'Jedno czeka.']);
asked.length = 0;
await sleep(350);

// A short sentence, and the wake word alone: then the next sentence needs none.
tones.length = 0;
turns = [done('Dobrze.')];
await say(0.5, 0.7);
await say(0, 1);
await sleep(150);
assert.deepEqual(calls(), ['check,hear', 'strip,hear']);
assert.equal(tones.length, 2);
assert.deepEqual(spoken.splice(0), ['Dobrze.']);
await sleep(350);
turns = [done('Tak.')];
await say(0.5, 0.35);
await say(0, 1);
await sleep(50);
assert.deepEqual(calls(), ['check,hear']);
await say(0.2, 1);
await say(0, 1);
await sleep(150);
assert.deepEqual(calls(), ['strip,hear']);
assert.deepEqual(spoken.splice(0), ['Tak.']);

// Music that never ends delays a notice, and does not stop it; a sentence for Kombinat does.
const clock = Date.now;
let ahead = 0;
Date.now = () => clock() + ahead;
log.push({ id: 1, ts: new Date().toISOString(), action: 'x' });
notices.enabled = true;
await resume(ctx);
await sleep(50);
await say(0.2, 1);
log.push({ id: 2, ts: new Date(Date.now()).toISOString(), actor: 'module:sessions', action: 'notifications.sent', summary: 'Port: skończone', payload: { level: 'done' } });
await say(0.2, 2);
assert.deepEqual(spoken, [], 'a notice did not wait for the talk in the room');
ahead = 16000;
await say(0.2, 2);
await sleep(100);
assert.deepEqual(spoken.splice(0), ['Port: skończone']);
await sleep(400);
turns = [done('Tak.')];
await say(0, 1);
await say(0.5, 2);
log.push({ id: 3, ts: new Date(Date.now()).toISOString(), actor: 'module:sessions', action: 'notifications.sent', summary: 'Drugi: skończone', payload: { level: 'done' } });
await sleep(50);
ahead = 40000;
await say(0.4, 1);
assert.deepEqual(spoken, [], 'a notice broke into a sentence for Kombinat');
await say(0, 1);
for (let i = 0; i < 100 && spoken.length < 2; i++) await say(0, 0.1);
assert.deepEqual(spoken.splice(0), ['Tak.', 'Drugi: skończone']);

// The longest sentence counts from the wake word on.
const cut = new Cutter(640, 2);
const loud = () => new Float32Array(128).fill(0.3);
for (let i = 0; i < 200; i++) assert.notEqual(cut.feed(loud()), 'end');
cut.drop(cut.chunks.at(-1));
assert.equal(cut.count, 512);
process.exit(0);
