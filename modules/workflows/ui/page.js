// Workflows page: runs and the library on the left, one run, a form or a definition on the right.
// Reports, titles and notes are data from agents and people: they only ever become text nodes.
const RUN_MARKS = { draft: 'needs', running: 'working', paused: 'idle', done: 'done', failed: 'failed', stopped: 'idle' };
const STEP_MARKS = { start: 'needs', review: 'needs', gate: 'needs', running: 'working', sending: 'working', checking: 'working', ready: 'working', done: 'done', failed: 'failed' };
const LOOK_MS = 10000;

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, toast, onEvents } = ctx;
  let runs = [];
  let library = [];
  let engine = true;
  let open = null; // the shown run
  let view = 'stages';
  let seen = ''; // what is drawn, to redraw only what changed
  let gen = 0; // a slow answer never lands in a view that was left
  const typed = new Map(); // what the human is typing survives a redraw
  const unfolded = new Set();

  const list = h('div.wf-list');
  const main = h('div.wf-main');
  root.replaceChildren(h('div.wf', {}, h('section.wf-side', { 'aria-label': t('ui.runs') }, list), main));

  // ---- small parts ------------------------------------------------------------------------

  const button = (text, fn, cls = '') => h('button.btn' + cls, { type: 'button', onclick: guarded(fn) }, text);

  // A click that loses something asks for a second one.
  function sure(text, fn) {
    let armed = 0;
    const b = button(text, async () => {
      if (Date.now() - armed > 4000) {
        armed = Date.now();
        b.textContent = t('ui.sure');
        setTimeout(() => { if (b.isConnected) b.textContent = text; }, 4000);
        return;
      }
      await fn();
    }, '.danger');
    return b;
  }

  function note(key, label) {
    return h('textarea.wf-note', { rows: 2, maxLength: 8000, 'data-key': key, 'aria-label': label, placeholder: label, value: typed.get(key) ?? '', oninput: (e) => typed.set(key, e.target.value) });
  }

  function fold(key, summary, ...body) {
    return h('details', { open: unfolded.has(key), ontoggle: (e) => unfolded[e.target.open ? 'add' : 'delete'](key) }, h('summary', {}, summary), ...body);
  }

  // A small part of Markdown, as nodes: fenced code, headings, lists, bold and inline code.
  function prose(text) {
    const out = [];
    let code = null;
    let para = [];
    const flush = () => { if (para.length) out.push(h('p', {}, inline(para.join('\n')))); para = []; };
    for (const l of (text ?? '').split('\n')) {
      if (/^\s*```/.test(l)) {
        if (code) { out.push(h('pre.out', {}, code.join('\n'))); code = null; } else { flush(); code = []; }
      } else if (code) code.push(l);
      else if (l.trim() === '') flush();
      else if (/^#{1,6}\s/.test(l)) { flush(); out.push(h('h4', {}, inline(l.replace(/^#+\s+/, '')))); }
      else if (/^\s*([-*]|\d+\.)\s/.test(l)) { flush(); out.push(h('p.wf-li', {}, inline(l.trim().replace(/^[-*]\s/, '• ')))); }
      else para.push(l);
    }
    flush();
    if (code) out.push(h('pre.out', {}, code.join('\n')));
    return h('div.wf-text', {}, out);
  }
  const inline = (s) => s.split(/(\*\*[^*\n]+\*\*|`[^`\n]+`)/).map((x) => (x.length > 4 && x.startsWith('**') && x.endsWith('**') ? h('b', {}, x.slice(2, -2))
    : x.length > 2 && x.startsWith('`') && x.endsWith('`') ? h('code', {}, x.slice(1, -1)) : x));

  // ---- the list -------------------------------------------------------------------------------

  // word shows the title, description or when of a built-in workflow in the reader's language. What
  // the human saved, renamed or changed is shown as it was written.
  function word(name, key, text) {
    const e = library.find((x) => x.name === name);
    return e?.source === 'built-in' && text && e[key] === text ? t(`library.${name}.${key}`) : text;
  }
  function label(name, input) {
    const e = library.find((x) => x.name === name);
    const same = e?.source === 'built-in' && input.label && e.inputs.some((i) => i.name === input.name && i.label === input.label);
    return same ? t(`library.${name}.input.${input.name}`) : input.label || input.name;
  }

  function runItem(r) {
    const waits = r.waits.filter((w) => w.what !== 'draft');
    return h('li', { 'aria-current': open?.id === r.id ? 'true' : null }, h('button.wf-item', { type: 'button', onclick: guarded(() => choose(r.id)) },
      h('span.wf-title', {}, word(r.workflow, 'title', r.title)),
      h('span.wf-meta', {}, waits.length > 0 ? status('needs', t('wait.' + waits[0].what)) : status(RUN_MARKS[r.status] ?? 'idle', t('run.' + r.status)),
        h('span', {}, `${r.done}/${r.total}`), h('time', {}, when(r.changed_at).slice(5, 16))),
      waits[0]?.title && h('span.wf-why', {}, waits[0].title)));
  }

  function drawList() {
    const waiting = runs.filter((r) => r.waits.length > 0);
    const active = runs.filter((r) => r.waits.length === 0 && ['running', 'paused'].includes(r.status));
    const others = runs.filter((r) => !waiting.includes(r) && !active.includes(r));
    const part = (key, items) => items.length > 0 && [h('h3', {}, `${t(key)} · ${items.length}`), h('ul', {}, items.map(runItem))];
    list.replaceChildren(...[
      !engine && h('p.wf-warn', { role: 'alert' }, t('ui.engine')),
      part('ui.waiting', waiting), part('ui.active', active), part('ui.others', others),
      runs.length === 0 && h('p.empty', {}, t('ui.none')),
      h('h3', {}, t('ui.library')),
      h('ul', {}, library.map((d) => h('li', {}, h('button.wf-item', { type: 'button', onclick: guarded(() => form(d.name)) },
        h('span.wf-title', {}, word(d.name, 'title', d.title)), h('span.wf-meta', {}, h('span', {}, t('ui.steps', { count: d.steps })), d.project && h('span', {}, t('ui.project')),
          h('span', {}, t(d.source === 'saved' ? 'ui.savedmark' : 'ui.' + d.source))))))),
      h('p.wf-own', {}, button(t('ui.own'), () => source(null))),
    ].flat().filter(Boolean));
  }

  async function load(withLibrary) {
    const [a, b] = await Promise.all([api({ op: 'list' }), withLibrary ? api({ op: 'definitions' }) : null]);
    runs = a.runs;
    engine = a.engine;
    if (b) library = b.definitions;
    drawList();
    if (open) await reload();
  }

  // ---- one run -----------------------------------------------------------------------------------

  async function choose(id) {
    gen++;
    if (open?.id !== id) view = 'stages';
    open = { id };
    seen = '';
    await reload();
    drawList();
    main.scrollTop = 0;
  }

  async function reload() {
    const mine = gen;
    const id = open.id;
    const run = await api({ op: 'get', id });
    const handoff = view === 'handoff' && run.papers ? await api({ op: 'handoff', id }) : null;
    if (mine !== gen) return;
    const now = JSON.stringify([run, handoff, view]);
    if (now === seen) return;
    seen = now;
    open = run;
    draw(run, handoff);
  }

  // act sends a decision and shows what came of it.
  async function act(op, more = {}, key = null) {
    await api({ op, id: open.id, ...more });
    if (key) typed.delete(key);
    seen = '';
    await load(false);
  }

  function draw(run, handoff) {
    const focus = document.activeElement?.dataset?.key;
    const at = document.activeElement?.selectionStart;
    const top = main.scrollTop;
    const alive = ['running', 'paused'].includes(run.status);
    const tabs = [['stages', 'ui.stages'], run.papers && ['handoff', 'ui.handoff'], ['details', 'ui.details']].filter(Boolean);
    main.replaceChildren(
      h('header.wf-head', {}, h('h2', {}, word(run.workflow, 'title', run.title)),
        h('div.wf-row', {}, status(RUN_MARKS[run.status] ?? 'idle', t('run.' + run.status)), h('span.small.mute', {}, t('ui.progress', { done: run.done, total: run.total })),
          run.budget > 0 && h('span.small.mute', {}, t('ui.jobs', { jobs: run.jobs, budget: run.budget })),
          h('div.wf-acts', {},
            // The theme "studio" of the panel draws what goes on as a space, at an address of its own.
            alive && document.documentElement.dataset.theme === 'studio' && h('a.btn', { href: '#/work/' + encodeURIComponent('run:' + run.id) }, t('ui.space')),
            run.status === 'draft' && [button(t('ui.start'), () => act('start'), '.primary'), button(t('ui.edit'), () => form(run.workflow, run))],
            run.status === 'running' && button(t('ui.pause'), () => act('pause')),
            run.status === 'paused' && button(t('ui.resume'), () => act('resume'), '.primary'),
            run.status === 'failed' && button(t('ui.retry'), () => act('retry'), '.primary'),
            alive && sure(t('ui.stop'), () => act('stop')),
            !alive && sure(t('ui.remove'), async () => { await api({ op: 'remove', id: run.id }); leave(); await load(false); }))),
        run.error && h('p.wf-warn', {}, run.error),
        stampLine(run),
        run.papers_error && h('p.wf-warn', {}, t('ui.paperserror', { error: run.papers_error })),
        h('div.tabs', { role: 'tablist' }, tabs.map(([v, name]) => h('button', { type: 'button', role: 'tab', 'aria-selected': String(v === view), onclick: guarded(async () => { view = v; seen = ''; await reload(); }) }, t(name))))),
      h('div.wf-body', {}, view === 'handoff' && handoff ? handoffView(handoff) : view === 'details' ? details(run) : stages(run, alive)));
    main.scrollTop = top;
    if (focus) {
      const again = [...main.querySelectorAll('[data-key]')].find((x) => x.dataset.key === focus);
      again?.focus({ preventScroll: true });
      if (again && at !== undefined && at !== null) again.setSelectionRange?.(at, at);
    }
  }

  // The one approval of the whole run: where it waits, how long it holds, and the way to end it.
  function stampLine(run) {
    const s = run.stamp;
    if (s?.state === 'pending') return h('p.wf-warn', {}, t('ui.runstamp.pending', { id: s.approval }), ' ', h('a.btn', { href: '#/m/approvals' }, t('ui.stamps')));
    if (s?.state === 'active') return h('div.wf-row', {}, h('span.small.mute', {}, t('ui.runstamp.active', { id: s.approval, until: when(s.until), jobs: s.max_jobs })), sure(t('ui.revoke'), () => act('revoke')));
    return s?.error && h('p.small.mute', {}, t(s.state === 'off' ? 'ui.runstamp.off' : 'ui.runstamp.asking', { why: s.error }));
  }

  function stages(run, alive) {
    const out = [];
    if (run.output) out.push(panel(t('ui.result'), h('div.body', {}, prose(run.output))));
    if (run.coordinator) out.push(coordinator(run, alive));
    let section = '';
    for (const s of run.steps) {
      if (s.depth === undefined && (s.section ?? '') !== section) {
        section = s.section ?? '';
        if (section) out.push(h('h3.wf-section', {}, section));
      }
      out.push(step(run, s, alive));
    }
    return out;
  }

  function coordinator(run, alive) {
    const c = run.coordinator;
    const key = `${run.id}:project`;
    return panel(t('ui.coordinator'), h('div.body', {},
      c.working && h('p', {}, status('working', t('ui.coordworking')), ' ', jobLine(c.job)),
      c.error && h('p.wf-warn', {}, t('ui.coordheld', { error: c.error })),
      c.word ? h('p.wf-word', {}, inline(c.word), ' ', h('time.small.mute', {}, when(c.at).slice(5, 16))) : h('p.mute', {}, t('ui.coordquiet')),
      c.notes && fold(key + ':notes', t('ui.notes'), prose(c.notes)),
      alive && h('div.wf-decide', {}, note(key, t('ui.projectnote')), h('div.wf-acts', {}, button(t('ui.addnote'), () => act('note', { note: said(key) }, key))))));
  }

  function said(key) {
    const text = (typed.get(key) ?? '').trim();
    if (!text) throw new Error(t('ui.neednote'));
    return text;
  }

  const jobLine = (j) => j && h('span.small.mute', {}, [j.agent, j.id && `${j.module} #${j.id}`, t('job.' + j.state), j.covered_by && t('ui.covered', { id: j.covered_by }), j.continues && t('ui.continues', { id: j.continues }), j.why].filter(Boolean).join(' · '));

  function step(run, s, alive) {
    const key = `${run.id}:${s.path}`;
    const held = s.status === 'ready' && run.stamp?.state === 'pending';
    const words = () => (typed.get(key) ?? '').trim();
    const ask = (op, needed) => () => act(op, { step: s.path, round: ['approve', 'reject', 'begin'].includes(op) ? s.round ?? 0 : 0, note: needed ? said(key) : words() }, key);
    const acts = !alive ? [] : {
      start: [button(t('ui.begin'), ask('begin'), '.primary')],
      review: [button(t('ui.accept'), ask('approve'), '.primary'), button(t('ui.changes'), ask('reject', true))],
      gate: [button(t('ui.pass'), ask('approve'), '.primary'), sure(t('ui.refuse'), ask('reject', true))],
      failed: [button(t('ui.retry'), ask('retry'), '.primary')],
    }[s.status] ?? [];
    const waits = acts.length > 0;
    const sooner = alive && s.limit_until && button(t('ui.sooner'), () => act('retry', { step: s.path, round: 0, note: '' }, key));
    const box = h('div.wf-report');
    const fill = (text) => box.replaceChildren(prose(text));
    if (s.report) fill(s.report);
    const report = s.report && [box, s.cut && button(t('ui.whole'), async () => fill((await api({ op: 'text', id: run.id, step: s.path })).report), '.ghost')];
    return h('section.wf-step' + (waits ? '.wf-waits' : ''), { 'data-depth': String(s.depth ?? 0) },
      h('header', {}, h('b', {}, s.title), s.kind !== 'agent' && h('span.badge', {}, s.kind), s.tools && h('span.badge', {}, t('ui.tools', { set: s.tools })), held ? status('needs', t('wait.stamp')) : status(STEP_MARKS[s.status] ?? 'idle', t('step.' + s.status)),
        s.round > 1 && h('span.small.mute', {}, t('ui.round', { n: s.round })), jobLine(s.job), h('time.small.mute', {}, when(s.finished_at || s.started_at || '').slice(5, 16))),
      s.waits_for?.length > 0 && h('p.small.mute', {}, t('ui.waitsfor', { steps: s.waits_for.join(', ') })),
      s.job?.state === 'pending_approval' && h('p.wf-warn', {}, t('ui.stamp', { id: s.job.approval ?? '' }), ' ', h('a.btn', { href: '#/m/approvals' }, t('ui.stamps'))),
      s.error && h('p.wf-warn', {}, s.error, sooner && ' ', sooner),
      s.remarks && s.status !== 'pending' && h('p.small', {}, t('ui.remarks'), ': ', s.remarks),
      waits ? report : s.report && fold(key + ':report', t('ui.report'), report),
      s.note && h('p.small', {}, t('ui.yournote', { note: s.note })),
      waits && h('div.wf-decide', {}, note(key, t('ui.note')), h('div.wf-acts', {}, acts)),
      s.reopens && fold(key + ':reopen', t('ui.reopen'), h('div.wf-decide', {}, note(key, t('ui.notereopen')), h('div.wf-acts', {}, sure(t('ui.reopen'), () => act('reopen', { step: s.path, note: said(key) }, key))))),
      s.assert && fold(key + ':assert', t('ui.assert'), h('pre.out', {}, JSON.stringify(s.assert, null, 2))),
      s.prompt && fold(key + ':prompt', [t('ui.instructions'), s.skill && ` · ${s.skill}`], h('pre.out', {}, s.prompt), s.test && h('p.small', {}, t('ui.test', { test: s.test }))));
  }

  function handoffView(p) {
    return [h('p.small.mute', {}, t('ui.papers', { path: p.path })), prose(p.text)];
  }

  function details(run) {
    const fact = { workflow: run.workflow, dir: run.dir, papers: run.papers, by: run.created_by, created: when(run.created_at), started: run.started_at && when(run.started_at), finished: run.finished_at && when(run.finished_at),
      agents: Object.values(run.agents ?? {}).filter(Boolean).join(', ') };
    return [h('dl.facts', {}, Object.entries(fact).filter(([, v]) => v).flatMap(([k, v]) => [h('dt', {}, t('fact.' + k)), h('dd', {}, v)])),
      Object.values(run.inputs ?? {}).some(Boolean) && panel(t('ui.inputs'), h('div.body', {}, h('dl.facts', {}, Object.entries(run.inputs).filter(([, v]) => v).flatMap(([k, v]) => [h('dt', {}, k), h('dd.wf-pre', {}, v)])))),
      run.decisions?.length > 0 && panel(t('ui.decisions'), h('ul.rows', {}, run.decisions.map((d) => h('li', {}, h('time', {}, when(d.at).slice(5, 16)), h('span.act', {}, d.where), h('span.grow.wf-pre', {}, d.text)))))].filter(Boolean);
  }

  function leave() {
    gen++;
    open = null;
    seen = '';
    main.replaceChildren(h('p.empty', {}, t('ui.choose')));
  }

  // ---- a new run, or a draft ------------------------------------------------------------------------

  async function form(name, draft = null) {
    const mine = ++gen;
    const got = draft?.definition ? { definition: draft.definition, source: '' } : await api({ op: 'definition', name });
    if (mine !== gen) return;
    open = null;
    const d = got.definition;
    const entry = library.find((x) => x.name === d.name);
    const files = JSON.stringify(d.steps).includes('"needs":"full"');
    const fields = new Map();
    const title = h('input', { value: draft?.title ?? '', maxLength: 200, placeholder: word(d.name, 'title', d.title) });
    const dir = h('input', { value: draft?.dir ?? '', spellcheck: false, autocomplete: 'off', required: files });
    const text = h('input', { value: draft?.agents?.text ?? '', spellcheck: false, autocomplete: 'off' });
    const full = h('input', { value: draft?.agents?.full ?? '', spellcheck: false, autocomplete: 'off' });
    const field = (label, el, help) => h('label', {}, h('span', {}, label), el, help && h('span.mute', {}, help));
    const inputs = (d.inputs ?? []).map((i) => {
      const value = draft?.inputs?.[i.name] ?? i.default ?? '';
      const choices = i.type === 'yesno' ? [['yes', t('ui.yes')], ['no', t('ui.no')]] : (i.choices ?? []).map((c) => [c, c]);
      const el = i.type === 'text' ? h('textarea', { rows: 4, value })
        : choices.length ? h('select', {}, h('option', { value: '' }, '–'), choices.map(([v, n]) => h('option', { value: v, selected: v === value }, n)))
          : h('input', { value, inputMode: i.type === 'number' ? 'decimal' : 'text', autocomplete: 'off' });
      fields.set(i.name, el);
      return field(label(d.name, i) + (i.required ? ` (${t('ui.required')})` : ''), el);
    });
    const send = (start) => async () => {
      const run = await api({ op: draft ? 'update' : 'create', id: draft?.id ?? 0, definition: draft ? d : d.name, title: title.value, dir: dir.value.trim(), start,
        agents: { text: text.value.trim(), full: full.value.trim() }, inputs: Object.fromEntries([...fields].map(([k, el]) => [k, el.value])) });
      await choose(run.id);
      await load(false);
    };
    // Who starts a run sees first which steps get a program to work in.
    const named = (s) => (s.title || s.id) + (s.tools ? ` (${t('ui.tools', { set: s.tools })})` : '');
    main.replaceChildren(
      h('header.wf-head', {}, h('h2', {}, word(d.name, 'title', d.title)), d.description && h('p', {}, word(d.name, 'description', d.description)), d.when && h('p.small.mute', {}, t('ui.when', { when: word(d.name, 'when', d.when) }))),
      h('div.wf-body', {}, h('form.form', { onsubmit: guarded(send(true)) }, field(t('ui.title'), title), inputs,
        (files || d.project) && field(t('ui.dir') + (files ? ` (${t('ui.required')})` : ''), dir, t('ui.dirhelp')),
        h('div.wf-two', {}, field(t('ui.textagent'), text, t('ui.agenthelp')), files && field(t('ui.fullagent'), full, t('ui.agenthelp'))),
        h('div.wf-acts', {}, h('button.btn.primary', { type: 'submit' }, t('ui.startnow')), button(t(draft ? 'ui.savedraft' : 'ui.draft'), send(false)),
          button(t('ui.source'), () => source(d, entry, draft)))),
      panel(t('ui.stages'), h('ol.wf-plan', {}, d.steps.map((s) => h('li', {}, named(s), s.steps && h('span.mute', {}, ' · ' + s.steps.map(named).join(', '))))))));
    main.scrollTop = 0;
    drawList();
  }

  // ---- a definition as JSON ---------------------------------------------------------------------------

  const EXAMPLE = { name: 'my-workflow', title: 'My workflow', inputs: [{ name: 'task', label: 'Task', type: 'text', required: true }], steps: [{ id: 'first', title: 'First step', review: true, prompt: '{{task}}' }] };

  function source(d, entry = null, draft = null) {
    gen++;
    open = null;
    const area = h('textarea.wf-json', { spellcheck: false, 'aria-label': t('ui.source'), value: JSON.stringify(d ?? EXAMPLE, null, 2) });
    const read = () => { try { return JSON.parse(area.value); } catch (e) { throw new Error('JSON: ' + e.message); } };
    main.replaceChildren(
      h('header.wf-head', {}, h('h2', {}, d ? word(d.name, 'title', d.title) : t('ui.own')), h('p.small.mute', {}, t('ui.sourcehelp')),
        h('div.wf-acts', {},
          button(t('ui.check'), async () => { await api({ op: 'validate', definition: read() }); toast(t('ui.valid')); }),
          draft && button(t('ui.savedraft'), async () => {
            const run = await api({ op: 'update', id: draft.id, definition: read(), title: draft.title, dir: draft.dir ?? '', agents: draft.agents ?? {}, inputs: keep(draft.inputs, read()) });
            await choose(run.id);
            await load(false);
          }, '.primary'),
          button(t('ui.savelib'), async () => {
            const got = await api({ op: 'save', definition: read() });
            toast(t('ui.saved'));
            await load(true);
            await form(got.name);
          }, draft ? '' : '.primary'),
          entry?.source === 'saved' && sure(t('ui.forget'), async () => { await api({ op: 'forget', name: entry.name }); leave(); await load(true); }),
          button(t('ui.back'), () => (d ? form(d.name, draft) : leave()), '.ghost'))),
      h('div.wf-body', {}, area));
    drawList();
  }
  const keep = (inputs, d) => Object.fromEntries((d.inputs ?? []).filter((i) => i.name in (inputs ?? {})).map((i) => [i.name, inputs[i.name]]));

  leave();
  await load(true);
  onEvents(() => load(false).catch(() => {}));
  const timer = setInterval(() => { if (!document.hidden) load(false).catch(() => {}); }, LOOK_MS);
  return () => { gen++; open = null; clearInterval(timer); };
}
