// Evaluations page: verdicts on the left, one job with its evidence on the right, the regulator below.
// Titles, facts, fixes and notes come from agents: they only ever become text nodes.
const MARKS = { open: 'needs', judging: 'working', pass: 'done', partial: 'needs', failed: 'failed' };
const LEVELS = { ok: 'done', warn: 'needs', bad: 'failed' };
const LIST_MS = 60000;

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, toast, onEvents } = ctx;
  let all = [];
  let open = null;
  let shown = ''; // the drawn details, so a reload never throws away what the human types
  let filter = '';
  let seq = 0;

  const summary = h('div.evl-summary');
  const chips = h('div.evl-chips', { role: 'group', 'aria-label': t('ui.filter') });
  const list = h('div');
  const details = h('div');
  const quality = h('div');
  const history = h('div');
  root.replaceChildren(summary, chips, h('div.grid2', {}, list, details), h('div.grid2', {}, quality, history));

  const word = (e) => (e.state === 'settled' ? e.verdict : e.state);
  const name = (w) => t((w in { open: 1, judging: 1 } ? 'state.' : 'verdict.') + w);
  const mark = (w) => status(MARKS[w] ?? 'idle', name(w));
  const by = (who, judge) => t('by.' + who, { judge: judge ?? '' }).trim();
  const number = (v) => (v === null || v === undefined ? t('ui.nothing') : v.toFixed(2));

  async function load() {
    const mine = ++seq;
    const [got, st, q, past] = await Promise.all([api({ op: 'list', limit: 200 }), api({ op: 'status' }), api({ op: 'quality' }), api({ op: 'history', limit: 50 })]);
    if (mine !== seq) return;
    all = got.evaluations;
    drawSummary(st);
    drawList();
    drawQuality(q.agents);
    drawHistory(past.changes, st.regulator);
    if (open !== null) await draw();
  }

  function drawSummary(st) {
    const j = st.judge;
    const last = st.last_tick && !st.last_tick.startsWith('0001') ? when(st.last_tick) : t('ui.never');
    summary.replaceChildren(h('p', {}, j.enabled ? t('ui.judge.on', { used: j.used, limit: j.per_day, waiting: j.waiting }) : t('ui.judge.off')),
      h('p.small.mute', {}, t('ui.tick', { time: last })), st.problem ? h('p.small', {}, t('ui.problem', { problem: st.problem })) : '');
  }

  function drawList() {
    const chip = (value, label, n) => h('button', { type: 'button', 'aria-pressed': String(filter === value), onclick: () => { filter = value; drawList(); } }, label, h('span', {}, String(n)));
    chips.replaceChildren(chip('', t('ui.all'), all.length), ...['open', 'judging', 'partial', 'failed', 'pass']
      .map((w) => [w, all.filter((e) => word(e) === w).length]).filter(([w, n]) => n > 0 || w === filter).map(([w, n]) => chip(w, name(w), n)));
    const some = all.filter((e) => !filter || word(e) === filter);
    list.replaceChildren(panel(t('ui.jobs', { count: some.length }), some.length === 0 ? h('p.empty', {}, t('ui.none')) : h('ul.rows.evl-rows', {}, some.map((e) =>
      h('li', {}, mark(word(e)),
        h('button.btn.ghost.grow', { type: 'button', 'aria-current': e.job === open ? 'true' : null, onclick: guarded(async () => { open = e.job; drawList(); await draw(); }) }, e.title || t('ui.job', { job: e.job })),
        h('span.act', {}, e.agent), h('span.act', {}, '#' + e.job))))));
  }

  async function draw() {
    const mine = open;
    const got = await api({ op: 'show', job: mine }).catch(() => null);
    if (mine !== open) return;
    const key = JSON.stringify(got);
    if (key === shown) return;
    shown = key;
    if (!got) return details.replaceChildren(h('p.empty', {}, t('ui.choose')));
    const e = got.evaluation;
    const items = (key, rows) => rows?.length > 0 && [h('h3', {}, t(key)), h('ul.evl-list', {}, rows)];
    details.replaceChildren(panel(t('ui.job', { job: e.job }), h('div.body.evl-body', {},
      h('div.inline', {}, mark(word(e)), h('b', {}, e.title)),
      h('p.small.mute', {}, [e.agent, e.requested_by, when(e.finished_at), e.by && by(e.by, e.judge?.agent)].filter(Boolean).join(' · ')),
      e.state === 'open' && e.question && h('p', {}, t('ui.question')),
      e.state === 'open' && e.waiting && h('p.small', {}, `${t('ui.waiting')}: ${e.waiting}`),
      !e.counts && h('p.small.mute', {}, t('ui.nocount')),
      items('ui.fixes', e.fixes.map((f) => h('li', {}, f))),
      e.notes && [h('h3', {}, t('ui.notes')), h('p', {}, e.notes)],
      items('ui.facts', e.facts.map((f) => h('li.evl-fact', {}, status(LEVELS[f.level] ?? 'idle', f.text)))),
      items('ui.commits', e.commits?.map((c) => h('li', {}, h('code', {}, c.hash), ' ', c.subject))),
      items('ui.earlier', e.previous?.map((p) => h('li', {}, `${name(p.verdict)}, ${by(p.by)}, ${when(p.at)}`))),
      decide(e))));
  }

  function decide(e) {
    const fixes = h('textarea', { 'aria-label': t('ui.fixes.input'), placeholder: t('ui.fixes.input') });
    const notes = h('input', { type: 'text', 'aria-label': t('ui.notes.input'), placeholder: t('ui.notes.input'), autocomplete: 'off' });
    const button = (verdict) => h('button.btn', { type: 'button', onclick: guarded(async () => {
      const ask = { op: 'decide', job: e.job, verdict, notes: notes.value };
      if (verdict === 'partial') ask.fixes = fixes.value.split('\n').filter((l) => l.trim());
      await api(ask);
      toast(t('ui.saved'));
      await load();
    }) }, name(verdict));
    return [h('h3', {}, t('ui.decide')), h('div.form', {}, fixes, notes, h('div.inline', {}, ['pass', 'partial', 'failed'].map(button),
      e.state !== 'judging' && h('button.btn.ghost', { type: 'button', onclick: guarded(async () => { await api({ op: 'check', job: e.job }); await load(); }) }, t('ui.check'))))];
  }

  function drawQuality(agents) {
    quality.replaceChildren(panel(t('ui.quality'), agents.length === 0 ? h('p.empty', {}, t('ui.quality.none')) : h('ul.rows.evl-rows', {}, agents.map((a) =>
      h('li', {}, h('b.evl-value', {}, a.value === null ? '–' : a.value.toFixed(2)), h('span.grow', {}, a.agent, a.value === null && h('span.small.mute', {}, ` ${t('ui.quality.missing')}`)),
        h('span.small.mute', {}, t('ui.quality.counts', a)))))));
  }

  function drawHistory(changes, on) {
    const newest = new Set();
    const agents = new Set();
    for (const c of changes) if (!c.undoes && !c.undone && !agents.has(c.agent)) { agents.add(c.agent); newest.add(c.id); }
    history.replaceChildren(panel(t('ui.history'), [!on && h('p.empty', {}, t('ui.off')), changes.length === 0 ? h('p.empty', {}, t('ui.history.none')) : h('ul.rows.evl-rows', {}, changes.map((c) =>
      h('li', {}, h('span.grow', {}, h('b', {}, `${c.agent}: ${number(c.from)} → ${number(c.to)}`), c.undone && h('span.small.mute', {}, ` (${t('ui.undone')})`),
        h('span.evl-why', {}, c.undoes ? t('ui.why.undo', { change: c.undoes }) : t('ui.why', c)),
        h('details', {}, h('summary', {}, t('ui.evidence', { count: c.evidence.length })), h('ul.evl-list', {}, c.evidence.map((p) => h('li', {}, `#${p.job}: ${name(p.verdict)}, ${by(p.by)}`))))),
        h('time.act', {}, when(c.at)),
        newest.has(c.id) && h('button.btn', { type: 'button', onclick: guarded(async () => { await api({ op: 'undo', change: c.id }); await load(); }) }, t('ui.undo')))))].filter(Boolean)));
  }

  details.replaceChildren(h('p.empty', {}, t('ui.choose')));
  await load();
  onEvents(() => load().catch(() => {}));
  const timer = setInterval(() => { if (!document.hidden) load().catch(() => {}); }, LIST_MS);
  return () => { seq++; open = null; clearInterval(timer); };
}
