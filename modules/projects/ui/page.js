// Projects page: a tile with a solid for every project, and one project with its rules.
// Everything shown is data from agents or files: it only ever becomes text nodes.
const HERE = '#/m/projects';
const SHAPES = ['house', 'bug', 'cube', 'crack', 'tower'];
const LISTS = ['folders', 'exclude', 'may', 'never', 'knowledge'];
const WORK = { open: 'needs', later: 'queued', accepted: 'done', fix: 'working', answered: 'done', withdrawn: 'idle' };
const SLOTS = 3;

// --- Solids of small blocks, seen from the corner. A block is [x, y, z, colour]; page.css has the colours.

const span = (a, b) => Array.from({ length: b - a }, (_, i) => a + i);
const box = (xs, ys, zs) => xs.flatMap((x) => ys.flatMap((y) => zs.map((z) => [x, y, z])));
const three = span(-1, 2);
const SOLIDS = {
  house: [...box(span(-2, 2), three, three).filter(([x, y, z]) => !(x === -2 && y === 1 && z === 1)).map(([x, y, z]) => [x, y, z, y === 1 && z === 0 && x % 2 === 0 ? 'blue' : 'clay']),
    [-1, 0, 2], [0, 0, 2], [-2, -1, 2]],
  bug: [...box(three, three, [0, 1]).map(([x, y, z]) => [x, y, z, z && (x + y) % 2 ? 'dark' : 'green']),
    [2, 0, 0, 'dark'], [3, 1, 1, 'amber'], [3, -1, 1, 'amber'], [-1, 2, -1, 'dark'], [1, 2, -1, 'dark'], [1, -2, -1, 'dark'], [-1, -2, -1, 'dark']],
  cube: box(three, three, three).filter(([x, y, z]) => !(x === 1 && y === 1 && z === 1)).map(([x, y, z]) => [x, y, z, x === 0 && y === 0 ? 'blue' : 'clay']),
  crack: box(three, three, three).map(([x, y, z]) => (x + z > 1 || (x === 1 && y === 1) ? [x + 0.55, y + 0.35, z + 0.35] : [x, y, z])),
  tower: [...box(three, three, [-2, -1]), ...box([-1, 0], [-1, 0], [0, 1, 2]).map(([x, y, z]) => [x, y, z, z === 1 && (x === 0) !== (y === 0) ? 'blue' : 'clay']), [-1, -1, 3]],
};

function svg(tag, attrs, ...kids) {
  const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  el.append(...kids);
  return el;
}

function solid(shape) {
  const S = 22;
  const at = (x, y, z) => `${((x - y) * 0.866 * S).toFixed(1)} ${(((x + y) * 0.5 - z) * S).toFixed(1)}`;
  const face = (side, colour, ...points) => svg('path', { d: `M${points.join('L')}Z`, class: `prj-${colour} prj-${side}` });
  const blocks = [...SOLIDS[shape] ?? SOLIDS.cube].sort((a, b) => a[0] + a[1] + a[2] - b[0] - b[1] - b[2]);
  return svg('svg', { viewBox: '-115 -125 230 230', class: 'prj-solid', 'aria-hidden': 'true' }, ...blocks.flatMap(([x, y, z, c = 'clay']) => {
    const p = (a, b, d) => at(x + a, y + b, z + d);
    return [face('top', c, p(0, 0, 1), p(1, 0, 1), p(1, 1, 1), p(0, 1, 1)), face('left', c, p(0, 1, 0), p(1, 1, 0), p(1, 1, 1), p(0, 1, 1)),
      face('right', c, p(1, 0, 0), p(1, 1, 0), p(1, 1, 1), p(1, 0, 1))];
  }));
}

// A folder on a Windows drive is shown the way Windows writes it.
export const shownPath = (p) => p.replace(/^\/mnt\/([a-z])(\/|$)/, (_, d) => d.toUpperCase() + ':/').replace(/^[A-Z]:\/.*/, (w) => w.replaceAll('/', '\\'));

// slug makes a project's name from its title: "Żółty dom 2" is zolty-dom-2, and -2, -3 when the name is taken.
export function slug(title, taken) {
  const base = title.toLowerCase().replaceAll('ł', 'l').normalize('NFD').replace(/\p{M}/gu, '').replace(/[^a-z0-9]+/g, '-').slice(0, 50).replace(/^-+|-+$/g, '') || 'project';
  let name = base;
  for (let n = 2; taken.includes(name); n++) name = `${base}-${n}`;
  return name;
}

// changes lists what a proposal adds to and takes from a card, field by field.
export function changes(live, draft) {
  const out = [];
  for (const key of ['title', 'about', 'shape', ...LISTS]) {
    const [a, b] = [live?.[key], draft[key]].map((v) => (Array.isArray(v) ? v : v ? [v] : []));
    const gone = a.filter((x) => !b.includes(x));
    const added = b.filter((x) => !a.includes(x));
    if (gone.length || added.length) out.push({ key, gone, added });
  }
  return out;
}

export default async function mount(root, ctx) {
  const { h, t, api, status, toast, guarded, when, onEvents, lang } = ctx;
  const plural = new Intl.PluralRules(lang);
  let projects = [];
  let counts = null; // null: no review module, so nothing is said about it
  let busy = false; // a form is open: news must not wipe what is typed
  let gone = false;
  const part = location.hash.startsWith(HERE + '/') ? location.hash.slice(HERE.length + 1) : '';
  const name = (() => { try { return decodeURIComponent(part); } catch { return part; } })();
  const body = h('div.prj');
  root.replaceChildren(body);

  // review answers the data of one command of that module, or null without it.
  async function review(...args) {
    try {
      const res = await ctx.call('review', '--json', ...args);
      const doc = JSON.parse(res.stdout);
      return doc.ok === false ? null : doc.data ?? null;
    } catch {
      return null;
    }
  }

  const fill = (...kids) => body.replaceChildren(...kids.filter(Boolean));

  async function load() {
    const [mine, open] = await Promise.all([api({ op: 'list' }), review('counts')]);
    projects = mine.projects;
    counts = open && (open.counts ?? open);
  }

  async function reload() {
    await load();
    if (!gone && !busy) draw();
  }

  const openOf = (p) => Number(counts?.[p.name]) || 0;
  const linkOf = (p) => `${HERE}/${encodeURIComponent(p.name)}`;

  function slots(p) {
    if (!counts) return null;
    const n = openOf(p);
    return h('p.prj-slots', {}, span(0, SLOTS).map((i) => h(i < n ? 'i.prj-full' : 'i')),
      h('span', {}, n === 0 ? t('ui.slots.none') : t(n > SLOTS ? 'ui.slots.more' : 'ui.slots', { count: n })));
  }

  const nextStep = (p) => p.next && h('p.prj-next', {}, h('b', {}, t('ui.next')), ' ', p.next);

  // --- All projects.

  function tile(p) {
    return h('a.prj-tile', { href: linkOf(p) }, solid(p.shape), h('h2', {}, p.title), p.about && h('p.prj-mute', {}, p.about),
      p.draft && status('needs', t('draft.waits')), p.live && slots(p), nextStep(p));
  }

  function drawAll() {
    const add = h('button.btn.primary', { type: 'button', onclick: () => edit(null) }, t('ui.new'));
    if (projects.length === 0) {
      body.replaceChildren(h('div.prj-empty', {}, solid('house'), h('h1', {}, t('ui.none')), h('p.prj-mute', {}, t('ui.none.help')), add));
      return;
    }
    add.classList.remove('primary');
    body.replaceChildren(h('header.prj-top', {}, h('h1', {}, t('title')), add), h('div.prj-grid', {}, projects.map(tile)));
  }

  // --- One project.

  function drawOne(p) {
    const n = openOf(p);
    fill(h('header.prj-hero', {}, h('div', {}, h('a.prj-back', { href: HERE }, t('ui.back')), h('h1', {}, p.title), p.about && h('p', {}, p.about),
      step(p), p.live && slots(p), h('div.prj-acts', {}, n > 0 && h('a.btn.primary', { href: '#/m/review/project/' + p.name }, t('ui.look', { count: n })),
        p.live && h('button.btn', { type: 'button', onclick: () => edit(p) }, t('ui.edit')))), solid(p.shape)),
    p.draft && proposal(p), p.live && h('div.prj-pad', {}, p.draft && h('h2.prj-now', {}, t('ui.now')), rules(p.live), counts && work(p)));
  }

  // step shows the next step and turns into a field when it is to be changed.
  function step(p) {
    const row = h('div.prj-step');
    const show = () => {
      busy = false;
      row.replaceChildren(h('p', {}, h('b', {}, t('ui.next')), ' ', p.next || h('span.prj-mute', {}, t('ui.next.none'))),
        h('button.prj-link', { type: 'button', 'aria-label': `${t('ui.next.edit')}: ${t('ui.next.label')}`, onclick: write }, t('ui.next.edit')));
    };
    const write = () => {
      busy = true;
      const field = h('input', { value: p.next, maxLength: 200, 'aria-label': t('ui.next.label'), onkeydown: (e) => { if (e.key === 'Escape') { e.stopPropagation(); show(); } } });
      row.replaceChildren(h('form', { onsubmit: guarded(async () => {
        const got = await api({ op: 'next', name: p.name, text: field.value });
        p.next = got.project.next;
        show();
      }) }, field, h('button.btn.primary', { type: 'submit' }, t('form.save')), h('button.btn', { type: 'button', onclick: show }, t('form.cancel'))));
      field.focus();
    };
    show();
    return row;
  }

  const path = (p) => h('span.prj-path', {}, shownPath(p));
  const list = (kind, lines, none) => lines.length ? h('ul.prj-' + kind, {}, lines.map((x) => h('li', {}, x))) : h('p.prj-mute', {}, t(none));
  const places = (label, lines) => lines.length > 0 && [h('p.prj-mute', {}, t(label)), h('ul.prj-dot', {}, lines.map((x) => h('li', {}, path(x))))];

  function rules(c) {
    return h('div.prj-cols', {}, h('section', {}, h('h3', {}, t('ui.may')), list('ok', c.may, 'ui.may.none')),
      h('section', {}, h('h3', {}, t('ui.never')), list('no', c.never, 'ui.never.none')),
      h('section', {}, h('h3', {}, t('ui.where')), places('ui.folder', c.folders), places('ui.closed', c.exclude), places('ui.know', c.knowledge)));
  }

  function proposal(p) {
    const value = (key, x) => (key === 'shape' ? t('shape.' + x) : ['may', 'never', 'title', 'about'].includes(key) ? x : path(x));
    const decide = (op, said) => guarded(async () => {
      try {
        await api({ op, name: p.name, stamp: p.stamp });
        toast(t(said));
      } finally {
        await reload(); // also when the proposal was changed meanwhile: then the new one is shown
      }
      if (!projects.some((x) => x.name === p.name)) location.hash = HERE;
    });
    return h('section.prj-draft', { 'aria-label': t('draft.waits') }, status('needs', t('draft.waits')), h('h2', {}, t(p.live ? 'draft.change' : 'draft.new')),
      h('p.prj-mute', {}, t('draft.by', { who: { cli: t('draft.from.cli'), web: t('draft.from.web') }[p.draft_by] ?? p.draft_by.replace(/^module:/, ''), when: day(p.draft_at) })),
      h('dl', {}, changes(p.live, p.draft).map(({ key, gone: out, added }) => h('div', {}, h('dt', {}, t('field.' + key)), h('dd', {}, h('ul', {},
        out.map((x) => h('li.prj-gone', { 'aria-label': t('draft.gone') }, h('del', {}, value(key, x)))),
        added.map((x) => h('li.prj-added', { 'aria-label': t('draft.added') }, h('ins', {}, value(key, x))))))))),
      h('div.prj-acts', {}, h('button.btn.primary', { type: 'button', onclick: decide('confirm', 'draft.confirmed') }, t('draft.confirm')),
        h('button.btn', { type: 'button', onclick: decide('reject', 'draft.rejected') }, t('draft.reject')),
        h('button.btn', { type: 'button', onclick: () => edit(p, true) }, t('draft.fix'))));
  }

  function day(ts) {
    const at = new Date(ts);
    const [date, time] = [when(ts).slice(0, 10), when(ts).slice(11, 16)];
    const back = new Date();
    if (at.toDateString() === back.toDateString()) return t('ui.today', { time });
    back.setDate(back.getDate() - 1);
    return at.toDateString() === back.toDateString() ? t('ui.yesterday', { time }) : date;
  }

  // work is filled in later: the page does not wait for another module.
  function work(p) {
    const rows = h('ul.prj-work');
    review('list', '--project', p.name).then((data) => {
      const all = (Array.isArray(data) ? data : Object.values(data ?? {}).find(Array.isArray) ?? []).filter((x) => x.kind !== 'question');
      const at = (x) => x.decided_at || x.created_at || '';
      all.sort((a, b) => (at(a) < at(b) ? 1 : -1));
      rows.replaceChildren(...all.slice(0, 8).map((x) => {
        const n = x.changed?.length ?? 0;
        return h('li', {}, h('div', {}, h('b', {}, x.title), h('small', {}, [n > 0 && t('ui.files.' + plural.select(n), { count: n }), day(at(x))].filter(Boolean).join(', '))),
          WORK[x.state] && status(WORK[x.state], t('work.' + x.state)));
      }));
      if (all.length === 0) rows.replaceWith(h('p.prj-mute', {}, t('ui.work.none')));
    });
    return h('section', {}, h('h3', {}, t('ui.work')), rows);
  }

  // --- The form: a new card, the card in force, or a proposal with corrections.

  function edit(p, fromDraft = false) {
    busy = true;
    const c = (fromDraft ? p.draft : p?.live) ?? { title: '', about: '', shape: 'cube', folders: [], exclude: [], may: [], never: [], knowledge: [] };
    const paths = ['folders', 'exclude', 'knowledge'];
    const hint = { folders: 'form.folders', exclude: 'form.exclude', knowledge: 'form.knowledge', may: 'form.lines', never: 'form.lines' };
    const title = h('input', { value: c.title, required: true, maxLength: 80 });
    const about = h('input', { value: c.about, maxLength: 200 });
    const next = h('input', { value: p?.next ?? '', maxLength: 200 });
    const area = Object.fromEntries(LISTS.map((k) => [k, h('textarea', { rows: Math.max(k === 'exclude' || k === 'knowledge' ? 2 : 3, c[k].length + 1), spellcheck: !paths.includes(k), required: k === 'folders',
      value: c[k].map(paths.includes(k) ? shownPath : String).join('\n') })]));
    const label = (key, el, small) => h('label', {}, h('span', {}, t(key)), el, small && h('small', {}, t(small)));
    const lines = (k) => label('field.' + k, area[k], hint[k]);
    const shape = h('fieldset.prj-shapes', {}, h('legend', {}, t('field.shape')), SHAPES.map((x) => h('label', {}, h('input', { type: 'radio', name: 'shape', value: x, checked: x === c.shape }), solid(x), h('span', {}, t('shape.' + x)))));
    const close = () => { busy = false; draw(); scrollTo(0, 0); };
    let sure = false;
    const remove = p && h('button.btn.danger', { type: 'button', onclick: guarded(async () => {
      if (!sure) { sure = true; remove.textContent = t('form.sure'); return; }
      await api({ op: 'remove', name: p.name });
      toast(t('form.removed'));
      busy = false;
      location.hash = HERE;
    }), onblur: () => { sure = false; remove.textContent = t('form.remove'); } }, t('form.remove'));
    body.replaceChildren(h('form.prj-form', { onsubmit: guarded(async () => {
      const card = { title: title.value, about: about.value, next: next.value, shape: shape.querySelector(':checked')?.value ?? 'cube' };
      for (const k of LISTS) card[k] = area[k].value.split('\n');
      const key = p?.name ?? slug(title.value, projects.map((x) => x.name));
      await api({ op: 'set', name: key, card, confirm: true, stamp: fromDraft ? p.stamp : '' });
      toast(t('form.saved'));
      busy = false;
      if (p) { await reload(); scrollTo(0, 0); } else location.hash = `${HERE}/${key}`;
    }) }, h('h1', {}, p ? t('form.edit', { title: p.title }) : t('form.new')), fromDraft && h('p.prj-mute', {}, t('form.draft')),
    h('div.prj-fields', {}, label('field.title', title), label('field.about', about)), shape, label('ui.next.label', next),
    h('div.prj-fields', {}, lines('may'), lines('never'), lines('folders'), lines('exclude')), lines('knowledge'),
    h('div.prj-acts', {}, h('button.btn.primary', { type: 'submit' }, t('form.save')), h('button.btn', { type: 'button', onclick: close }, t('form.cancel')), remove)));
    scrollTo(0, 0);
    title.focus({ preventScroll: true });
  }

  function draw() {
    if (!name) return drawAll();
    const p = projects.find((x) => x.name === name);
    if (p) return drawOne(p);
    body.replaceChildren(h('div.prj-empty', {}, solid('crack'), h('h1', {}, t('ui.gone')), h('a.btn', { href: HERE }, t('ui.back'))));
  }

  await load();
  draw();
  onEvents(() => reload().catch(() => {}));
  return () => { gone = true; };
}
