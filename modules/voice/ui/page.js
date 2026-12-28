// Voice page: hold to talk, the text, the answer. Everything shown is data and
// only ever becomes text nodes. The panel serves one script per module, so this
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
const talks = []; // kept while the panel is open, so a visit to another page loses nothing
const wait = (ms) => new Promise((r) => { setTimeout(r, ms); });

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

export default async function mount(root, ctx) {
  const { h, t, api, status, toast, guarded, lang } = ctx;
  root.replaceChildren(h('p.empty', {}, t('ui.loading')));
  const cfg = await api({ op: 'status' });
  const max = cfg.record.max_seconds;
  const canAsk = cfg.assistant.state === 'ok';
  const canSave = cfg.tasks.state === 'ok';
  let state = 'idle'; // idle, opening, recording, hearing
  let rec = null; // { stream, audio, chunks, count }
  let pressed = 0;
  let latched = false;
  let sending = false;
  let gone = false;

  // --- Reading aloud, with installed voices only: the others send the text to a cloud.

  const synth = window.speechSynthesis;
  const tongue = cfg.language === 'auto' ? lang : cfg.language;
  const hush = h('button.btn', { type: 'button', hidden: true, onclick: () => quiet() }, t('ui.hush'));
  let speech = 0;

  function quiet() {
    speech++;
    synth?.cancel();
    hush.hidden = true;
  }

  async function voice() {
    if (!synth) return null;
    for (let i = 0; i < 10 && synth.getVoices().length === 0; i++) await wait(100);
    const all = synth.getVoices().filter((v) => v.localService && v.lang.toLowerCase().startsWith(tongue));
    return all.find((v) => cfg.talk.voice && v.name.toLowerCase().includes(cfg.talk.voice.toLowerCase())) ?? all[0] ?? null;
  }

  async function read(text) {
    quiet();
    if (!aloud.checked || !text) return;
    const mine = speech;
    const v = await voice();
    if (mine !== speech || gone || state !== 'idle') return;
    if (!v) { toast(t('ui.novoice'), true); return; }
    const parts = text.match(/[^.!?\n]+[.!?]*/g) ?? [text];
    hush.hidden = false;
    parts.forEach((p, i) => {
      const u = new SpeechSynthesisUtterance(p.trim());
      u.voice = v; u.lang = v.lang; u.rate = cfg.talk.rate;
      if (i === parts.length - 1) u.onend = () => { if (mine === speech) hush.hidden = true; };
      synth.speak(u);
    });
  }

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
  const aloud = h('input', { type: 'checkbox', checked: cfg.talk.speak, onchange: () => { if (!aloud.checked) quiet(); } });
  const list = h('ul.vo-list');
  const notes = [];
  if (!cfg.ready) notes.push(t('ui.missing.' + cfg.missing, { path: cfg[cfg.missing] }));
  if (cfg.assistant.state === 'grant') notes.push(t('ui.grant'));
  else if (!canAsk) notes.push(t(canSave ? 'ui.noassistant' : 'ui.nothing', { assistant: cfg.assistant.name, tasks: cfg.tasks.name }));

  root.replaceChildren(h('div.vo', {}, notes.map((n) => h('p.vo-note', {}, n)),
    cfg.ready && talk, cfg.ready && h('div.vo-row', {}, level, said),
    text,
    h('div.vo-row', {}, send, save, hush, fresh),
    (canAsk || canSave) && h('div.vo-row', {}, canAsk && h('label', {}, once, t('ui.once')), h('label', {}, aloud, t('ui.aloud'))),
    list));

  function show(next) {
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
    show('opening');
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
      show('recording');
    } catch (err) {
      close(mine);
      if (mine.over) return;
      rec = null;
      show('idle');
      toast(err.name === 'NotAllowedError' ? t('ui.nomic.denied') : err.name === 'NotFoundError' ? t('ui.nomic.none') : err.message, true);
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
    if (state === 'opening') { mine.over = true; show('idle'); toast(t('ui.early')); return; }
    show('hearing');
    if (mine.count < max * RATE) await wait(TAIL_MS);
    mine.over = true;
    close(mine);
    if (gone) return;
    try {
      const got = await api({ op: 'hear', audio: base64(wav(mine.chunks)) });
      if (gone) return;
      if (got.silent) toast(t('ui.silent'));
      else text.value = (text.value.trim() + ' ' + got.text).trim();
      show('idle');
      if (!got.silent && once.checked && canAsk && !sending) await ask();
    } catch (err) {
      if (!gone) { show('idle'); toast(err.message, true); }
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
    talks.unshift({ said: mine, note });
    if (!gone) { draw(); read(t('ui.saved.speech', { id: task.id })); }
  }

  async function ask() {
    const mine = text.value.trim();
    if (!mine) throw new Error(t('ui.empty'));
    if (sending) throw new Error(t('ui.busy'));
    sending = true;
    ready();
    try {
      const turn = await api({ op: 'say', text: mine, locale: lang });
      if (text.value.trim() === mine) text.value = '';
      const talked = { said: mine, turn };
      talks.unshift(talked);
      await follow(talked, true);
    } finally {
      sending = false;
    }
  }

  // Looks until the answer is there; only an answer that was waited for is read aloud.
  async function follow(talked, loud) {
    let bad = 0;
    for (let ms = 1000; !gone && talked.turn.state === 'pending'; ms = Math.min(ms * 1.2, 2000)) {
      draw();
      await wait(ms);
      if (gone) return;
      try {
        talked.turn = await api({ op: 'turn', turn: talked.turn.turn });
        bad = 0;
      } catch (err) {
        if (++bad === 5) talked.turn = { ...talked.turn, state: 'failed', problem: err.message };
      }
    }
    if (gone) return;
    draw();
    if (loud) read(talked.turn.state === 'done' ? talked.turn.speech || talked.turn.answer : t('ui.failed'));
  }

  async function forget() {
    if (sending) throw new Error(t('ui.busy'));
    await api({ op: 'forget' });
    quiet();
    talks.length = 0;
    draw();
  }

  function draw() {
    list.replaceChildren(...talks.map((x) => h('li', {}, h('p.vo-said', {}, x.said), x.note && h('p.vo-answer', {}, x.note), x.turn && answer(x.turn))));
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
    for (const x of talks) {
      if (gone) return;
      if (x.turn?.state === 'pending') { sending = true; try { await follow(x, false); } finally { sending = false; } }
      else if (x.turn?.actions?.some((a) => a.state === 'proposed')) {
        try { x.turn = await api({ op: 'turn', turn: x.turn.turn }); } catch { /* the last known state stays */ }
      }
    }
    if (!gone) draw();
  }

  show('idle');
  draw();
  if (canAsk) catchUp();
  return () => {
    gone = true;
    quiet();
    if (rec) { rec.over = true; close(rec); }
    document.removeEventListener('keydown', down);
    document.removeEventListener('keyup', up);
    window.removeEventListener('blur', away);
  };
}
