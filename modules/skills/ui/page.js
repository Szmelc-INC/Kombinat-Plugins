// Skills page: the registry on the left, one skill with its exact text on the right.
// Names, descriptions and texts are data from files: they only ever become text nodes.
const MARKS = { running: 'working', ready: 'done', stopped: 'idle', disabled: 'idle', invalid: 'failed', unknown: 'idle' };
const OFF = ['stopped', 'disabled', 'invalid'];

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, copyBox } = ctx;
  let skills = [];
  let sources = [];
  let unknown = '';
  let open = null;
  let filter = 'all';
  let gen = 0; // a slow answer never lands in a view that was left

  const filters = { all: () => true, usable: (s) => s.valid && !OFF.includes(s.status), off: (s) => OFF.includes(s.status), problems: (s) => s.problems.length > 0 };
  const search = h('input.grow', { type: 'search', placeholder: t('ui.search'), 'aria-label': t('ui.search'), autocomplete: 'off', oninput: () => drawList() });
  const chips = h('div.skl-chips', { role: 'group', 'aria-label': t('ui.filter') });
  const list = h('div.skl-list');
  const main = h('div.skl-main');
  const again = h('button.btn', { type: 'button', onclick: guarded(async () => { await load(); if (open) await choose(open.key); }) }, t('ui.reload'));
  root.replaceChildren(h('div.skl', {}, h('section.skl-side', { 'aria-label': t('title') }, h('div.skl-tools', {}, h('div.skl-row', {}, search, again), chips), list), main));

  const mark = (s) => (s.valid ? status(MARKS[s.status] ?? 'idle', t('status.' + s.status)) : status('failed', t('status.broken')));
  const matches = (s) => search.value.trim().toLowerCase().split(/\s+/).every((w) => `${s.key} ${s.name} ${s.description}`.toLowerCase().includes(w));

  function item(s) {
    return h('li', { 'aria-current': s.key === open?.key ? 'true' : null },
      h('button.skl-item', { type: 'button', onclick: guarded(() => choose(s.key)) },
        h('span.skl-title', {}, s.name),
        h('span.skl-meta', {}, mark(s), s.valid && s.problems.length > 0 && status('risk', t('ui.count', { count: s.problems.length }))),
        s.description && h('span.skl-about', {}, s.description)));
  }

  function drawList() {
    chips.replaceChildren(...Object.entries(filters).map(([name, is]) => [name, skills.filter(is).length]).filter(([name, n]) => n > 0 || name === filter || name === 'all')
      .map(([name, n]) => h('button', { type: 'button', 'aria-pressed': String(filter === name), onclick: () => { filter = name; drawList(); } }, t('filter.' + name), h('span', {}, String(n)))));
    const shown = skills.filter(filters[filter]).filter(matches);
    list.replaceChildren(...sources.flatMap((src) => {
      const mine = shown.filter((s) => s.source === src.name);
      if (mine.length === 0 && !src.problem) return [];
      return [h('h3', { title: src.path }, `${src.name === 'module' ? t('ui.modules') : src.name} · ${mine.length}`),
        src.problem && h('p.skl-why', {}, src.problem), h('ul', {}, mine.map(item))].filter(Boolean);
    }), shown.length === 0 ? h('p.empty', {}, t('ui.none')) : '');
  }

  async function load() {
    const all = [];
    let from = 0;
    let page;
    do {
      page = await api({ op: 'list', from });
      all.push(...page.skills);
      from = page.next ?? 0;
    } while (from > 0);
    skills = all;
    sources = page.sources;
    unknown = page.unknown ?? '';
    drawList();
  }

  async function choose(key) {
    const mine = ++gen;
    const s = skills.find((x) => x.key === key);
    if (!s) {
      open = null;
      drawList();
      return main.replaceChildren(h('p.empty', {}, t('ui.gone')));
    }
    open = s;
    drawList();
    const body = h('div.skl-body', {}, h('p.empty', {}, t('ui.loading')));
    main.replaceChildren(h('header.skl-head', {}, h('h2', {}, s.name), h('div.skl-row', {}, mark(s), h('span.small.mute', {}, s.key))), body);
    // A file the registry refused has no checksum, and its problem already says why.
    let text = '';
    if (s.sha256) try {
      const got = await api({ op: 'read', key });
      text = got.text === undefined ? h('p.empty', {}, t('ui.binary')) : h('pre.skl-text', { tabIndex: 0 }, got.text);
    } catch (err) {
      text = h('p.empty', {}, err.message);
    }
    if (mine !== gen) return;
    const facts = { path: s.path, size: s.sha256 && t('ui.bytes', { count: s.bytes }), changed: s.modified_at && when(s.modified_at), sha256: s.sha256 };
    body.replaceChildren(...[
      s.description && h('p.skl-lead', {}, s.description),
      OFF.includes(s.status) && h('p.skl-why', {}, t('ui.off')),
      s.status === 'unknown' && h('p.skl-why', {}, t('ui.unknown'), ' ', unknown),
      s.problems.length > 0 && h('ul.skl-problems', {}, s.problems.map((p) => h('li', {}, p.line ? t('ui.line', { line: p.line }) + ' ' : '', p.message))),
      text,
      panel(t('ui.facts'), h('div.body', {}, h('dl.facts', {}, Object.entries(facts).filter(([, v]) => v).flatMap(([k, v]) => [h('dt', {}, t('fact.' + k)), h('dd', {}, String(v))])),
        s.sha256 && [h('p.small.mute', {}, t('ui.command')), copyBox(`kombinat module run skills -- read ${quote(s.key)}`)])),
    ].filter(Boolean));
  }

  // A folder's name may hold anything a shell would act on.
  const quote = (s) => (/^[\w.:-]+$/.test(s) ? s : `'${s.replaceAll("'", "'\\''")}'`);

  main.replaceChildren(h('p.empty', {}, t('ui.choose')));
  await load();
  return () => { gen++; };
}
