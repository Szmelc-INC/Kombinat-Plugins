// Workshop page of the web interface: plugins of the repository, own drafts with an editor, contributions.
// Everything from a plugin is shown as text; installing, removing and contributing ask twice.
const VIEWS = ['plugins', 'drafts', 'contributions'];
const MARKS = { update: 'needs', modified: 'risk', broken: 'failed', installed: 'done', own: 'done', bundled: 'done' };
const PR_MARKS = { open: 'working', merged: 'done', closed: 'idle' };

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, toast } = ctx;
  let view = 'plugins';
  let seq = 0; // a newer load makes an older answer stale
  let dirty = false; // unsaved typing in the editor
  const list = h('div');
  const details = h('div.workshop-edit');
  const tabs = h('div.inline');
  root.replaceChildren(tabs, h('div.grid2', {}, list, details));

  // leave refuses to drop unsaved typing.
  function leave() {
    if (dirty) throw new Error(t('unsaved'));
  }
  const button = (key, fn, style = '') => h('button.btn' + style, { type: 'button', onclick: guarded(fn) }, t(key));
  // twice: the first click arms the button for four seconds, the second one acts.
  function twice(key, fn, style = '.danger') {
    let armed = 0;
    const b = button(key, async (e) => {
      if (Date.now() > armed) {
        armed = Date.now() + 4000;
        b.textContent = t('sure');
        setTimeout(() => { b.textContent = t(key); }, 4000);
        return;
      }
      armed = 0;
      await fn(e);
    }, style);
    return b;
  }
  const pick = (label, current, fn) => h('button.btn.ghost.grow', { type: 'button', 'aria-current': current ? 'true' : null, onclick: guarded(fn) }, label);

  function drawTabs() {
    tabs.replaceChildren(...VIEWS.map((v) => h('button.btn', { type: 'button', 'aria-pressed': v === view ? 'true' : 'false', disabled: v === view,
      onclick: guarded(async () => { leave(); view = v; details.replaceChildren(); await load(); }) }, t('view.' + v))));
  }

  async function load() {
    drawTabs();
    const mine = ++seq;
    const fresh = () => mine === seq;
    if (view === 'plugins') await plugins(fresh);
    else if (view === 'drafts') await drafts(fresh);
    else await contributions(fresh);
  }

  // --- plugins

  let query = '';
  let open = null;

  async function plugins(fresh, refresh = false) {
    const got = await api(refresh ? { op: 'catalog', refresh: true } : { op: 'catalog' });
    if (!fresh()) return;
    const rows = h('div');
    const draw = () => {
      const q = query.trim().toLowerCase();
      const found = got.plugins.filter((p) => !q || `${p.name} ${p.title} ${p.description}`.toLowerCase().includes(q));
      rows.replaceChildren(found.length === 0 ? h('p.empty', {}, t('empty')) : h('ul.rows', {}, found.map((p) => {
        const s = p.problem ? 'broken' : p.state;
        return h('li', {}, status(MARKS[s] ?? 'idle', t('state.' + s)),
          pick(p.title, p.name === open, async () => { open = p.name; draw(); await plugin(p.name); }),
          h('span.act', {}, p.copy && p.copy !== 'same' ? `${p.version} · ${t('copy.' + p.copy)}` : p.version));
      })));
    };
    const search = h('input.grow', { type: 'search', value: query, placeholder: t('search'), 'aria-label': t('search'), oninput: () => { query = search.value; draw(); } });
    list.replaceChildren(
      h('div.inline', {}, search, button('refresh', async () => { const mine = ++seq; await plugins(() => mine === seq, true); })),
      panel(`${got.repo}: ${got.plugins.length}`, rows),
      h('p.small.mute', {}, t('fetched', { time: when(got.refreshed_at) })));
    draw();
  }

  async function plugin(name) {
    const mine = ++seq;
    const p = (await api({ op: 'show', name })).plugin;
    if (mine !== seq) return;
    const act = (op, extra = {}) => async () => {
      await api({ op, name, ...extra });
      toast(t('done'));
      await load();
      await plugin(name).catch(() => details.replaceChildren());
    };
    const actions = [];
    if (p.state === 'available') actions.push(twice('install', act('install'), '.primary'));
    if (p.state === 'update') actions.push(twice('update', act('update'), '.primary'));
    if (['installed', 'update', 'own'].includes(p.state)) actions.push(twice('remove', act('remove')));
    if (p.state !== 'available') {
      actions.push(button('export', async () => {
        const r = await api({ op: 'export', name });
        toast(t('exported', { file: r.file }));
      }));
    }
    // A module that came with Kombinat is canonical here; sync sends it when the copy lags.
    if (['behind', 'missing'].includes(p.copy)) {
      actions.push(twice('sync', async () => {
        const r = await api({ op: 'sync', name });
        toast(t('contributed', { number: r.number }));
        await load();
        await plugin(name).catch(() => details.replaceChildren());
      }, '.primary'));
    }
    if (!p.draft) {
      actions.push(button('fork', async () => {
        await api({ op: 'fork', name });
        view = 'drafts';
        await load();
        await draft(name);
      }));
    }
    details.replaceChildren(
      panel(p.title, h('div.body', {},
        h('div.inline', {}, status(MARKS[p.state] ?? 'idle', t('state.' + p.state)), h('b', {}, `${p.name} ${p.version}`)),
        h('p', {}, p.description),
        p.depends.length > 0 && h('p.small.mute', {}, t('depends', { names: p.depends.join(', ') })),
        p.copy && h('p.small.mute', {}, t('copy', { version: p.repo_version || '-', state: t('copy.' + p.copy) })),
        h('div.inline', {}, actions))),
      panel(t('doc'), h('pre.out', {}, p.doc)),
      panel(`${t('files')}: ${p.files.length}`, h('pre.out', {}, p.files.map((f) => `${f.path}  ${f.size}`).join('\n'))));
  }

  // --- drafts

  let draftName = null;

  async function drafts(fresh) {
    const got = (await api({ op: 'drafts' })).drafts;
    if (!fresh()) return;
    const field = (key, required = true) => h('input', { type: 'text', required, placeholder: t('field.' + key), 'aria-label': t('field.' + key), autocomplete: 'off', maxLength: 500 });
    const f = { name: field('name'), title: field('title'), description: field('description'), title_pl: field('title_pl', false), description_pl: field('description_pl', false) };
    const lang = h('select', { 'aria-label': t('field.lang') }, ['shell', 'php'].map((v) => h('option', { value: v }, v)));
    list.replaceChildren(
      panel(`${t('view.drafts')}: ${got.length}`, got.length === 0 ? h('p.empty', {}, t('empty')) : h('ul.rows', {}, got.map((d) =>
        h('li', {}, pick(d.title, d.name === draftName, async () => { leave(); await draft(d.name); }), h('span.act', {}, d.name), h('span.act', {}, d.version))))),
      panel(t('create'), h('form.form.body', { onsubmit: guarded(async () => {
        leave();
        const ask = { op: 'create', lang: lang.value };
        for (const [k, el] of Object.entries(f)) if (el.value.trim()) ask[k] = el.value.trim();
        await api(ask);
        await load();
        await draft(ask.name);
      }) }, Object.values(f), lang, h('button.btn.primary', { type: 'submit' }, t('create')))));
  }

  async function draft(name, path = 'module.json') {
    const mine = ++seq;
    const got = await api({ op: 'files', name });
    if (mine !== seq) return;
    draftName = name;
    dirty = false;
    const report = h('div');
    const say = (...lines) => report.replaceChildren(h('pre.out', {}, lines.join('\n')));
    const editor = h('div');
    const add = h('input.grow', { type: 'text', required: true, maxLength: 200, placeholder: t('field.path'), 'aria-label': t('field.path'), autocomplete: 'off' });
    const body = h('textarea', { 'aria-label': t('field.body'), placeholder: t('field.body') });

    async function edit(file) {
      const now = ++seq;
      const doc = await api({ op: 'read', name, path: file });
      if (now !== seq) return;
      let id = doc.id;
      const area = h('textarea.code', { 'aria-label': t('field.content'), value: doc.content, spellcheck: false, oninput: () => { dirty = true; } });
      editor.replaceChildren(panel(file, h('div.body', {}, area, h('div.inline', {},
        button('save', async () => {
          const sent = area.value;
          id = (await api({ op: 'write', name, path: file, content: sent, id })).id;
          if (area.value === sent) dirty = false;
          toast(t('saved'));
        }, '.primary'),
        twice('unlink', async () => { await api({ op: 'unlink', name, path: file }); await draft(name); })))));
    }

    details.replaceChildren(
      panel(`${name} ${got.draft.version}`, h('div.body', {}, h('div.inline', {},
        button('check', async () => {
          const c = await api({ op: 'check', name });
          say(...(c.valid ? [t('valid')] : c.problems), ...c.publish_problems.map((text) => t('publish', { text })));
        }),
        button('diff', async () => { const d = await api({ op: 'diff', name }); say(d.files.length ? d.diff : t('same')); }),
        got.draft.commit && button('rebase', async () => {
          leave();
          const r = await api({ op: 'rebase', name });
          toast(t('rebased', { changed: r.changed.length, conflicts: r.conflicts.join(', ') || '0' }));
          await draft(name, path);
        }),
        twice('apply', async () => { leave(); await api({ op: 'apply', name }); toast(t('done')); }, ''),
        twice('discard', async () => {
          await api({ op: 'discard', name });
          dirty = false;
          draftName = null;
          details.replaceChildren();
          await load();
        })),
      body,
      h('div.inline', {}, twice('contribute', async () => {
        leave();
        const ask = { op: 'contribute', name };
        if (body.value.trim()) ask.body = body.value;
        const r = await api(ask);
        say(t('contributed', { number: r.number }), r.url);
      }, '.primary')),
      report)),
      panel(`${t('files')}: ${got.files.length}`, h('div.body', {}, h('ul.rows', {}, got.files.map((f) => h('li', {},
        f.text ? pick(f.path, false, async () => { leave(); await edit(f.path); }) : h('span.grow', {}, f.path), h('span.act', {}, String(f.size))))),
      h('form.inline', { onsubmit: guarded(async () => {
        leave();
        const file = add.value.trim();
        await api({ op: 'write', name, path: file, content: '', id: '' });
        await draft(name, file);
      }) }, add, h('button.btn', { type: 'submit' }, t('add'))))),
      editor);
    if (got.files.some((f) => f.path === path && f.text)) await edit(path);
  }

  // --- contributions

  async function contributions(fresh) {
    list.replaceChildren();
    const got = (await api({ op: 'contributions' })).contributions;
    if (!fresh()) return;
    list.replaceChildren(panel(`${t('view.contributions')}: ${got.length}`, got.length === 0 ? h('p.empty', {}, t('empty')) : h('ul.rows', {}, got.map((p) =>
      h('li', {}, status(PR_MARKS[p.state] ?? 'idle', t('pr.' + p.state)),
        h('a.grow', { href: p.url.startsWith('https://github.com/') ? p.url : null, target: '_blank', rel: 'noopener noreferrer' }, p.title),
        h('span.act', {}, '#' + p.number))))));
  }

  await load();
  return () => { seq++; };
}
