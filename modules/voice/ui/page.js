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
const LISTEN = 'kombinat.voice.listen'; // this browser's choice

// What outlives a visit to the page while the panel is open: the talks, the voice and the ear.
const live = {
  talks: [], cfg: null, ctx: null, page: null, ear: null, sending: false, speech: 0, reading: false, spoken: [],
  aloud: true,
};
const alive = () => Boolean(live.page || live.ear);

// wait counts with the microphone's ticks while it is open: a hidden window slows its timers down.
const wait = (ms) => new Promise((r) => { if (live.ear) live.ear.waits.push([Date.now() + ms, r]); else setTimeout(r, ms); });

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
  live.reading = false;
  live.spoken = [];
  synth?.cancel();
  live.playing?.stop();
  live.playing = null;
  live.page?.reading(false);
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

// play reads with the module's own voice and fetches the next piece while one is heard. When that voice fails, the
// page says so and stays silent: no other voice takes over.
async function play(parts, mine) {
  const all = pieces(parts);
  live.sound ??= new AudioContext();
  if (live.sound.state === 'suspended') await Promise.race([live.sound.resume(), wait(1000)]);
  const fetchOne = (i) => {
    const got = i < all.length ? live.ctx.api({ op: 'speak', text: all[i] }) : null;
    got?.catch(() => {}); // whoever awaits it sees the error
    return got;
  };
  let next = fetchOne(0);
  for (let i = 0; i < all.length; i++) {
    let got;
    try {
      got = await next;
    } catch (err) {
      if (mine === live.speech) live.ctx.toast(live.ctx.t('ui.speaker.failed', { why: err.message }), true);
      return;
    }
    if (mine !== live.speech) return;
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

// read resolves when the last word is out, or when something else stopped the reading.
async function read(text) {
  quiet();
  const parts = sentences(text ?? '');
  if (!live.aloud || parts.length === 0) return;
  const mine = live.speech;
  const { cfg, ctx } = live;
  if (cfg.speaker !== 'browser') {
    if (live.page?.busy()) return;
    live.reading = true;
    live.page?.reading(true);
    await play(parts, mine);
    if (mine === live.speech) quiet();
    return;
  }
  const v = await voice(cfg.language === 'auto' ? ctx.lang : cfg.language);
  if (mine !== live.speech || !alive()) return;
  if (live.page?.busy()) { quiet(); return; }
  if (!v) { quiet(); ctx.toast(ctx.t('ui.novoice'), true); return; }
  live.reading = true;
  live.page?.reading(true);
  // The list keeps them: a browser may drop an utterance nobody holds, and with it the end event.
  live.spoken = parts.map((x) => Object.assign(new SpeechSynthesisUtterance(x), { voice: v, lang: v.lang, rate: cfg.talk.rate }));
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
  if (mine === live.speech) quiet();
}

// --- A sentence goes to the assistant; the answer comes back, is shown and read.

async function converse(text) {
  const { ctx } = live;
  if (live.sending) throw new Error(ctx.t('ui.busy'));
  live.sending = true;
  let talked;
  try {
    const turn = await ctx.api({ op: 'say', text, locale: ctx.lang });
    talked = { said: text, turn };
    live.talks.unshift(talked);
    await follow(talked);
    if (live.cfg.talk.do_at_once) await carryOut(talked.turn);
  } finally {
    live.sending = false;
    show();
  }
  if (alive() && talked.turn.state !== 'pending') await read(aloudText(talked.turn));
}

// Looks until the answer is there.
async function follow(talked) {
  let bad = 0;
  for (let ms = 1000; alive() && talked.turn.state === 'pending'; ms = Math.min(ms * 1.2, 2000)) {
    show();
    await wait(ms);
    if (!alive()) return;
    try {
      talked.turn = await live.ctx.api({ op: 'turn', turn: talked.turn.turn });
      bad = 0;
    } catch (err) {
      if (++bad === 5) talked.turn = { ...talked.turn, state: 'failed', problem: err.message };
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
  const said = live.cfg.talk.read === 'short' ? turn.speech || turn.answer : turn.answer || turn.speech;
  return [said, ...(turn.actions ?? []).map((a) => (a.state === 'proposed'
    ? t('ui.say.waits', { title: a.title }) : t('ui.say.' + (a.state === 'done' ? 'done' : 'failed'), { title: a.title, result: a.result })))].join('\n');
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
    if (loud) { this.loud++; this.still = 0; } else this.still++;
    return this.still >= this.pause || this.count + 512 > this.max ? 'end' : '';
  }
}

function first(chunks, seconds) {
  const out = [];
  let left = seconds * RATE;
  for (const c of chunks) { if (left <= 0) break; out.push(c.slice(0, left)); left -= c.length; }
  return out;
}

const deaf = () => live.reading || live.sending || Boolean(live.page?.busy());

class Ear {
  constructor() {
    this.waits = [];
    this.cut = new Cutter(live.cfg.listen.pause_ms, live.cfg.record.max_seconds);
    this.now = null; // the sentence that is being said
    this.queue = 0;
    this.last = Promise.resolve();
    this.openUntil = 0; // until then a sentence needs no wake word
    this.state = 'waiting';
    this.over = false;
  }

  async open() {
    this.stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
    this.audio = new AudioContext({ sampleRate: RATE });
    await this.audio.audioWorklet.addModule(import.meta.url);
    if (this.over) { this.close(); return; }
    const tap = new AudioWorkletNode(this.audio, 'voice-tap', { numberOfOutputs: 0, channelCount: 1, channelCountMode: 'explicit' });
    tap.port.onmessage = (e) => this.take(e.data);
    this.audio.createMediaStreamSource(this.stream).connect(tap);
    this.stream.getTracks().forEach((x) => { x.onended = () => { if (!this.over) { stopEar(); live.ctx.toast(live.ctx.t('ui.ear.lost'), true); } }; });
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
    if (deaf() || now < this.deafUntil) { this.cut.reset(); this.now = null; return; }
    const what = this.cut.feed(samples);
    if (what === 'start') this.now = { free: now < this.openUntil, check: null };
    if (this.now && !this.now.free && !this.now.check && this.queue === 0 && this.cut.count >= CHECK * RATE) this.now.check = this.look(this.cut.chunks);
    if (what === 'end') {
      const said = { ...this.now, chunks: this.cut.chunks, count: this.cut.count, loud: this.cut.loud };
      this.now = null;
      this.cut.reset();
      if (said.loud >= 5 && this.queue < 2) this.next(said);
    } else if (this.queue === 0 && !this.now) this.is(now < this.openUntil ? 'open' : 'waiting');
  }

  look(chunks) {
    const asked = live.ctx.api({ op: 'hear', wake: 'check', audio: base64(wav(first(chunks, CHECK))) });
    asked.catch(() => {}); // whoever awaits it sees the error
    return asked;
  }

  next(said) {
    this.queue++;
    this.last = this.last.then(() => this.hear(said)).catch((err) => { if (!this.over) live.ctx.toast(err.message, true); }).finally(() => { this.queue--; });
  }

  async hear(said) {
    if (this.over || deaf()) return;
    let text = '';
    if (!said.free) {
      this.is('checking');
      const got = await (said.check ?? this.look(said.chunks));
      if (this.over || !got.woken) return;
      text = got.text;
    }
    if (said.free || said.count > CHECK * RATE) {
      this.is('hearing');
      text = (await live.ctx.api({ op: 'hear', wake: 'strip', audio: base64(wav(said.chunks)) })).text;
    }
    if (this.over || deaf()) return;
    if (!text) {
      if (!said.free) { this.beep(880); this.openUntil = Date.now() + 8000; }
      return;
    }
    this.beep(660);
    this.openUntil = 0;
    this.is('thinking');
    await converse(text);
    this.deafUntil = Date.now() + 300; // the room's echo of the last word
    this.openUntil = Date.now() + live.cfg.listen.follow_seconds * 1000;
  }

  beep(pitch) {
    const at = this.audio.currentTime;
    const tone = this.audio.createOscillator();
    const gain = this.audio.createGain();
    tone.frequency.value = pitch;
    gain.gain.setValueAtTime(0.08, at);
    gain.gain.exponentialRampToValueAtTime(0.001, at + 0.18);
    tone.connect(gain).connect(this.audio.destination);
    tone.start(at);
    tone.stop(at + 0.2);
    this.deafUntil = Date.now() + 250;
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
  if (!live.page) quiet();
  show();
}

const noMic = (err) => (err.name === 'NotAllowedError' ? live.ctx.t('ui.nomic.denied') : err.name === 'NotFoundError' ? live.ctx.t('ui.nomic.none') : err.message);

// Away from the page a sign says that the microphone is open, and leads back to the switch.
let badge = null;
function show() {
  live.page?.draw();
  badge?.remove();
  badge = null;
  if (!live.ear || live.page) return;
  const { h, t } = live.ctx;
  badge = h('a.btn', { href: '#/m/voice', role: 'status' }, '● ' + t('ui.ear.' + live.ear.state, { word: live.cfg.listen.name }));
  Object.assign(badge.style, { position: 'fixed', right: '1rem', bottom: '3rem', zIndex: 50 });
  document.body.append(badge);
}

// A newer copy of this file takes over from the one before it.
if (globalThis.document) {
  document.dispatchEvent(new Event('kombinat:voice-stop'));
  for (const e of ['kombinat:voice-stop', 'kombinat:logout']) document.addEventListener(e, stopEar);
}

export default async function mount(root, ctx) {
  const { h, t, api, status, toast, guarded, lang } = ctx;
  root.replaceChildren(h('p.empty', {}, t('ui.loading')));
  const cfg = await api({ op: 'status' });
  Object.assign(live, { cfg, ctx });
  const max = cfg.record.max_seconds;
  const canAsk = cfg.assistant.state === 'ok';
  const canSave = cfg.tasks.state === 'ok';
  let state = 'idle'; // idle, opening, recording, hearing
  let rec = null; // { stream, audio, chunks, count }
  let pressed = 0;
  let latched = false;
  let gone = false;

  const hush = h('button.btn', { type: 'button', hidden: true, onclick: quiet }, t('ui.hush'));

  // --- The controls.

  const talk = h('button.btn.primary.vo-talk', { type: 'button', 'aria-pressed': 'false' });
  const level = h('meter', { min: 0, max: 1, value: 0, 'aria-label': t('ui.level') });
  const said = h('span.mute', { role: 'status' });
  const text = h('textarea', { rows: 3, maxLength: 4000, placeholder: t('ui.placeholder'), 'aria-label': t('ui.text'), onkeydown: (e) => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && canAsk) { e.preventDefault(); send.click(); }
  } });
  const send = h('button.btn.primary', { type: 'button', hidden: !canAsk, onclick: guarded(ask) }, t('ui.send'));
  const save = h('button.btn' + (canAsk ? '' : '.primary'), { type: 'button', hidden: !canSave, onclick: guarded(keep) }, t('ui.save'));
  const fresh = h('button.btn', { type: 'button', hidden: !canAsk, onclick: guarded(forget) }, t('ui.forget'));
  const once = h('input', { type: 'checkbox', checked: cfg.talk.send_at_once });
  if (!live.met) { live.met = true; live.aloud = cfg.talk.speak; }
  const aloud = h('input', { type: 'checkbox', checked: live.aloud, onchange: () => { live.aloud = aloud.checked; if (!live.aloud) quiet(); } });
  const listen = h('input', { type: 'checkbox', onchange: () => { choose(listen.checked); } });
  const heard = h('span.mute', { role: 'status' });
  const list = h('ul.vo-list');
  const notes = [];
  if (!cfg.ready) notes.push(t('ui.missing.' + cfg.missing, { path: cfg[cfg.missing] }));
  if (cfg.assistant.state === 'grant') notes.push(t('ui.grant'));
  else if (!canAsk) notes.push(t(canSave ? 'ui.noassistant' : 'ui.nothing', { assistant: cfg.assistant.name, tasks: cfg.tasks.name }));

  root.replaceChildren(h('div.vo', {}, notes.map((n) => h('p.vo-note', {}, n)),
    cfg.ready && canAsk && h('div.vo-row.vo-ear', {}, h('label', {}, listen, h('b', {}, t('ui.listen', { word: cfg.listen.name }))), heard),
    cfg.ready && talk, cfg.ready && h('div.vo-row', {}, level, said),
    text,
    h('div.vo-row', {}, send, save, hush, fresh),
    (canAsk || canSave) && h('div.vo-row', {}, canAsk && h('label', {}, once, t('ui.once')), h('label', {}, aloud, t('ui.aloud'))),
    list));

  async function choose(on) {
    try { localStorage.setItem(LISTEN, on ? '1' : '0'); } catch { /* until the next reload */ }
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

  async function keep() {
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
      a.state === 'proposed' && h('div', {}, h('a.btn', { href: '#/m/' + cfg.assistant.name }, t('ui.confirm'))))),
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
  live.page = { draw, busy: () => state !== 'idle', reading: (on) => { hush.hidden = !on; } };
  hush.hidden = !live.reading;
  show();
  if (canAsk) catchUp();
  let wanted = null;
  try { wanted = localStorage.getItem(LISTEN); } catch { /* the switch starts off */ }
  if (wanted === '1' && cfg.ready && canAsk && !live.ear) choose(true);
  return () => {
    gone = true;
    live.page = null;
    if (!live.ear) quiet();
    show();
    if (rec) { rec.over = true; close(rec); }
    document.removeEventListener('keydown', down);
    document.removeEventListener('keyup', up);
    window.removeEventListener('blur', away);
  };
}
