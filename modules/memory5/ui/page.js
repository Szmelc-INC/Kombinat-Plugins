// Memory 5 page of the web interface: search, journal, memories and the index.
export default async function mount(root, ctx) {
  const { h, t, api, panel, guarded, when, toast, refresh } = ctx;
  let seq = 0;
  const q = h('input.grow', { type: 'search', id: 'filter', required: true, placeholder: t('ui.search'), 'aria-label': t('ui.search') });
  const source = h('select', { 'aria-label': t('ui.source') }, ['', 'file', 'journal', 'memory'].map((s) => h('option', { value: s }, s === '' ? t('ui.source.all') : t('ui.source.' + s))));
  const results = h('div');
  const side = h('div');
  root.replaceChildren(
    h('form.inline', { onsubmit: guarded(async () => {
      const req = { action: 'query', q: q.value };
      if (source.value) req.source = source.value;
      draw(await api(req));
    }) }, q, source, h('button.btn.primary', { type: 'submit' }, t('ui.find'))),
    h('div.grid2', {}, results, side));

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

  await load();
  return () => { seq++; };
}
