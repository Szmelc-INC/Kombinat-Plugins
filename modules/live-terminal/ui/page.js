// Live terminal page of the web interface: the log by day with filters, payloads,
// and a live feed that keeps one waiting request open (ctx.events with wait).
const KEEP = 1000;
const FIRST = 200;
const WAIT = 25;

export default async function mount(root, ctx) {
  const { h, t, panel, guarded } = ctx;
  let alive = true;
  let paused = false;
  let gen = 0;
  let rows = [];
  let newest = 0;
  const input = (key) => h('input', { type: 'search', placeholder: t('ui.' + key), 'aria-label': t('ui.' + key) });
  const f = { actor: input('actor'), action: input('action'), subject: input('subject'), q: input('text') };
  const failures = h('input', { type: 'checkbox' });
  const payloads = h('input', { type: 'checkbox' });
  const pause = h('button.btn', { type: 'button', onclick: () => { paused = !paused; draw(); if (!paused) loop(++gen); } }, t('ui.pause'));
  const state = h('span.small.mute');
  const list = h('div.lt-list');
  const older = h('button.btn', { type: 'button', onclick: guarded(loadOlder) }, t('ui.older'));
  root.replaceChildren(
    h('form.inline.lt-filters', { onsubmit: guarded(restart) },
      f.actor, f.action, f.subject, f.q,
      h('label.small', {}, failures, ' ', t('ui.failures')),
      h('label.small', {}, payloads, ' ', t('ui.payloads')),
      h('button.btn.primary', { type: 'submit' }, t('ui.apply')), pause),
    panel(t('title'), h('div.body', {}, state, list, older)));
  failures.onchange = draw;
  payloads.onchange = draw;

  const query = () => Object.fromEntries(Object.entries(f).map(([k, el]) => [k, el.value.trim()]).filter(([, v]) => v));

  // failed mirrors the CLI: runs that did not end ok, invalid modules, worker exits, *.failed/.error/.rejected.
  function failed(e) {
    if (e.action === 'core.module.run') return (e.payload?.status ?? 'ok') !== 'ok';
    if (e.action === 'core.module.invalid' || e.action === 'core.module.worker.exit') return true;
    return /\.(failed|error|rejected)$/.test(e.action);
  }

  function row(e) {
    const ts = new Date(e.ts);
    const line = h('div.lt-line' + (failed(e) ? '.lt-fail' : ''), {},
      h('span.mono.mute', {}, ts.toLocaleTimeString()), ' ',
      h('span.mono.mute', {}, '#' + e.id), ' ',
      h('span.mono', {}, e.actor), ' ',
      h('b.mono', {}, e.action), ' ',
      e.subject && h('span.mono.mute', {}, '[' + e.subject + ']'), ' ',
      h('span', {}, e.summary));
    if (!e.payload || Object.keys(e.payload).length === 0) return line;
    const pre = h('pre.out.lt-payload', {}, JSON.stringify(e.payload, null, 2));
    return h('details.lt-event', { open: payloads.checked }, h('summary', {}, line), pre);
  }

  function draw() {
    pause.textContent = t(paused ? 'ui.resume' : 'ui.pause');
    state.textContent = paused ? t('ui.paused', { id: newest }) : t('ui.live', { count: rows.length, id: newest });
    const shown = failures.checked ? rows.filter(failed) : rows;
    if (shown.length === 0) {
      list.replaceChildren(h('p.empty', {}, t('ui.empty')));
      return;
    }
    const days = new Map();
    for (const e of shown) {
      const d = new Date(e.ts).toLocaleDateString(undefined, { weekday: 'short', year: 'numeric', month: '2-digit', day: '2-digit' });
      if (!days.has(d)) days.set(d, []);
      days.get(d).push(e);
    }
    list.replaceChildren(...[...days].map(([d, es]) => h('section.lt-day', {}, h('h3.small', {}, `${d} · ${es.length}`), es.map(row))));
  }

  function add(es) {
    if (es.length === 0) return;
    rows = rows.concat(es);
    if (rows.length > KEEP) rows = rows.slice(rows.length - KEEP);
    newest = Math.max(newest, ...es.map((e) => e.id));
    draw();
  }

  async function loadOlder() {
    if (rows.length === 0) return;
    const es = await ctx.events({ ...query(), before: rows[0].id, limit: FIRST });
    rows = es.concat(rows);
    draw();
  }

  async function restart() {
    const mine = ++gen;
    rows = [];
    newest = 0;
    const es = await ctx.events({ ...query(), limit: FIRST });
    if (mine !== gen) return;
    add(es);
    if (es.length === 0) {
      const last = await ctx.events({ limit: 1 });
      newest = last[0]?.id ?? 0;
      draw();
    }
    loop(mine);
  }

  // loop keeps one waiting request open; a new filter or a pause ends the old loop.
  async function loop(mine) {
    while (alive && !paused && mine === gen) {
      try {
        const es = await ctx.events({ ...query(), after: newest, limit: 1000, wait: WAIT });
        if (!alive || mine !== gen) return;
        add(es);
      } catch {
        state.textContent = t('ui.lost');
        await new Promise((r) => setTimeout(r, 3000));
      }
    }
  }

  await restart();
  return () => { alive = false; gen++; };
}
