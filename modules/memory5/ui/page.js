// Memory 5 page of the web interface: search, journal, memories and the index.
export default async function mount(root, ctx) {
  const { h, t, api, panel, guarded, when, toast, refresh } = ctx;
  let seq = 0;
  const q = h('input.grow', { type: 'search', id: 'filter', required: true, placeholder: t('ui.search'), 'aria-label': t('ui.search') });
  const source = h('select', { 'aria-label': t('ui.source') }, ['', 'file', 'url', 'journal', 'memory'].map((s) => h('option', { value: s }, s === '' ? t('ui.source.all') : t('ui.source.' + s))));
  const results = h('div');
  const side = h('div');
  const sources = h('div');
  root.replaceChildren(
    h('form.inline', { onsubmit: guarded(async () => {
      const req = { action: 'query', q: q.value };
      if (source.value) req.source = source.value;
      draw(await api(req));
    }) }, q, source, h('button.btn.primary', { type: 'submit' }, t('ui.find'))),
    h('div.grid2', {}, results, side), sources);

  function draw(found) {
    results.replaceChildren(panel(`${t('ui.results')}: ${found.results.length}`, found.results.length === 0
      ? h('p.empty', {}, t('ui.nothing'))
      : h('div.body', {}, h('p.small.mute', {}, t('ui.quoted')), found.results.map((r) => h('article', {},
        h('div.small.mute.mono', {}, `${t('ui.source.' + r.source)} · ${r.ref}`),
        r.heading && h('b', {}, r.heading),
        h('pre.out', {}, r.text))))));
  }

  const write = (action, label) => {
    const text = h('textarea', { required: true, 'aria-label': label });
    return h('form.form', { onsubmit: guarded(async () => {
      await api({ action, text: text.value });
      await load();
    }) }, text, h('div', {}, h('button.btn', { type: 'submit' }, label)));
  };

  async function load() {
    const mine = ++seq;
    const [st, mem, jour] = await Promise.all([api({ action: 'status' }), api({ action: 'memory.list', limit: 20 }), api({ action: 'journal.list', limit: 10 })]);
    if (mine !== seq) return;
    const row = (k, v) => [h('dt', {}, k), h('dd', {}, String(v))];
    side.replaceChildren(
      panel(t('ui.index'), h('div.body', {}, h('dl.facts', {},
        row(t('ui.source.file'), st.docs.file), row(t('ui.chunks'), st.chunks),
        row(t('ui.vectors'), st.vectors.enabled ? `${st.vectors.stored} (${st.vectors.model})` : t('ui.off')),
        row(t('ui.indexed'), st.last_index_at ? `${when(st.last_index_at)} ${st.last_index_status ?? ''}` : '–')),
      h('button.btn', { type: 'button', onclick: guarded(async () => {
        const done = await api({ action: 'index' });
        toast(`${t('ui.index')}: ${done.status ?? 'ok'}`);
        await load();
        await refresh();
      }) }, t('ui.reindex')))),
      panel(`${t('ui.journal')}: ${st.journal_entries}`, h('div.body', {}, write('journal.add', t('ui.journal.add')),
        h('ul.rows', {}, jour.entries.map((e) => h('li', {}, h('time', {}, when(e.created_at)), h('span.grow', {}, e.text)))))),
      panel(`${t('ui.memories')}: ${st.memories}`, h('div.body', {}, write('memory.add', t('ui.memory.add')),
        h('ul.rows', {}, mem.memories.map((m) => h('li', {}, h('span.grow', {}, m.text), forget(m.id)))))));
  }

  // Sources: what the index covers. Only the human edits them; every field maps to a `source` CLI flag.
  const list = (v) => (v ?? '').split(',').map((p) => p.trim()).filter((p) => p !== '');
  function sourceForm(src) {
    const f = {
      id: h('input', { required: true, pattern: '[a-z0-9][a-z0-9-]{0,47}', value: src?.id ?? '', readOnly: !!src, 'aria-label': t('ui.src.id') }),
      target: h('input.grow', { required: true, value: src?.target ?? '', placeholder: '~/Projects*/ · ~/notes/plan.md · https://szmelc.com · sernik', 'aria-label': t('ui.src.target') }),
      about: h('input.grow', { value: src?.about ?? '', placeholder: t('ui.src.about'), 'aria-label': t('ui.src.about') }),
      preset: h('select', { 'aria-label': t('ui.src.preset') }, ['', 'docs', 'text', 'code'].map((p) => h('option', { value: p, selected: (src?.rules?.preset ?? '') === p }, p || t('ui.src.default')))),
      mode: h('select', { 'aria-label': t('ui.src.mode') }, ['', 'auto', 'projects', 'folder'].map((p) => h('option', { value: p, selected: (src?.rules?.mode ?? '') === p }, p || t('ui.src.default')))),
      every: h('input', { value: src?.rules?.every ?? '', placeholder: '1d', size: 5, 'aria-label': t('ui.src.every') }),
      include: h('input.grow', { value: (src?.rules?.include ?? []).join(', '), placeholder: t('ui.src.include'), 'aria-label': t('ui.src.include') }),
      exclude: h('input.grow', { value: (src?.rules?.exclude ?? []).join(', '), placeholder: t('ui.src.exclude'), 'aria-label': t('ui.src.exclude') }),
      depth: h('input', { type: 'number', min: 0, max: 20, value: src?.rules?.max_depth ?? '', placeholder: t('ui.src.depth'), 'aria-label': t('ui.src.depth') }),
      follow: h('input', { type: 'number', min: 0, max: 3, value: src?.rules?.follow ?? '', placeholder: t('ui.src.follow'), 'aria-label': t('ui.src.follow') }),
    };
    return h('form.form', { onsubmit: guarded(async () => {
      const num = (v) => (v === '' ? null : Number(v));
      const rules = { preset: f.preset.value || null, mode: f.mode.value || null, every: f.every.value || null,
        include: list(f.include.value).length ? list(f.include.value) : null, exclude: list(f.exclude.value).length ? list(f.exclude.value) : null,
        max_depth: num(f.depth.value), follow: num(f.follow.value) };
      await api({ action: src ? 'source.edit' : 'source.add', id: f.id.value, target: f.target.value, about: f.about.value, rules });
      toast(`${t('ui.src.saved')}: ${f.id.value}`);
      await loadSources();
    }) }, h('div.inline', {}, f.id, f.target), f.about, h('div.inline', {}, f.preset, f.mode, f.every, f.depth, f.follow),
      f.include, f.exclude, h('div', {}, h('button.btn.primary', { type: 'submit' }, src ? t('ui.src.save') : t('ui.src.add'))));
  }

  function sourceRow(src) {
    const editable = src.origin === 'editor';
    const detail = h('div');
    const act = (label, fn, cls = '') => h(`button.btn${cls}`, { type: 'button', onclick: guarded(fn) }, label);
    let armed = false;
    const remove = act(t('ui.src.remove'), async () => {
      if (!armed) { armed = true; remove.textContent = t('ui.forget.sure'); return; }
      const r = await api({ action: 'source.remove', id: src.id });
      toast(`${src.id}: −${r.removed_docs}`);
      await loadSources();
    }, '.danger');
    return h('article', {},
      h('div.inline', {}, h('b', {}, src.id), h('span.small.mute.mono', {}, `${src.origin} · ${src.kind} · ${src.every ?? '–'} · ${src.docs} ${t('ui.src.docs')} · ${src.status}${src.next_due_at ? ' · ' + when(src.next_due_at) : ''}`)),
      h('div.mono.small', {}, src.target),
      src.about && h('p.small', {}, src.about),
      src.note && h('p.small.mute', {}, src.note),
      editable && h('div.inline', {},
        act(src.enabled ? t('ui.src.off') : t('ui.src.on'), async () => { await api({ action: 'source.edit', id: src.id, enabled: !src.enabled }); await loadSources(); }),
        act(t('ui.src.rescan'), async () => { await api({ action: 'source.rescan', id: src.id }); toast(`${src.id}: ${t('ui.src.due')}`); await loadSources(); }),
        act(t('ui.src.test'), async () => {
          const r = await api({ action: 'source.test', id: src.id });
          detail.replaceChildren(h('pre.out', {}, `${r.units} units (${r.unchanged_units} unchanged), ${r.files} files, ${(r.bytes / 1048576).toFixed(1)} MiB, ~${r.est_chunks} chunks\n${r.sample.join('\n')}${r.notes.length ? '\n' + r.notes.join('\n') : ''}`));
        }),
        act(t('ui.src.edit'), async () => { detail.replaceChildren(sourceForm(src)); }),
        remove),
      detail);
  }

  async function loadSources() {
    const r = await api({ action: 'source.list' });
    sources.replaceChildren(panel(`${t('ui.src.title')}: ${r.sources.length}`, h('div.body', {},
      h('p.small.mute', {}, t('ui.src.hint')),
      h('div', {}, r.sources.map(sourceRow)),
      h('details', {}, h('summary', {}, t('ui.src.new')), sourceForm(null)))));
  }

  // Forgetting asks once: the first click arms the button.
  function forget(id) {
    let armed = false;
    const btn = h('button.btn.danger', { type: 'button', onclick: guarded(async () => {
      if (!armed) {
        armed = true;
        btn.textContent = t('ui.forget.sure');
        return;
      }
      await api({ action: 'memory.delete', id });
      await load();
    }) }, t('ui.forget'));
    return btn;
  }

  await Promise.all([load(), loadSources()]);
  return () => { seq++; };
}
