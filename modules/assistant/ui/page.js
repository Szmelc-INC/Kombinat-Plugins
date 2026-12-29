// Assistant page: a conversation with Kombinat; proposed actions wait for a button.
// Everything shown is data from a model, agents or files: it only ever becomes text nodes.
const MAIN = 'web:main';
const LOOK_MS = 1500;
const MARKS = { proposed: 'needs', done: 'done', failed: 'failed', rejected: 'idle', expired: 'idle' };

export default async function mount(root, ctx) {
  const { h, t, api, status, guarded, when, onEvents, lang } = ctx;
  const HERE = '#/m/' + ctx.module;
  let current = MAIN;
  let turns = [];
  let talks = [];
  let timer = 0;
  let gen = 0; // a slow answer never lands in a conversation that was left
  let gone = false;
  let drawn = '';

  const text = h('textarea', { rows: 2, maxLength: 4000, placeholder: t('ui.placeholder'), 'aria-label': t('ui.sentence'), onkeydown: (e) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); form.requestSubmit(send); }
  } });
  const send = h('button.btn.primary', { type: 'submit' }, t('ui.send'));
  const form = h('form.as-form', { onsubmit: guarded(say) }, text, h('div.as-row', {}, send, h('span.small.mute', {}, t('ui.hint'))));
  const thread = h('div.as-thread', { role: 'log', 'aria-live': 'polite' });
  const list = h('ul.as-list');
  const forget = h('button.btn', { type: 'button', onclick: guarded(drop) }, t('ui.forget'));
  root.replaceChildren(h('div.as', {},
    h('div.as-main', {}, thread, form),
    h('aside.as-side', { 'aria-label': t('ui.talks') }, h('h3', {}, t('ui.talks')),
      h('button.btn', { type: 'button', onclick: () => open('web:' + Date.now().toString(36)) }, t('ui.new')), list, forget)));

  // An address may name the conversation: #/m/assistant/voice:main, as the page of voice does.
  function named() {
    try {
      const name = location.hash.startsWith(HERE + '/') ? decodeURIComponent(location.hash.slice(HERE.length + 1)) : '';
      return /^[a-z0-9:_-]{1,80}$/.test(name) ? name : null;
    } catch {
      return null;
    }
  }

  const pending = () => turns.at(-1)?.state === 'pending';

  async function say() {
    const words = text.value.trim();
    if (!words) return;
    const mine = gen;
    await api({ op: 'say', conversation: current, text: words, locale: lang === 'pl' ? 'pl' : 'en' });
    if (gone) return;
    if (text.value.trim() === words) text.value = '';
    if (mine === gen) await load();
    await loadTalks();
  }

  async function load() {
    const mine = gen;
    const got = await api({ op: 'history', conversation: current });
    if (gone || mine !== gen) return;
    turns = got.turns;
    draw();
    follow();
  }

  function follow() {
    clearTimeout(timer);
    if (gone || !pending()) return;
    timer = setTimeout(async () => {
      if (!document.hidden) await load().catch(() => {});
      follow();
    }, LOOK_MS);
  }

  function draw() {
    const sign = JSON.stringify([current, turns]);
    if (sign === drawn) return;
    drawn = sign;
    thread.replaceChildren(...turns.map(one));
    if (turns.length === 0) thread.replaceChildren(h('p.empty', {}, t('ui.empty')));
    forget.hidden = turns.length === 0;
    thread.scrollTop = thread.scrollHeight;
  }

  const one = (x) => h('article.as-turn', {},
    h('div.as-human', {}, h('p', {}, x.text), h('time.small.mute', {}, when(x.created_at).slice(0, 16))),
    x.state === 'pending' && h('p.as-think', {}, status('working', t('ui.thinking'))),
    x.answer && h('div.as-answer', {}, x.answer),
    x.actions.map(card),
    x.problem && h('p.as-problem', {}, x.problem));

  function card(a) {
    const waits = a.state === 'proposed' && !a.result;
    return h('section.as-action' + (a.risk === 'high' ? '.as-high' : ''), { 'aria-label': a.title },
      h('header', {}, h('b', {}, a.title), status(MARKS[a.state] ?? 'idle', t('ui.state.' + a.state)), waits && a.risk === 'high' && h('span.as-look', {}, t('ui.high'))),
      h('div.as-details', {}, a.details),
      a.result && h('p', {}, a.result),
      waits && h('div.as-row', {},
        h('button.btn.primary', { type: 'button', 'aria-label': `${t('ui.confirm')}: ${a.title}`, onclick: guarded(() => decide({ op: 'confirm', action: a.id, digest: a.digest })) }, t('ui.confirm')),
        h('button.btn', { type: 'button', 'aria-label': `${t('ui.reject')}: ${a.title}`, onclick: guarded(() => decide({ op: 'reject', action: a.id })) }, t('ui.reject')),
        h('span.small.mute', {}, t('ui.until', { time: when(a.expires).slice(11, 16) }))));
  }

  async function decide(request) {
    try {
      await api(request);
    } finally {
      await load();
      await loadTalks();
    }
  }

  async function open(name) {
    gen++;
    clearTimeout(timer);
    current = name;
    turns = [];
    calm();
    draw();
    drawTalks();
    if (location.hash.startsWith(HERE)) history.replaceState(null, '', HERE + '/' + encodeURIComponent(name));
    text.focus();
    await load();
  }

  // The second press deletes.
  let sure = 0;
  function calm() { clearTimeout(sure); sure = 0; forget.textContent = t('ui.forget'); }
  async function drop() {
    if (!sure) {
      forget.textContent = t('ui.sure');
      sure = setTimeout(calm, 4000);
      return;
    }
    await api({ op: 'forget', conversation: current });
    await loadTalks();
    await open(talks[0]?.conversation ?? MAIN);
  }

  function drawTalks() {
    const names = talks.some((x) => x.conversation === current) ? talks : [{ conversation: current, last: '', waiting: 0 }, ...talks];
    list.replaceChildren(...names.map((x) => h('li', { 'aria-current': x.conversation === current ? 'true' : null },
      h('button', { type: 'button', onclick: guarded(() => open(x.conversation)) },
        h('span.as-last', {}, x.last || t('ui.new')),
        h('span.as-row.small.mute', {}, x.conversation, x.updated_at && h('time', {}, when(x.updated_at).slice(5, 16))),
        x.waiting > 0 && status('needs', t('ui.waiting', { count: x.waiting }))))));
  }

  async function loadTalks() {
    talks = (await api({ op: 'talks' })).talks;
    if (!gone) drawTalks();
  }

  try {
    await loadTalks();
    current = named() ?? talks.find((x) => x.conversation.startsWith('web:'))?.conversation ?? MAIN;
    drawTalks();
    await load();
  } catch (err) {
    thread.replaceChildren(h('p.as-problem', {}, err.message));
  }
  onEvents(() => Promise.all([load(), loadTalks()]).catch(() => {}));
  return () => { gone = true; gen++; clearTimeout(timer); clearTimeout(sure); };
}
