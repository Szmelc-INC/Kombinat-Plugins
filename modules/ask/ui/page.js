// Ask page: one question to several agents, their answers side by side.
// Everything shown is data from agents or files: it only ever becomes text nodes.
const MARKS = { sending: 'working', pending_approval: 'needs', queued: 'idle', running: 'working', done: 'done', failed: 'failed', cancelled: 'failed', waiting: 'working', answered: 'done' };
const FIRST_MS = 2000;
const LAST_MS = 10000;

export default async function mount(root, ctx) {
  const { h, t, api, status, toast, guarded, when, onEvents } = ctx;
  let agents = [];
  let listed = false; // whether the agents could be read; until then the picker shows why not
  let wanted = null; // marks to set once they can
  let most = 8;
  let past = [];
  let open = null;
  let timer = 0;
  let gen = 0; // a slow answer never lands in a question that was left
  let gone = false;
  const chosen = new Set();
  const cards = new Map(); // agent -> { sign, node }: only a changed answer is drawn again

  const picker = h('div.ask-picker');
  const warning = h('p.ask-warning', { role: 'status', hidden: true });
  const text = h('textarea', { rows: 4, placeholder: t('ui.placeholder'), 'aria-label': t('ui.question'), oninput: () => { edited = true; }, onkeydown: (e) => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); form.requestSubmit(send); }
  } });
  const send = h('button.btn.primary', { type: 'submit' }, t('ui.send'));
  const form = h('form.ask-form', { onsubmit: guarded(submit) }, picker, text, warning,
    h('div.ask-row', {}, send, h('span.small.mute', {}, t('ui.hint'))));
  const talk = h('section.ask-talk', { hidden: true });
  const history = h('ul.ask-list');
  let edited = false;
  root.replaceChildren(h('div.ask', {}, h('div.ask-main', {}, form, talk),
    h('aside.ask-side', { 'aria-label': t('ui.history') }, h('h3', {}, t('ui.history')), history)));

  const sharedNames = () => agents.filter((a) => chosen.has(a.name) && a.place === 'shared').map((a) => a.name);
  const place = (p) => p === 'shared' ? status('risk', t('place.shared')) : h('span.small.mute', {}, t('place.' + p));

  function drawWarning() {
    const names = sharedNames();
    warning.hidden = names.length === 0;
    warning.textContent = names.length ? t('ui.warning', { names: names.join(', ') }) : '';
    send.textContent = t(names.length ? 'ui.send.shared' : 'ui.send');
  }

  function drawPicker() {
    picker.replaceChildren(h('fieldset', {}, h('legend', {}, t('ui.agents')),
      agents.length === 0 && h('p.empty', {}, t('ui.noagents')),
      agents.map((a) => h('label.ask-agent' + (a.place === 'shared' ? '.ask-shared' : ''), { title: a.available ? a.description : a.missing },
        h('input', { type: 'checkbox', checked: chosen.has(a.name), disabled: !a.available, onchange: (e) => { chosen[e.target.checked ? 'add' : 'delete'](a.name); drawWarning(); } }),
        h('span', {}, h('b', {}, a.name), a.model && h('span.small.mute', {}, ' ' + a.model), h('br'), a.available ? place(a.place) : h('span.small.mute', {}, t('ui.missing')))))));
    drawWarning();
  }

  async function loadAgents() {
    picker.replaceChildren(h('p.empty', {}, t('ui.loading')));
    try {
      const got = await api({ op: 'agents' });
      agents = got.agents;
      most = got.max_agents;
      listed = true;
      if (wanted) choose(wanted); else drawPicker();
    } catch (err) {
      picker.replaceChildren(h('p.empty', {}, err.message), h('button.btn', { type: 'button', onclick: guarded(loadAgents) }, t('ui.retry')));
    }
  }

  // choose marks the agents of an earlier question; a shared one is chosen by hand only.
  function choose(names) {
    wanted = names;
    if (!listed) return;
    chosen.clear();
    for (const a of agents) if (names.includes(a.name) && a.available && a.place !== 'shared') chosen.add(a.name);
    drawPicker();
  }

  async function submit() {
    const prompt = text.value.trim();
    const names = agents.filter((a) => chosen.has(a.name)).map((a) => a.name);
    if (names.length === 0) throw new Error(t('ui.none'));
    if (names.length > most) throw new Error(t('ui.many', { count: most }));
    if (!prompt) throw new Error(t('ui.empty'));
    const { question } = await api({ op: 'ask', agents: names, prompt, share: sharedNames().length > 0 });
    if (gone) return;
    if (text.value.trim() === prompt) text.value = '';
    look(question);
    await loadPast();
  }

  // --- One question.

  function look(q) {
    gen++;
    clearTimeout(timer);
    cards.clear();
    open = q;
    drawTalk();
    drawPast();
    talk.scrollIntoView({ block: 'start' });
    follow(FIRST_MS);
  }

  const word = (state) => status(state === 'partial' ? 'failed' : MARKS[state] ?? 'idle', t('state.' + state));
  const whole = (q) => q.state === 'failed' ? 'partial' : q.state;
  const grid = h('div.ask-grid');
  const facts = h('div.ask-row', { role: 'status' });
  const note = h('p.ask-warning');

  function drawTalk() {
    const q = open;
    talk.hidden = false;
    talk.replaceChildren(h('div.ask-question', {}, h('pre', {}, q.prompt), h('div.ask-row', {}, h('span.small.mute', {}, `#${q.id} · ${when(q.created_at).slice(0, 16)}`),
      h('button.btn', { type: 'button', onclick: () => { text.value = q.prompt; edited = true; choose(q.answers.map((a) => a.agent)); text.focus(); form.scrollIntoView({ block: 'nearest' }); } }, t('ui.again')))), facts, note, grid);
    grid.replaceChildren();
    drawAnswers();
  }

  function drawAnswers() {
    const q = open;
    facts.replaceChildren(word(whole(q)), h('span.small.mute', {}, t('ui.count', { done: q.answers.filter((a) => a.state === 'done').length, all: q.answers.length })));
    note.hidden = !q.note;
    note.textContent = q.note ? t('ui.note', { why: q.note }) : '';
    for (const a of q.answers) {
      const sign = JSON.stringify(a);
      const old = cards.get(a.agent);
      if (old?.sign === sign) continue;
      const node = card(q, a);
      if (old) old.node.replaceWith(node); else grid.append(node);
      cards.set(a.agent, { sign, node });
    }
  }

  function card(q, a) {
    const full = async () => (a.cut ? (await api({ op: 'answer', id: q.id, agent: a.agent })).text : a.text ?? '');
    const body = h('div.ask-text', {}, prose(a.text ?? ''));
    const why = a.state === 'pending_approval' && a.approval ? t('ui.approval', { id: a.approval })
      : a.limit ? (a.limit_until ? t('ui.limit', { agent: a.agent, time: when(a.limit_until).slice(0, 16) }) : t('ui.limit.later', { agent: a.agent }))
      : a.error || a.wait;
    return h('article.ask-card', { 'aria-label': a.agent },
      h('header', {}, h('b', {}, a.agent), a.model && h('span.small.mute', {}, a.model), word(a.state),
        a.wall_ms > 0 && h('span.small.mute', {}, t('ui.seconds', { count: (a.wall_ms / 1000).toFixed(1) })),
        a.state === 'done' && h('button.btn', { type: 'button', 'aria-label': `${t('ui.copy')}: ${a.agent}`, onclick: guarded(async () => { await navigator.clipboard.writeText(await full()); toast(t('ui.copied')); }) }, t('ui.copy'))),
      a.place === 'shared' && place('shared'),
      why && h('p.ask-why' + (a.error ? '.ask-bad' : ''), {}, why), a.state === 'done' && body,
      a.cut && h('button.btn', { type: 'button', onclick: guarded(async (e) => { const b = e.currentTarget ?? e.target; const got = await full(); body.replaceChildren(...prose(got)); b.remove(); }) }, t('ui.whole')),
      a.truncated && h('p.small.mute', {}, t('ui.truncated')));
  }

  // Text with its line breaks; of Markdown only fenced code, bold and inline code are drawn.
  function prose(s) {
    const out = [];
    let part = [];
    let code = false;
    const flush = () => {
      const block = code ? part.join('\n') : part.join('\n').trim();
      if (block) out.push(code ? h('pre', {}, block) : h('p', {}, inline(block)));
      part = [];
    };
    for (const l of s.split('\n')) {
      if (/^\s*```/.test(l)) { flush(); code = !code; } else part.push(l);
    }
    flush();
    return out;
  }

  const inline = (s) => s.split(/(\*\*[^*\n]+\*\*|`[^`\n]+`)/).map((x) => x.length > 4 && x.startsWith('**') && x.endsWith('**') ? h('b', {}, x.slice(2, -2))
    : x.length > 2 && x.startsWith('`') && x.endsWith('`') ? h('code', {}, x.slice(1, -1)) : x);

  // Looks again while answers are open: soon at first, then less often.
  function follow(ms) {
    clearTimeout(timer);
    if (gone || open?.state !== 'waiting') return;
    const mine = gen;
    timer = setTimeout(async () => {
      if (!document.hidden) {
        try {
          const { question } = await api({ op: 'show', id: open.id });
          if (mine !== gen) return;
          open = question;
          drawAnswers();
          if (open.state !== 'waiting') await loadPast();
        } catch (err) {
          if (mine !== gen) return;
          note.hidden = false;
          note.textContent = err.message;
        }
      }
      if (mine === gen) follow(Math.min(ms * 1.4, LAST_MS));
    }, ms);
  }

  // --- Earlier questions.

  function drawPast() {
    history.replaceChildren(...past.map((q) => h('li', { 'aria-current': q.id === open?.id ? 'true' : null },
      h('button', { type: 'button', onclick: guarded(async () => {
        const mine = ++gen;
        clearTimeout(timer);
        const { question } = await api({ op: 'show', id: q.id });
        if (mine === gen) look(question);
      }) }, h('span.ask-title', {}, q.title), h('span.ask-row.small.mute', {}, word(whole(q)), h('time', {}, when(q.created_at).slice(5, 16))),
      h('span.small.mute', {}, q.answers.map((a) => a.agent).join(', '))))));
    if (past.length === 0) history.replaceChildren(h('li.empty', {}, t('ui.nohistory')));
  }

  async function loadPast() {
    past = (await api({ op: 'list' })).questions;
    if (!gone) drawPast();
  }

  await Promise.all([loadAgents(), loadPast().catch((err) => history.replaceChildren(h('li.empty', {}, err.message)))]);
  if (past.length > 0 && !edited && chosen.size === 0) choose(past[0].answers.map((a) => a.agent));
  onEvents(() => loadPast().catch(() => {}));
  return () => { gone = true; gen++; clearTimeout(timer); };
}
