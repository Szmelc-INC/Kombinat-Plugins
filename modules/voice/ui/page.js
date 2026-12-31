// Voice page: hold to talk, or say the wake word; the text, the answer. Everything shown is data
// and only ever becomes text nodes. The panel serves one script per module, so this
// file is also the sound tap that the browser loads into its audio thread.
if (typeof AudioWorkletProcessor !== 'undefined') {
  registerProcessor('voice-tap', class extends AudioWorkletProcessor {
    process(inputs) {
      if (inputs[0][0]) this.port.postMessage(inputs[0][0].slice());
      return true;
    }
  });
}

const RATE = 16000;
const TAP_MS = 350; // a shorter press starts a recording that the next press ends
const TAIL_MS = 200; // the end of the last word comes after the key is released
const MARKS = { proposed: 'needs', done: 'done', failed: 'failed', rejected: 'idle', expired: 'idle' };
const CHECK = 4; // seconds of a sentence that are enough to look for the wake word
const LOOKS = [1.05, 1.8]; // seconds after which a recogniser on the card looks for it, half of the first before the first sound
const NAMED = 16; // loud frames (32 ms) that are the wake word alone
const OPEN_MS = 9000; // time for the sentence after the wake word alone
const WARM_MS = 600000; // how often a listening page keeps the recogniser and the voice loaded
const LISTEN = 'kombinat.voice.listen'; // this browser's choices
const NOTICES = 'kombinat.voice.notices'; // also the lock of the one window that reads them
const DONE = NOTICES + '.done'; // say what is finished
const NEED = NOTICES + '.need'; // say what needs the human
const NIGHT = NOTICES + '.night'; // also in the silent hours
const SPEAKING = 'kombinat.voice.speaking'; // the lock of the one window that speaks
const TURN_WAIT = 20; // seconds the module may wait for an answer
const GATHER = 3; // seconds without another notice end a series
const GATHER_MS = 15000; // and a series that goes on is read after this
const ROOM_MS = 10000; // other sound in the room holds a notice back no longer than this
const STALE_MS = 300000; // a notice this old is not news any more

// What outlives a visit to the page while the panel is open: the talks, the voice, the ear and the watch for notices.
const live = {
  talks: [], cfg: null, ctx: null, page: null, ear: null, sending: false, speech: 0, reading: false, spoken: [],
  aloud: true, watch: null, notice: false, far: 0,
};
const alive = () => Boolean(live.page || live.ear);

const kept = (key) => { try { return localStorage.getItem(key); } catch { return null; } };
const keep = (key, on) => { try { localStorage.setItem(key, on ? '1' : '0'); } catch { /* until the next reload */ } };

const touched = (fn) => { for (const e of ['pointerdown', 'keydown']) document.addEventListener(e, fn, { once: true, capture: true }); };
const sleep = (ms) => new Promise((r) => { setTimeout(r, ms); });
// wait counts with the microphone's ticks while it is open: a hidden window slows its timers down.
const wait = (ms) => (live.ear?.audio?.state === 'running' ? new Promise((r) => { live.ear.waits.push([Date.now() + ms, r]); }) : sleep(ms));

// alone runs fn while no other window of this browser holds the lock; an abort gives the lock back at once.
async function alone(name, signal, fn) {
  const end = new Promise((r) => { signal.addEventListener('abort', r, { once: true }); });
  const run = () => (signal.aborted ? null : Promise.race([fn(), end]));
  try {
    await (globalThis.navigator?.locks ? navigator.locks.request(name, { signal }, run) : run());
  } catch (err) {
    if (!signal.aborted) throw err;
  }
}

function wav(chunks) {
  const n = chunks.reduce((s, c) => s + c.length, 0);
  const v = new DataView(new ArrayBuffer(44 + n * 2));
  const word = (at, s) => [...s].forEach((c, i) => v.setUint8(at + i, c.charCodeAt(0)));
  word(0, 'RIFF'); v.setUint32(4, 36 + n * 2, true); word(8, 'WAVEfmt ');
  v.setUint32(16, 16, true); v.setUint16(20, 1, true); v.setUint16(22, 1, true);
  v.setUint32(24, RATE, true); v.setUint32(28, RATE * 2, true); v.setUint16(32, 2, true); v.setUint16(34, 16, true);
  word(36, 'data'); v.setUint32(40, n * 2, true);
  let at = 44;
  for (const c of chunks) for (const x of c) { v.setInt16(at, Math.max(-1, Math.min(1, x)) * 32767, true); at += 2; }
  return new Uint8Array(v.buffer);
}

function base64(bytes) {
  let s = '';
  for (let i = 0; i < bytes.length; i += 32768) s += String.fromCharCode(...bytes.subarray(i, i + 32768));
  return btoa(s);
}

// --- Reading aloud, with installed voices only: the others send the text to a cloud.

const synth = globalThis.speechSynthesis;

function quiet() {
  live.speech++;
  live.cut?.abort();
  live.cut = null;
  live.spoken = [];
  synth?.cancel();
  live.playing?.stop();
  live.playing = null;
  reads(false);
}

// hush is quiet by the human's hand: what waits to be read goes too.
function hush() {
  if (live.watch) live.watch.queue.length = 0;
  quiet();
}

function reads(on) {
  live.reading = on;
  live.page?.reading(on);
  mark();
}

async function voice(tongue) {
  if (!synth) return null;
  for (let i = 0; i < 10 && synth.getVoices().length === 0; i++) await wait(100);
  const all = synth.getVoices().filter((v) => v.localService && v.lang.toLowerCase().startsWith(tongue));
  const like = live.cfg.talk.voice.toLowerCase();
  return all.find((v) => like && v.name.toLowerCase().includes(like)) ?? all[0] ?? null;
}

// sentences is a text without the marks that are for the eyes, in pieces a voice takes one by one.
export function sentences(text) {
  return text.replace(/```|[*`]|<[^<>]*>/g, '').replace(/\[([^\]]*)\]\([^)]*\)/g, '$1').split('\n')
    .map((x) => x.replace(/^\s*(#+|[-•>]+)\s*/, '').trim()).filter((x) => /[\p{L}\p{N}]/u.test(x))
    .flatMap((x) => x.split(/(?<=[.!?…])\s+/));
}

// pieces are what the module's own voice makes in one go: the first is short, so that it starts soon.
export function pieces(parts) {
  const out = [];
  for (const long of parts) {
    for (const x of long.match(/.{1,200}(?=\s|$)|.{200}/gu) ?? []) {
      const part = x.trim();
      if (out.length > 1 && out.at(-1).length + part.length < 160) out[out.length - 1] += ' ' + part;
      else if (part) out.push(part);
    }
  }
  return out;
}

// Script is what is read aloud. An answer that is still being written grows piece by piece.
export class Script {
  constructor(text) {
    this.said = '';
    this.parts = [];
    this.pieces = [];
    this.over = false;
    this.waits = [];
    if (text !== undefined) { this.grow(text); this.end(); }
  }

  // grow takes the whole text so far. One that no longer begins with what was said is read anew.
  grow(text) {
    const more = sentences(text.startsWith(this.said) ? text.slice(this.said.length) : text);
    this.said = text;
    this.parts.push(...more);
    this.pieces.push(...pieces(more));
    this.news();
  }

  end() { this.over = true; this.news(); }

  news() { const all = this.waits; this.waits = []; for (const go of all) go(); }

  // piece waits for the piece number i; null means that there is none any more.
  async piece(i) {
    while (i >= this.pieces.length && !this.over) await new Promise((go) => { this.waits.push(go); });
    return this.pieces[i] ?? null;
  }

  async whole() {
    while (!this.over) await new Promise((go) => { this.waits.push(go); });
    return this.parts;
  }
}

// play reads with the module's own voice and fetches the next piece while one is heard. When that voice fails, the
// page says so and stays silent: no other voice takes over.
async function play(script, mine) {
  live.sound ??= new AudioContext();
  if (live.sound.state === 'suspended') await Promise.race([live.sound.resume(), wait(1000)]);
  const fetchOne = (i) => {
    const got = script.piece(i).then((text) => (text === null || mine !== live.speech ? null : live.ctx.api({ op: 'speak', text })));
    got.catch(() => {}); // whoever awaits it sees the error
    return got;
  };
  let next = fetchOne(0);
  for (let i = 0; ; i++) {
    let got;
    try {
      got = await next;
    } catch (err) {
      if (mine === live.speech) live.ctx.toast(live.ctx.t('ui.speaker.failed', { why: err.message }), true);
      return;
    }
    if (mine !== live.speech || !got) return;
    next = fetchOne(i + 1);
    const raw = Uint8Array.from(atob(got.pcm), (c) => c.charCodeAt(0));
    const pcm = new Int16Array(raw.buffer);
    const buffer = live.sound.createBuffer(1, pcm.length, got.rate);
    buffer.getChannelData(0).set(Float32Array.from(pcm, (x) => x / 32768));
    const source = live.sound.createBufferSource();
    source.buffer = buffer;
    source.connect(live.sound.destination);
    live.playing = source;
    await Promise.race([new Promise((done) => { source.onended = done; source.start(); }), wait(buffer.duration * 1000 + 3000)]);
    if (mine !== live.speech) return;
  }
}

// read resolves when the last word is out, or when something else stopped the reading; false means that it never
// began. Other windows of this browser are silent and deaf meanwhile.
async function read(text, notice = false) {
  quiet();
  const script = text instanceof Script ? text : new Script(text ?? '');
  if ((!live.aloud && !notice) || (script.over && script.parts.length === 0)) return false;
  const mine = live.speech;
  live.cut = new AbortController();
  let began = false;
  await alone(SPEAKING, live.cut.signal, async () => {
    const { cfg, ctx } = live;
    const v = cfg.speaker === 'browser' ? await voice(cfg.language === 'auto' ? ctx.lang : cfg.language) : null;
    if (mine !== live.speech || (notice ? engaged() : !alive() || live.page?.busy())) return;
    began = true;
    if (cfg.speaker === 'browser' && !v) { ctx.toast(ctx.t('ui.novoice'), true); return; }
    others?.postMessage('');
    reads(true);
    if (!v) { await play(script, mine); return; }
    const parts = await script.whole();
    if (mine === live.speech && parts.length > 0) await utter(parts, mine, v);
  });
  if (mine === live.speech) quiet();
  return began;
}

async function utter(parts, mine, v) {
  // The list keeps them: a browser may drop an utterance nobody holds, and with it the end event.
  live.spoken = parts.map((x) => Object.assign(new SpeechSynthesisUtterance(x), { voice: v, lang: v.lang, rate: live.cfg.talk.rate }));
  await new Promise((done) => {
    const last = live.spoken.at(-1);
    last.onend = done;
    for (const u of live.spoken) u.onerror = done;
    live.spoken.forEach((u) => synth.speak(u));
    (async () => { // an end that never comes must not leave the ear deaf
      do await wait(700); while (mine === live.speech && (synth.speaking || synth.pending));
      done();
    })();
  });
}

// --- A sentence goes to the assistant; the answer comes back, is shown and read.

async function converse(text) {
  const { ctx } = live;
  if (live.sending) throw new Error(ctx.t('ui.busy'));
  live.sending = true;
  const script = new Script();
  let reading = null;
  let talked;
  try {
    const turn = await ctx.api({ op: 'say', text, locale: ctx.lang });
    talked = { said: text, turn };
    live.talks.unshift(talked);
    await follow(talked, (part) => { // the first sentences are read while the rest is still being written
      script.grow(part);
      reading ??= read(script);
    });
    if (live.cfg.talk.do_at_once) await carryOut(talked.turn);
    if (talked.turn.state !== 'pending') script.grow(aloudText(talked.turn));
  } finally {
    live.sending = false;
    script.end();
    show();
  }
  if (reading) await reading;
  else if (alive() && talked.turn.state !== 'pending') await read(script);
}

// spokenPart is what of an answer is for the ear.
const spokenPart = (turn) => (live.cfg.talk.read === 'short' ? turn.speech || (turn.state === 'done' ? turn.answer : '') : turn.answer || (turn.state === 'done' ? turn.speech : ''));

// The module waits for the answer, so that it is here as soon as it is written, and part by part where the assistant
// shows them.
async function follow(talked, part) {
  show();
  for (let bad = 0; alive() && talked.turn.state === 'pending';) {
    try {
      talked.turn = await live.ctx.api({ op: 'turn', turn: talked.turn.turn, wait: TURN_WAIT, known: talked.turn.size ?? 0 });
      bad = 0;
      if (talked.turn.state === 'pending' && talked.turn.size > 0) {
        show();
        if (spokenPart(talked.turn)) part?.(spokenPart(talked.turn));
      }
    } catch (err) {
      if (++bad === 5) talked.turn = { ...talked.turn, state: 'failed', problem: err.message };
      else await wait(1500);
    }
  }
  show();
}

// Low risk only, and the module checks that again; the rest waits for the human's hand.
async function carryOut(turn) {
  for (const a of turn.actions ?? []) {
    if (a.state !== 'proposed' || a.risk !== 'low') continue;
    try {
      Object.assign(a, await live.ctx.api({ op: 'do', turn: turn.turn, action: a.id }));
    } catch (err) {
      a.result = err.message;
    }
    show();
  }
}

function aloudText(turn) {
  const { t } = live.ctx;
  if (turn.state !== 'done') return t('ui.failed');
  return [spokenPart(turn), ...(turn.actions ?? []).map((a) => (a.state === 'proposed'
    ? t('ui.say.waits', { title: a.title }) : t('ui.say.' + (a.state === 'done' ? 'done' : 'failed'), { title: a.title, result: a.result })))].join('\n');
}

// --- Notices: what the notifications module told the human, read aloud. A title is data: it goes to the voice and
// nowhere else, neither to the assistant nor into the talks.

const LEVELS = ['attention', 'elevated', 'error', 'done', 'info']; // the order in which a series names them
const WHOLE = ['module:sessions', 'module:notifications', 'module:voice']; // their titles say what happened by themselves

// quietAt says whether the silent hours FROM to TO hold at a time of this computer; equal ends mean none.
export function quietAt(from, to, at = new Date()) {
  const min = (s) => Number(s.slice(0, 2)) * 60 + Number(s.slice(3));
  const [a, b, now] = [min(from), min(to), at.getHours() * 60 + at.getMinutes()];
  return a < b ? now >= a && now < b : a > b && (now >= a || now < b);
}

// noticeText is one sentence for one notice, and one for a whole series.
export function noticeText(list, t) {
  const last = list.at(-1);
  const flat = String(last.summary ?? '').replace(/[\s\p{C}]+/gu, ' ').trim();
  const title = [...flat].length > 120 ? [...flat].slice(0, 119).join('') + '…' : flat;
  if (list.length === 1) return WHOLE.includes(last.actor) ? title : t('ui.notice.' + last.payload.level, { title });
  const counts = LEVELS.map((level) => [level, list.filter((e) => e.payload.level === level).length]).filter(([, count]) => count > 0);
  return t('ui.notice.many', { list: counts.map(([level, count]) => t('ui.notice.count.' + level, { count })).join(', '), title });
}

// says is what this browser was told to say; the one switch of older versions counts until these are touched.
export function says(cfg) {
  const on = (key) => (kept(key) ?? kept(NOTICES) ?? (cfg.notices.enabled ? '1' : '0')) === '1';
  return { done: on(DONE), need: on(NEED), night: kept(NIGHT) === '1' };
}

function wanted(e) {
  const { levels, quiet_from: from, quiet_to: to } = live.cfg.notices;
  const { done, need, night } = says(live.cfg);
  const level = e.payload?.level;
  return levels.includes(level) && (level === 'done' || level === 'info' ? done : need)
    && Date.now() - Date.parse(e.ts) < STALE_MS && (night || !quietAt(from, to));
}

// What waits for the human without a notification: the event and the text for it. These events hold no title.
const MORE = {
  'review.submitted': (e) => (e.payload?.kind === 'question' ? 'ask' : e.payload?.round > 1 ? 'again' : 'look'),
  'projects.proposed': (e) => (e.actor === 'web' ? '' : 'card'),
};

// more reads those events after its marks, and moves the marks. A module that is not there has none.
async function more(marks) {
  const out = [];
  for (const [action, kind] of Object.entries(MORE)) {
    const got = (await live.ctx.events({ action, after: marks[action], limit: 100 }).catch(() => [])).filter((e) => e.id > marks[action]);
    marks[action] = got.at(-1)?.id ?? marks[action];
    for (const e of got) {
      if (kind(e)) out.push({ ...e, actor: 'module:voice', summary: live.ctx.t('ui.notice.' + kind(e)), payload: { level: 'attention' } });
    }
  }
  return out;
}

// engaged: the human speaks to Kombinat, may go on speaking, waits for an answer or hears one.
const engaged = () => deaf() || Boolean(live.ear && (live.ear.own || live.ear.now?.free || live.ear.now?.woken || Date.now() < live.ear.openUntil));
// noisy: something else is heard in the room. Music or a game never ends, so this only delays a notice.
const noisy = () => Boolean(live.ear && (live.ear.now || live.ear.queue > 0));

// A browser lets a page make sound only after the first click or key in it, unless its owner allowed it before.
async function audible(signal) {
  if (navigator.userActivation?.hasBeenActive ?? true) return;
  await new Promise((go) => {
    touched(go);
    signal.addEventListener('abort', go, { once: true });
    live.sound ??= new AudioContext();
    live.sound.resume().then(go, () => {});
  });
}

// The lock is held as long as the window watches: of several windows one reads, and when it closes the next takes over.
async function startWatch() {
  if (live.watch) return;
  const stop = new AbortController();
  const mine = { stop, queue: [] };
  live.watch = mine;
  try {
    await audible(stop.signal);
    if (!stop.signal.aborted) await alone(NOTICES, stop.signal, () => tell(mine));
  } finally {
    if (live.watch === mine) live.watch = null;
  }
}

function stopWatch() {
  live.watch?.stop.abort();
  live.watch = null;
  if (live.notice) quiet();
}

// tell keeps one waiting request open, also in a hidden window. It begins at the newest event, so nothing old is read.
async function tell(mine) {
  const over = mine.stop.signal;
  let last = null;
  let marks = null;
  let since = 0;
  let pause = 2000;
  while (!over.aborted) {
    let got;
    let extra;
    try {
      last ??= (await live.ctx.events({ limit: 1 })).at(-1)?.id ?? 0;
      got = await live.ctx.events({ action: 'notifications.sent', after: last, limit: 1000, wait: mine.queue.length ? GATHER : 25 });
      marks ??= Object.fromEntries(Object.keys(MORE).map((action) => [action, last]));
      extra = await more(marks);
      pause = 2000;
    } catch (err) {
      if (!Number.isInteger(err.status) || err.status === 401 || err.status === 403) return; // no grant, no session
      await sleep(pause);
      pause = Math.min(pause * 2, 60000);
      continue;
    }
    if (over.aborted) return;
    const told = got.filter((e) => e.id > last);
    last = told.at(-1)?.id ?? last;
    const fresh = [...told, ...extra].sort((a, b) => a.id - b.id);
    if (mine.queue.length === 0) since = Date.now();
    mine.queue.push(...fresh);
    mine.queue = mine.queue.filter(wanted);
    if (mine.queue.length === 0 || (fresh.length > 0 && Date.now() - since < GATHER_MS) || engaged()
      || (noisy() && Date.now() - since < ROOM_MS)) continue;
    const count = mine.queue.length;
    live.notice = true;
    try {
      if (await read(noticeText(mine.queue, live.ctx.t), true)) mine.queue.splice(0, count);
    } finally {
      live.notice = false;
    }
  }
}

// --- The ear: the microphone stays open and sound is cut into sentences here. Only a sentence
// goes to this computer's recogniser, and only one that begins with the wake word goes further.

// Cutter finds sentences by loudness against the room's own noise.
export class Cutter {
  constructor(pauseMs, maxSeconds) {
    this.pause = pauseMs / 32;
    this.max = maxSeconds * RATE;
    this.floor = 0.003;
    this.reset();
  }

  reset() {
    this.part = [];
    this.chunks = [];
    this.count = 0;
    this.loud = 0;
    this.still = 0;
    this.speaking = false;
    this.from = 0; // the chunk where the last run of words begins: after a short pause somebody may say the wake word
    this.runs = 0;
  }

  // drop forgets what came before a chunk, so that the sentence has its whole length from there.
  drop(chunk) {
    const at = this.chunks.indexOf(chunk);
    if (at < 1) return;
    this.chunks.splice(0, at);
    this.count -= at * 512;
    this.from = 0;
  }

  // feed takes 128 samples and answers 'start', 'end' (chunks hold the sentence) or ''.
  feed(samples) {
    this.part.push(samples);
    if (this.part.length < 4) return '';
    const frame = new Float32Array(512);
    this.part.forEach((x, i) => frame.set(x, i * 128));
    this.part = [];
    const level = Math.sqrt(frame.reduce((s, x) => s + x * x, 0) / 512);
    const loud = level > Math.max(0.008, this.floor * 3);
    this.floor += (level - this.floor) * (level < this.floor ? 0.2 : this.speaking || loud ? 0.001 : 0.03);
    this.chunks.push(frame);
    this.count += 512;
    if (!this.speaking) {
      this.loud = loud ? this.loud + 1 : Math.max(0, this.loud - 1);
      if (this.chunks.length > 16) { this.chunks.shift(); this.count -= 512; } // half a second before the first sound
      if (this.loud < 4) return '';
      this.speaking = true;
      this.still = 0;
      return 'start';
    }
    if (loud) {
      if (this.still >= 8) { this.from = Math.max(0, this.chunks.length - 11); this.runs++; }
      this.loud++;
      this.still = 0;
    } else this.still++;
    return this.still >= this.pause || this.count + 512 > this.max ? 'end' : '';
  }
}

function first(chunks, seconds) {
  const out = [];
  let left = seconds * RATE;
  for (const c of chunks) { if (left <= 0) break; out.push(c.slice(0, left)); left -= c.length; }
  return out;
}

const deaf = () => live.reading || live.sending || live.far > 0 || Boolean(live.page?.busy());

class Ear {
  constructor() {
    this.waits = [];
    this.cut = new Cutter(live.cfg.listen.pause_ms, live.cfg.record.max_seconds);
    this.now = null; // the sentence that is being said
    this.quick = live.cfg.engine === 'card';
    this.warmed = 0;
    this.queue = 0;
    this.own = false; // a sentence for Kombinat is being recognised
    this.last = Promise.resolve();
    this.openUntil = 0; // until then a sentence needs no wake word
    this.state = 'waiting';
    this.over = false;
  }

  async open() {
    this.stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
    this.warm();
    this.audio = new AudioContext({ sampleRate: RATE });
    await this.audio.audioWorklet.addModule(import.meta.url);
    if (this.over) { this.close(); return; }
    const tap = new AudioWorkletNode(this.audio, 'voice-tap', { numberOfOutputs: 0, channelCount: 1, channelCountMode: 'explicit' });
    tap.port.onmessage = (e) => this.take(e.data);
    this.audio.createMediaStreamSource(this.stream).connect(tap);
    this.stream.getTracks().forEach((x) => { x.onended = () => { if (!this.over) { stopEar(); live.ctx.toast(live.ctx.t('ui.ear.lost'), true); } }; });
    touched(() => { if (!this.over) this.audio.resume(); });
    if (this.audio.state !== 'running') await Promise.race([this.audio.resume(), sleep(500)]);
    if (!this.over && this.audio.state !== 'running') this.is('asleep'); // opened without a click: no sound before the first one
  }

  close() {
    this.over = true;
    this.stream?.getTracks().forEach((x) => x.stop());
    if (this.audio && this.audio.state !== 'closed') this.audio.close();
    for (const [, go] of this.waits) go();
    this.waits = [];
  }

  is(state) {
    if (this.state === state) return;
    this.state = state;
    show();
  }

  take(samples) {
    const now = Date.now();
    if (this.waits.some((x) => x[0] <= now)) {
      const due = this.waits.filter((x) => x[0] <= now);
      this.waits = this.waits.filter((x) => x[0] > now);
      for (const [, go] of due) go();
    }
    if (this.over) return;
    if (now - this.warmed > WARM_MS) this.warm();
    if (deaf() || now < this.deafUntil) { this.cut.reset(); this.now = null; return; }
    const what = this.cut.feed(samples);
    if (what === 'start') this.now = { free: now < this.openUntil, woken: false, check: null, looked: 0, run: 0 };
    if (this.now && !this.now.free && !this.now.woken) this.search(this.now);
    if (what === 'end') {
      const said = { ...this.now, chunks: this.cut.chunks, count: this.cut.count, loud: this.cut.loud, from: this.cut.from };
      const one = this.now;
      this.now = null;
      this.cut.reset();
      if (said.loud >= 5 && this.queue < 2) this.next(said, one);
    } else if (this.queue === 0 && !this.now) this.is(now < this.openUntil ? 'open' : 'waiting');
  }

  // search looks for the wake word while the sentence is still being said. The recogniser on the processor needs
  // seconds for a look, so it gets one; the one on the card looks early, and again where a new run of words begins.
  search(now) {
    if (!this.quick) {
      if (!now.check && this.queue === 0 && this.cut.count >= CHECK * RATE) now.check = this.look(this.cut.chunks);
      return;
    }
    if (now.run !== this.cut.runs) { now.run = this.cut.runs; now.looked = 0; }
    const chunks = this.cut.chunks.slice(this.cut.from);
    if (now.check || now.looked >= LOOKS.length || chunks.length * 512 < LOOKS[now.looked] * RATE) return;
    now.looked++;
    const from = this.cut.chunks[this.cut.from];
    now.check = this.look(chunks).then((got) => {
      if (!got.woken || this.over || deaf()) return;
      now.woken = true;
      now.from = from;
      if (this.now === now) this.cut.drop(from); // what was said before is not for the assistant
      this.beep(880, 1320); // at once: the human goes on speaking meanwhile
      this.is('open');
    }, () => {}).finally(() => { now.check = null; });
  }

  warm() {
    this.warmed = Date.now();
    if (this.quick || live.cfg.speaker !== 'browser') live.ctx.api({ op: 'wake' }).catch(() => {}); // a sentence says what is wrong
  }

  look(chunks) {
    const asked = live.ctx.api({ op: 'hear', wake: 'check', audio: base64(wav(first(chunks, CHECK))) });
    asked.catch(() => {}); // whoever awaits it sees the error
    return asked;
  }

  next(said, now) {
    this.queue++;
    if (said.free || now?.woken) this.own = true;
    this.last = this.last.then(() => (this.quick ? this.hearQuick(said, now) : this.hear(said))).catch((err) => { if (!this.over) live.ctx.toast(err.message, true); }).finally(() => { this.queue--; if (this.queue === 0) this.own = false; });
  }

  // hearQuick is hear for the recogniser on the card: the wake word was found meanwhile, or is looked for once more
  // in a sentence that was too short for all looks.
  async hearQuick(said, now) {
    if (this.over || deaf()) return;
    if (now.check) await now.check;
    const start = now.woken ? said.chunks.indexOf(now.from) : said.free ? 0 : said.from;
    const chunks = said.chunks.slice(Math.max(0, start));
    if (!said.free && !now.woken) {
      if (now.looked >= LOOKS.length || !(await this.look(chunks)).woken || this.over) return;
      this.own = true;
      this.beep(880, 1320);
    }
    if (!said.free && said.loud < NAMED) { this.openUntil = Date.now() + OPEN_MS; return; }
    this.is('hearing');
    const got = await live.ctx.api({ op: 'hear', wake: 'strip', audio: base64(wav(chunks)) });
    if (this.over || deaf()) return;
    if (!got.text) {
      if (!said.free) this.openUntil = Date.now() + OPEN_MS;
      return;
    }
    await this.pass(got.text);
  }

  async hear(said) {
    if (this.over || deaf()) return;
    let text = '';
    if (!said.free) {
      this.is('checking');
      const got = await (said.check ?? this.look(said.chunks));
      if (this.over || !got.woken) return;
      this.own = true;
      text = got.text;
      this.beep(880, 1320);
    }
    if (said.free || said.count > CHECK * RATE) {
      this.is('hearing');
      text = (await live.ctx.api({ op: 'hear', wake: 'strip', audio: base64(wav(said.chunks)) })).text;
    }
    if (this.over || deaf()) return;
    if (!text) {
      if (!said.free) this.openUntil = Date.now() + OPEN_MS;
      return;
    }
    await this.pass(text);
  }

  async pass(text) {
    this.openUntil = 0;
    this.is('thinking');
    await converse(text);
    this.deafUntil = Date.now() + 300; // the room's echo of the last word
    this.openUntil = Date.now() + live.cfg.listen.follow_seconds * 1000;
  }

  // beep makes the sound of the wake word: two short tones, the second one higher. It is short and quiet enough to be
  // talked over, so the ear stays open.
  beep(low, high) {
    const at = this.audio.currentTime;
    for (const [i, pitch] of [low, high].entries()) {
      const from = at + i * 0.07;
      const tone = this.audio.createOscillator();
      const gain = this.audio.createGain();
      tone.frequency.value = pitch;
      gain.gain.setValueAtTime(0.0001, from);
      gain.gain.exponentialRampToValueAtTime(0.12, from + 0.01);
      gain.gain.exponentialRampToValueAtTime(0.001, from + 0.11);
      tone.connect(gain).connect(this.audio.destination);
      tone.start(from);
      tone.stop(from + 0.12);
    }
  }
}

async function startEar() {
  if (live.ear) return;
  const ear = new Ear();
  live.ear = ear;
  try {
    await ear.open();
  } catch (err) {
    if (live.ear === ear) stopEar();
    throw new Error(noMic(err));
  }
  show();
}

function stopEar() {
  const ear = live.ear;
  live.ear = null;
  ear?.close();
  if (!live.page && !live.notice) quiet();
  show();
}

const noMic = (err) => (err.name === 'NotAllowedError' ? live.ctx.t('ui.nomic.denied') : err.name === 'NotFoundError' ? live.ctx.t('ui.nomic.none') : err.message);

// Away from the page a sign says that the microphone is open or something is read. A click stops the reading, else it
// leads back to the switch.
let badge = null;
function show() {
  live.page?.draw();
  mark();
}

function mark() {
  badge?.remove();
  badge = null;
  if ((!live.ear && !live.reading) || live.page) return;
  const { h, t } = live.ctx;
  badge = h('a.btn', { href: '#/m/voice', role: 'status', onclick: (e) => { if (live.reading) { e.preventDefault(); hush(); } } },
    '● ' + (live.reading ? t('ui.reading') : t('ui.ear.' + live.ear.state, { word: live.cfg.listen.name })));
  place();
}

// The sign stands in the panel's bottom bar, where it covers nothing. The panel draws the bar anew now and then, and
// the sign goes back into it. A panel without that bar gets it in the bottom corner on the left.
let bar = null;
function place() {
  const now = document.getElementById?.('statusbar');
  if (!now || now.hidden) {
    Object.assign(badge.style, { position: 'fixed', left: '1rem', bottom: '.5rem', zIndex: 50 });
    document.body.append(badge);
    return;
  }
  Object.assign(badge.style, { minHeight: '0', padding: '0 .6rem', fontSize: 'inherit', lineHeight: '1.5' });
  now.insertBefore(badge, now.querySelector('.push'));
  if (bar === now) return;
  bar = now;
  new MutationObserver(() => { if (badge && bar.isConnected && !badge.isConnected) bar.insertBefore(badge, bar.querySelector('.push')); }).observe(bar, { childList: true });
}

// Esc stops the reading on every page of the panel, and does nothing else then.
function escape(e) {
  if (e.key !== 'Escape' || e.isComposing || !live.reading) return;
  e.preventDefault();
  e.stopImmediatePropagation();
  hush();
}

function stopAll() {
  stopWatch();
  stopEar();
  quiet();
}

// While another window of this browser speaks, this one is deaf: a title read there is no order here.
let others = null;
if (globalThis.document) {
  // A newer copy of this file takes over from the one before it.
  document.dispatchEvent(new Event('kombinat:voice-stop'));
  document.addEventListener('kombinat:logout', stopAll);
  document.addEventListener('kombinat:events', (e) => {
    if (e.detail?.some((x) => x.action === 'core.module.disable' && x.subject === 'voice')) stopAll();
  });
  document.addEventListener('keydown', escape, true);
  if (globalThis.BroadcastChannel && globalThis.navigator?.locks) {
    others = new BroadcastChannel(SPEAKING);
    others.onmessage = () => {
      live.far++;
      navigator.locks.request(SPEAKING, { mode: 'shared' }, () => {}).finally(() => {
        live.far--;
        if (live.ear) live.ear.deafUntil = Date.now() + 300;
      });
    };
  }
  document.addEventListener('kombinat:voice-stop', stopAll);
}

function know(cfg, ctx) {
  Object.assign(live, { cfg, ctx });
  if (!live.met) { live.met = true; live.aloud = cfg.talk.speak; }
}

const listens = (cfg) => kept(LISTEN) === '1' && cfg.ready && cfg.assistant.state === 'ok';
const tells = (cfg) => says(cfg).done || says(cfg).need;

// resume is for the panel, at its start: what this browser was told to do goes on without a visit to the page. ctx is
// a page's context. The microphone opens only where the browser allows it already, so nothing asks.
export async function resume(ctx) {
  const cfg = await ctx.api({ op: 'status' });
  if (live.page) return; // the page came first and did it
  know(cfg, ctx);
  mark();
  if (tells(cfg)) startWatch().catch(() => {});
  if (!listens(cfg) || live.ear) return;
  const mic = await navigator.permissions?.query({ name: 'microphone' }).catch(() => null);
  if (mic?.state === 'granted') await startEar();
}

export default async function mount(root, ctx) {
  const { h, t, api, status, toast, guarded, lang } = ctx;
  root.replaceChildren(h('p.empty', {}, t('ui.loading')));
  const cfg = await api({ op: 'status' });
  know(cfg, ctx);
  const max = cfg.record.max_seconds;
  const canAsk = cfg.assistant.state === 'ok';
  const canSave = cfg.tasks.state === 'ok';
  let state = 'idle'; // idle, opening, recording, hearing
  let rec = null; // { stream, audio, chunks, count }
  let pressed = 0;
  let latched = false;
  let gone = false;

  const stop = h('button.btn', { type: 'button', hidden: true, onclick: hush }, t('ui.hush'));

  // --- The controls.

  const talk = h('button.btn.primary.vo-talk', { type: 'button', 'aria-pressed': 'false' });
  const level = h('meter', { min: 0, max: 1, value: 0, 'aria-label': t('ui.level') });
  const said = h('span.mute', { role: 'status' });
  const text = h('textarea', { rows: 3, maxLength: 4000, placeholder: t('ui.placeholder'), 'aria-label': t('ui.text'), onkeydown: (e) => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && canAsk) { e.preventDefault(); send.click(); }
  } });
  const send = h('button.btn.primary', { type: 'button', hidden: !canAsk, onclick: guarded(ask) }, t('ui.send'));
  const save = h('button.btn' + (canAsk ? '' : '.primary'), { type: 'button', hidden: !canSave, onclick: guarded(saveTask) }, t('ui.save'));
  const fresh = h('button.btn', { type: 'button', hidden: !canAsk, onclick: guarded(forget) }, t('ui.forget'));
  const once = h('input', { type: 'checkbox', checked: cfg.talk.send_at_once });
  const aloud = h('input', { type: 'checkbox', checked: live.aloud, onchange: () => { live.aloud = aloud.checked; if (!live.aloud) quiet(); } });
  const listen = h('input', { type: 'checkbox', onchange: () => { choose(listen.checked); } });
  const heard = h('span.mute', { role: 'status' });
  const say = (key, checked) => {
    const box = h('input', { type: 'checkbox', checked, onchange: guarded(async () => {
      keep(key, box.checked);
      if (!tells(cfg)) { stopWatch(); return; }
      if (!box.checked) return;
      try {
        await ctx.events({ limit: 1 }); // says what is missing when the module may not read the log
      } catch (err) {
        box.checked = false;
        keep(key, false);
        throw err;
      }
      if (tells(cfg)) startWatch().catch(() => {});
    }) });
    return box;
  };
  const { quiet_from: from, quiet_to: to } = cfg.notices;
  const told = says(cfg);
  const night = h('input', { type: 'checkbox', checked: told.night, onchange: () => keep(NIGHT, night.checked) });
  const sample = h('button.btn', { type: 'button', onclick: guarded(async () => {
    live.notice = true;
    try {
      if (!(await read(t('ui.notices.sample'), true))) toast(t('ui.notices.busy'), true);
    } finally {
      live.notice = false;
    }
  }) }, t('ui.notices.try'));
  const list = h('ul.vo-list');
  const notes = [];
  if (!cfg.ready) notes.push(t('ui.missing.' + cfg.missing, { path: cfg[cfg.missing] }));
  if (cfg.assistant.state === 'grant') notes.push(t('ui.grant'));
  else if (!canAsk) notes.push(t(canSave ? 'ui.noassistant' : 'ui.nothing', { assistant: cfg.assistant.name, tasks: cfg.tasks.name }));

  root.replaceChildren(h('div.vo', {}, notes.map((n) => h('p.vo-note', {}, n)),
    cfg.ready && canAsk && h('div.vo-row.vo-ear', {}, h('label', {}, listen, h('b', {}, t('ui.listen', { word: cfg.listen.name }))), heard),
    cfg.ready && talk, cfg.ready && h('div.vo-row', {}, level, said),
    text,
    h('div.vo-row', {}, send, save, stop, fresh),
    (canAsk || canSave) && h('div.vo-row', {}, canAsk && h('label', {}, once, t('ui.once')), h('label', {}, aloud, t('ui.aloud'))),
    h('fieldset.vo-tell', {}, h('legend', {}, t('ui.notices')),
      h('label', {}, say(DONE, told.done), t('ui.notices.done')),
      h('label', {}, say(NEED, told.need), t('ui.notices.need')),
      from !== to && h('label', {}, night, t('ui.notices.night', { from, to })),
      h('div.vo-row', {}, sample)),
    list));

  async function choose(on) {
    keep(LISTEN, on);
    try {
      if (on) await startEar(); else stopEar();
    } catch (err) {
      toast(err.message, true);
    }
  }

  function turn(next) {
    state = next;
    talk.textContent = t('ui.talk.' + next);
    talk.setAttribute('aria-pressed', String(next === 'recording'));
    talk.disabled = next === 'hearing';
    level.hidden = next !== 'recording';
    level.value = 0;
    said.textContent = next === 'idle' ? t('ui.hint', { count: max }) : '';
  }

  // --- Recording: the microphone is open only from the press to the release.

  async function start() {
    quiet();
    turn('opening');
    pressed = Date.now();
    latched = false;
    const mine = { stream: null, audio: null, chunks: [], count: 0, over: false };
    rec = mine;
    try {
      mine.stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
      if (mine.over) { close(mine); return; }
      mine.audio = new AudioContext({ sampleRate: RATE });
      await mine.audio.audioWorklet.addModule(import.meta.url);
      if (mine.over) { close(mine); return; }
      const tap = new AudioWorkletNode(mine.audio, 'voice-tap', { numberOfOutputs: 0, channelCount: 1, channelCountMode: 'explicit' });
      tap.port.onmessage = (e) => take(mine, e.data);
      mine.audio.createMediaStreamSource(mine.stream).connect(tap);
      turn('recording');
    } catch (err) {
      close(mine);
      if (mine.over) return;
      rec = null;
      turn('idle');
      toast(noMic(err), true);
    }
  }

  function take(mine, part) {
    const room = max * RATE - mine.count;
    if (mine.over || room <= 0) return;
    const got = part.length > room ? part.slice(0, room) : part;
    mine.chunks.push(got);
    mine.count += got.length;
    if (mine.chunks.length % 12 === 0) {
      level.value = Math.min(1, 4 * Math.sqrt(got.reduce((s, x) => s + x * x, 0) / got.length));
      said.textContent = t('ui.left', { count: Math.ceil(max - mine.count / RATE) });
    }
    if (mine.count >= max * RATE) { toast(t('ui.full', { count: max })); finish(); }
  }

  function close(mine) {
    mine.stream?.getTracks().forEach((x) => x.stop());
    if (mine.audio && mine.audio.state !== 'closed') mine.audio.close();
  }

  async function finish() {
    const mine = rec;
    rec = null;
    if (!mine) return;
    if (state === 'opening') { mine.over = true; turn('idle'); toast(t('ui.early')); return; }
    turn('hearing');
    if (mine.count < max * RATE) await wait(TAIL_MS);
    mine.over = true;
    close(mine);
    if (gone) return;
    try {
      const got = await api({ op: 'hear', audio: base64(wav(mine.chunks)) });
      if (gone) return;
      if (got.silent) toast(t('ui.silent'));
      else text.value = (text.value.trim() + ' ' + got.text).trim();
      turn('idle');
      if (!got.silent && once.checked && canAsk && !live.sending) await ask();
    } catch (err) {
      if (!gone) { turn('idle'); toast(err.message, true); }
    }
  }

  function press() {
    if (state === 'idle') start();
    else if (state === 'recording' && latched) { pressed = 0; finish(); }
  }

  function release() {
    if (!pressed || (state !== 'recording' && state !== 'opening')) return;
    if (Date.now() - pressed < TAP_MS) latched = true;
    else if (!latched) finish();
    pressed = 0;
  }

  const typing = (e) => e.target.closest?.('input, textarea, select, a, dialog, [contenteditable]') || (e.target.closest?.('button') && e.target !== talk);
  let key = false;
  const down = (e) => {
    if (e.code !== 'Space' || e.ctrlKey || e.altKey || e.metaKey || !cfg.ready || typing(e)) return;
    e.preventDefault();
    if (!e.repeat) { key = true; press(); }
  };
  const up = (e) => { if (e.code === 'Space' && key) { e.preventDefault(); key = false; release(); } };
  const away = () => { key = false; if (state === 'recording' || state === 'opening') finish(); };
  talk.addEventListener('pointerdown', (e) => { if (e.button === 0) { talk.setPointerCapture(e.pointerId); press(); } });
  talk.addEventListener('pointerup', release);
  talk.addEventListener('pointercancel', release);
  talk.addEventListener('contextmenu', (e) => e.preventDefault());
  document.addEventListener('keydown', down);
  document.addEventListener('keyup', up);
  window.addEventListener('blur', away);

  // --- The text goes on. The space bar talks again at once, wherever the focus was.

  const ready = () => { if (cfg.ready) talk.focus({ preventScroll: true }); };

  async function saveTask() {
    const mine = text.value.trim();
    if (!mine) throw new Error(t('ui.empty'));
    ready();
    const { task } = await api({ op: 'task', text: mine });
    if (text.value.trim() === mine) text.value = '';
    const note = t('ui.saved', { id: task.id, title: task.title });
    live.talks.unshift({ said: mine, note });
    if (!gone) { draw(); read(t('ui.saved.speech', { id: task.id })); }
  }

  async function ask() {
    const mine = text.value.trim();
    if (!mine) throw new Error(t('ui.empty'));
    if (live.sending) throw new Error(t('ui.busy'));
    ready();
    text.value = '';
    try {
      await converse(mine);
    } catch (err) {
      if (!gone && !text.value && live.talks[0]?.said !== mine) text.value = mine; // it was not sent
      throw err;
    }
  }

  async function forget() {
    if (live.sending) throw new Error(t('ui.busy'));
    await api({ op: 'forget' });
    quiet();
    live.talks.length = 0;
    draw();
  }

  function draw() {
    listen.checked = Boolean(live.ear);
    heard.textContent = live.ear ? t('ui.ear.' + live.ear.state, { word: cfg.listen.name }) : '';
    list.replaceChildren(...live.talks.map((x) => h('li', {}, h('p.vo-said', {}, x.said), x.note && h('p.vo-answer', {}, x.note), x.turn && answer(x.turn))));
  }

  const answer = (x) => [
    x.state === 'pending' && status('working', t('ui.pending')),
    x.answer && h('p.vo-answer', {}, x.answer),
    x.state === 'failed' && h('p.vo-answer.vo-bad', {}, x.problem || t('ui.failed')),
    (x.actions ?? []).map((a) => h('div.vo-action', {},
      h('div.vo-row', {}, h('b', {}, a.title), status(MARKS[a.state] ?? 'idle', t(MARKS[a.state] ? 'ui.action.' + a.state : 'ui.action.other')),
        a.risk === 'high' && h('span.st.risk.vo-bad', {}, t('ui.risk'))),
      a.details && h('pre.out', {}, a.details),
      a.result && h('p.vo-answer', {}, a.result),
      a.state === 'proposed' && h('div', {}, h('a.btn', { href: '#/m/' + cfg.assistant.name + '/' + encodeURIComponent(cfg.assistant.conversation) }, t('ui.confirm'))))),
  ];

  // Back from the assistant's page: what was proposed may be decided, what was open may be there.
  async function catchUp() {
    for (const x of live.talks) {
      if (gone) return;
      if (x.turn?.state === 'pending') { if (!live.sending) { live.sending = true; try { await follow(x); } finally { live.sending = false; } } }
      else if (x.turn?.actions?.some((a) => a.state === 'proposed')) {
        try { x.turn = await api({ op: 'turn', turn: x.turn.turn }); } catch { /* the last known state stays */ }
      }
    }
    if (!gone) draw();
  }

  turn('idle');
  live.page = { draw, busy: () => state !== 'idle', reading: (on) => { stop.hidden = !on; } };
  stop.hidden = !live.reading;
  show();
  if (canAsk) catchUp();
  if (listens(cfg) && !live.ear) choose(true);
  if (tells(cfg)) startWatch().catch(() => {});
  return () => {
    gone = true;
    live.page = null;
    if (!live.ear && !live.notice) quiet();
    show();
    if (rec) { rec.over = true; close(rec); }
    document.removeEventListener('keydown', down);
    document.removeEventListener('keyup', up);
    window.removeEventListener('blur', away);
  };
}
