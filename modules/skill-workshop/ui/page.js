// Skill workshop page: the coding agent's skills, drafts and trash on the left, one of them on the right.
// Names, descriptions, texts and titles are data from files and conversations: they only ever become text nodes.
const POLL_MS = 4000;
const SOURCES = ['personal', 'project', 'account'];

export default async function mount(root, ctx) {
  const { h, t, api, status, copyBox, guarded, when, toast, onEvents } = ctx;
  let skills = [];
  let homes = [];
  let warnings = [];
  let drafts = [];
  let trash = [];
  let barred = ''; // why this panel may only look
  let filter = '';
  let open = null; // what the right side shows: a key
  let gen = 0; // a slow answer never lands in a view that was left
  let shown = ''; // the state of the draft on the right

  const search = h('input', { type: 'search', placeholder: t('ui.search'), 'aria-label': t('ui.search'), autocomplete: 'off', oninput: () => drawList() });
  const chips = h('div.skw-chips', { role: 'group', 'aria-label': t('ui.filter') });
  const list = h('div.skw-list');
  const head = h('header.skw-head');
  const body = h('div.skw-body');
  const main = h('div.skw-main');
  const adding = h('div.skw-row', {},
    h('button.btn', { type: 'button', onclick: guarded(() => show('new', newDraft)) }, t('ui.new')),
    h('button.btn', { type: 'button', onclick: guarded(() => show('install', () => installForm(''))) }, t('ui.install')));
  root.replaceChildren(h('div.skw', {}, h('section.skw-side', { 'aria-label': t('title') }, h('div.skw-tools', {}, h('div.skw-row', {}, search), adding, chips), list), main));

  // --- the list

  const words = () => search.value.trim().toLowerCase().split(/\s+/);
  const matches = (...texts) => words().every((w) => texts.join(' ').toLowerCase().includes(w));
  const where = (name) => (homes.length > 1 && name ? t(name.startsWith('windows') ? 'home.windows' : 'home.linux') + (/-\d+$/.exec(name)?.[0].replace('-', ' ') ?? '') : '');

  function item(key, title, about, marks, go) {
    return h('li', { 'aria-current': key === open ? 'true' : null }, h('button.skw-item', { type: 'button', onclick: guarded(go) },
      h('span.skw-title', {}, title), h('span.skw-meta.small.mute', {}, marks), about && h('span.skw-about', {}, about)));
  }

  function drawList() {
    const groups = [
      ['drafts', drafts.filter((d) => matches(d.name ?? '', d.title, d.description ?? '')).map((d) => item('draft:' + d.id, d.name || d.title, d.name ? d.title : d.error,
        [draftMark(d), d.project && h('span', {}, d.project)], () => show('draft:' + d.id, () => draftView(d.id))))],
      ...SOURCES.map((source) => [source, skills.filter((s) => s.source === source && matches(s.name, s.folder, s.description, s.project ?? '')).map((s) => item(s.key, s.name, s.problem || s.description,
        [s.problem && status('failed', t('ui.broken')), s.enabled === false && status('idle', t('ui.off')), h('span', {}, s.project || where(s.home))], () => show(s.key, () => skillView(s.key))))]),
      ['trash', trash.filter((x) => matches(x.name, x.description)).map((x) => item('trash:' + x.id, x.name, x.description,
        [h('span', {}, t('did.' + x.action)), h('span', {}, where(x.home)), h('time', {}, when(x.at).slice(0, 16))], () => show('trash:' + x.id, () => trashView(x))))],
    ];
    const chip = (value, n) => h('button', { type: 'button', 'aria-pressed': String(filter === value), onclick: () => { filter = value; drawList(); } }, t('ui.' + (value || 'all')), h('span', {}, String(n)));
    // The trash is out of the way until it is asked for or searched.
    const seen = groups.filter(([name, items]) => items.length && (filter === name || (!filter && (name !== 'trash' || search.value.trim()))));
    chips.replaceChildren(chip('', groups.slice(0, -1).reduce((n, [, items]) => n + items.length, 0)), ...groups.filter(([name, items]) => items.length || name === filter).map(([name, items]) => chip(name, items.length)));
    list.replaceChildren(...[barred, ...warnings].filter(Boolean).map((w) => h('p.skw-why', {}, w)),
      ...seen.flatMap(([name, items]) => [h('h3', {}, `${t('ui.' + name)} · ${items.length}`), h('ul', {}, items)]), seen.length ? '' : h('p.empty', {}, t('ui.none')));
  }

  const draftMark = (d) => status({ writing: 'working', ready: 'needs', failed: 'failed' }[d.status] ?? 'idle', t('draft.' + d.status));

  async function load() {
    const all = await api({ op: 'list' });
    ({ skills, homes, warnings } = all);
    try {
      [{ trash }, { drafts }] = await Promise.all([api({ op: 'trash' }), api({ op: 'drafts' })]);
      barred = '';
    } catch (err) {
      barred = err.message;
    }
    adding.hidden = Boolean(barred);
    drawList();
  }

  // --- the right side

  async function show(key, view) {
    const mine = ++gen;
    open = key;
    drawList();
    head.replaceChildren();
    body.replaceChildren(h('p.empty', {}, t('ui.loading')));
    main.replaceChildren(head, body);
    try {
      const [title, marks, ...parts] = await view();
      if (mine !== gen) return;
      head.replaceChildren(h('h2', {}, title), h('div.skw-row.small.mute', {}, marks));
      body.replaceChildren(...parts.flat().filter(Boolean));
      body.scrollTop = 0;
    } catch (err) {
      if (mine === gen) body.replaceChildren(h('p.skw-warn', {}, err.message));
    }
  }

  // What cannot be missed by accident asks once more, in place.
  function twice(text, sure, act) {
    let armed = false;
    const b = h('button.btn.danger', { type: 'button', onclick: guarded(async () => {
      if (armed) return act();
      armed = true;
      b.textContent = sure;
      setTimeout(() => { armed = false; b.textContent = text; }, 5000);
    }) }, text);
    return b;
  }
  const button = (text, act, cls = 'btn') => h('button.' + cls, { type: 'button', onclick: guarded(act) }, text);
  const facts = (rows) => h('dl.facts', {}, Object.entries(rows).filter(([, v]) => v).flatMap(([k, v]) => [h('dt', {}, t('fact.' + k)), h('dd', {}, v)]));
  const editor = (text) => h('textarea.skw-text', { value: text, spellcheck: false, 'aria-label': 'SKILL.md' });
  const openSkill = async (key) => { await load(); await show(key, () => skillView(key)); };
  const field = (label, input) => h('label.skw-form.small.mute', {}, label, input);
  const homeChoice = () => h('select', {}, h('option', { value: '' }, t('ui.home.auto')), homes.map((x) => h('option', { value: x.name }, `${where(x.name)} · ${x.path}`)));

  async function skillView(key, edit = false) {
    const { skill: s, text, sha256, files, more_files: more } = await api({ op: 'read', key });
    const marks = [h('span', {}, t('ui.' + s.source)), h('span', {}, s.project || where(s.home)), s.problem && status('failed', t('ui.broken'))];
    if (edit) {
      const area = editor(text);
      return [s.name, marks, area, h('div.skw-acts', {}, button(t('ui.save'), async () => {
        await api({ op: 'edit', key, text: area.value, sha256 });
        toast(t('said.edited'));
        await openSkill(key);
      }, 'btn.primary'), button(t('ui.cancel'), () => show(key, () => skillView(key))))];
    }
    const personal = s.source === 'personal' && !barred;
    return [s.name, marks,
      s.problem && h('p.skw-warn', {}, s.problem),
      s.note && h('p.skw-why', {}, t('ui.note', { note: s.note })),
      s.description && h('p.skw-lead', {}, s.description),
      h('div.skw-acts', {},
        personal && button(t('ui.edit'), () => show(key, () => skillView(key, true))),
        personal && twice(t('ui.remove'), t('ui.remove.sure'), async () => { await api({ op: 'remove', key }); toast(t('said.removed')); await load(); idle(); }),
        s.source === 'account' && !barred && button(t(s.enabled ? 'ui.turnoff' : 'ui.turnon'), async () => { await api({ op: 'switch', key, on: !s.enabled }); toast(t('said.switched')); await openSkill(key); })),
      s.enabled !== false && [h('p.small.mute', {}, t(s.source === 'project' ? 'ui.use.project' : 'ui.use', { dir: s.dir ?? '' })), copyBox(s.command)],
      h('h3', {}, 'SKILL.md'), h('pre.skw-text', {}, text),
      files.length > 0 && [h('h3', {}, t('ui.files', { count: files.length + (more ? '+' : '') })), fileList(files, (path) => api({ op: 'file', key, path }))],
      facts({ path: s.path, changed: s.modified_at && when(s.modified_at) })];
  }

  function fileList(files, read) {
    return h('ul.rows', {}, files.map((f) => {
      const box = h('div');
      return h('li', {}, h('button.btn.ghost.grow', { type: 'button', disabled: f.link || !read || Boolean(barred), onclick: guarded(async () => {
        if (box.firstChild) return box.replaceChildren();
        const got = await read(f.path);
        box.replaceChildren(h('pre.out', {}, got.binary ? t('ui.binary') : got.text), got.cut ? h('p.small.mute', {}, t('ui.cut')) : '');
      }) }, f.path), h('span.act', {}, f.link ? t('ui.link') : t('ui.bytes', { count: f.bytes })), box);
    }));
  }

  async function trashView(x) {
    const exists = skills.some((s) => s.source === 'personal' && s.home === x.home && s.folder === x.folder);
    const put = async (replace) => { const got = await api({ op: 'restore', trash: x.id, replace }); toast(t('said.restored')); await openSkill(got.key); };
    return [x.name, [h('span', {}, t('did.' + x.action)), h('span', {}, where(x.home))],
      x.description && h('p.skw-lead', {}, x.description),
      x.action === 'edited' ? h('p.skw-why', {}, t('ui.restore.text')) : exists && h('p.skw-warn', {}, t('ui.restore.exists')),
      h('div.skw-acts', {}, exists && x.action !== 'edited' ? twice(t('ui.restore.replace'), t('ui.restore.sure'), () => put(true)) : button(t('ui.restore'), () => put(false), 'btn.primary')),
      facts({ path: x.path, changed: when(x.at) })];
  }

  // --- installing from a folder: first a look, then the click

  function installForm(path) {
    const input = h('input', { type: 'text', value: path, autocomplete: 'off', spellcheck: false });
    const side = homeChoice();
    const box = h('div');
    const go = async (from) => {
      input.value = from;
      const got = await api({ op: 'look', path: from, home: side.value });
      const plus = got.skipped?.map((x) => h('p.skw-warn', {}, x)) ?? [];
      box.replaceChildren(...plus, ...(got.single ? candidate(got.skills[0]) : [h('ul.rows', {}, got.skills.map((k) => h('li', {},
        h('button.btn.ghost.grow', { type: 'button', onclick: guarded(() => go(k.path)) }, k.name), h('span.act', {}, k.problem || k.path))))]));
    };
    return [t('ui.install'), [],
      h('p.skw-lead', {}, t('ui.install.help')),
      h('form', { onsubmit: guarded(() => go(input.value)) }, field(t('ui.folder'), input), homes.length > 1 && field(t('ui.home'), side),
        h('div.skw-acts', {}, h('button.btn', { type: 'submit' }, t('ui.look')))), box];
  }

  function candidate(k) {
    if (k.problem) return [h('h3', {}, k.name), h('p.skw-warn', {}, k.problem), h('pre.skw-text', {}, k.text ?? '')];
    const put = async () => {
      const got = await api({ op: 'install', path: k.path, home: k.home, replace: k.exists, sha256: k.sha256 });
      toast(t(got.trash ? 'said.replaced' : 'said.installed'));
      await openSkill(got.key);
    };
    const changes = [...k.added.map((f) => '+ ' + f), ...k.changed.map((f) => '~ ' + f), ...k.removed.map((f) => '- ' + f)];
    return [h('h3', {}, k.name), h('p.skw-lead', {}, k.description), k.note && h('p.skw-why', {}, t('ui.note', { note: k.note })),
      k.exists && [h('p.skw-warn', {}, t('ui.exists', { added: k.added.length, changed: k.changed.length, removed: k.removed.length })), changes.length > 0 && h('pre.out', {}, changes.join('\n'))],
      k.left_out.length > 0 && h('p.skw-why', {}, t('ui.leftout', { files: k.left_out.join(', ') })),
      h('div.skw-acts', {}, k.exists ? twice(t('ui.replace'), t('ui.replace.sure'), put) : button(t('ui.put'), put, 'btn.primary')),
      h('pre.skw-text', {}, k.text),
      k.files.length > 0 && [h('p.skw-why', {}, t('ui.files.warn', { count: k.files.length })), fileList(k.files, null)]].flat().filter(Boolean);
  }

  // --- drafts

  async function newDraft() {
    const [{ sessions }, { agents, default: first }] = await Promise.all([api({ op: 'sessions' }), api({ op: 'agents' })]);
    const find = h('input', { type: 'search', placeholder: t('ui.search.sessions'), 'aria-label': t('ui.search.sessions'), oninput: () => draw() });
    const rows = h('ul.rows');
    const box = h('div');
    const draw = () => rows.replaceChildren(...sessions.filter((s) => find.value.trim().toLowerCase().split(/\s+/).every((w) => `${s.title} ${s.project}`.toLowerCase().includes(w))).slice(0, 40)
      .map((s) => h('li', {}, h('button.btn.ghost.grow', { type: 'button', onclick: guarded(() => pick(s)) }, s.title), h('span.act', {}, s.project), h('time', {}, when(s.since).slice(0, 16)))));
    async function pick(s) {
      const mine = gen;
      const got = await api({ op: 'digest', session: s.id });
      if (mine !== gen) return;
      const able = agents.filter((a) => !a.refused);
      const to = h('select', { onchange: () => say() }, able.map((a) => h('option', { value: a.name, selected: a.name === first }, a.name + (a.model ? ` · ${a.model}` : ''))));
      const goes = h('p.skw-warn', { role: 'status' });
      const chosen = () => able.find((a) => a.name === to.value);
      const say = () => { goes.textContent = able.length ? t('goes.' + chosen().place, { agent: to.value }) : t('goes.nobody'); };
      say();
      rows.replaceChildren();
      find.hidden = true;
      box.replaceChildren(h('h3', {}, s.title), able.length > 0 && field(t('ui.agent'), to), goes, h('div.skw-acts', {},
        able.length > 0 && button(t('ui.send'), async () => {
          const { draft } = await api({ op: 'draft', session: s.id, agent: to.value, place: chosen().place, sha256: got.sha256 });
          await load();
          await show('draft:' + draft.id, () => draftView(draft.id));
        }, 'btn.primary'), button(t('ui.back'), () => { box.replaceChildren(); find.hidden = false; draw(); })),
      h('h3', {}, t('ui.sent', { count: got.bytes })), h('pre.skw-text', {}, got.text));
    }
    draw();
    return [t('ui.new'), [], h('p.skw-lead', {}, t('ui.new.help')), find, box, rows];
  }

  async function draftView(id) {
    const { draft: d, note } = await api({ op: 'show', draft: id });
    shown = d.status;
    const marks = [draftMark(d), h('span', {}, d.project), h('span', {}, d.title)];
    const drop = twice(t('ui.reject'), t('ui.reject.sure'), async () => { await api({ op: 'reject', draft: id }); await load(); idle(); });
    if (d.status === 'writing') return [d.title, marks, h('p.skw-lead', {}, t('ui.writing', { agent: d.agent })), note && h('p.skw-warn', {}, note), h('div.skw-acts', {}, drop), facts({ job: d.job && `${d.job} · ${d.job_state ?? ''}` })];
    const area = editor(d.text ?? '');
    const side = homeChoice();
    return [d.name || d.title, marks,
      d.error && h('p.skw-warn', {}, !d.limit ? d.error : d.limit_until ? t('ui.limit', { agent: d.agent, time: when(d.limit_until).slice(0, 16) }) : t('ui.limit.later', { agent: d.agent })),
      d.text && [h('p.skw-lead', {}, t('ui.draft.help')), area, homes.length > 1 && field(t('ui.home'), side)],
      h('div.skw-acts', {}, d.text && button(t('ui.draft.save'), async () => {
        const got = await api({ op: 'save', draft: id, text: area.value, home: side.value });
        toast(t('said.installed'));
        await openSkill(got.key);
      }, 'btn.primary'), drop)];
  }

  function idle() {
    gen++;
    open = null;
    main.replaceChildren(h('p.empty', {}, t('ui.choose')));
    drawList();
  }

  // An open draft that was being written shows its text as soon as it is there.
  async function renew() {
    const d = drafts.find((x) => 'draft:' + x.id === open);
    if (d && shown === 'writing' && d.status !== shown) await show(open, () => draftView(d.id));
  }

  // Looking at the drafts is what collects finished ones.
  async function follow() {
    if (document.hidden || !drafts.some((d) => d.status === 'writing')) return;
    ({ drafts } = await api({ op: 'drafts' }));
    drawList();
    await renew();
  }

  idle();
  await load();
  onEvents(() => load().then(renew).catch(() => {}));
  const timer = setInterval(() => follow().catch(() => {}), POLL_MS);
  return () => { gen++; clearInterval(timer); };
}
