// Approvals page of the web interface: the queue on the left, one request with its stamps on the right.
const STATES = ['pending', 'approved', 'rejected', 'withdrawn', 'claimed', 'expired'];
const MARKS = { pending: 'working', approved: 'done', claimed: 'done', rejected: 'failed' };

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, onEvents } = ctx;
  let requests = [];
  let open = null;
  let shown = null; // "id:state" of the drawn details
  let seq = 0;
  const mark = (s) => status(MARKS[s] ?? 'idle', t('state.' + s));
  const filter = h('select', { 'aria-label': t('field.state'), onchange: () => load().catch(() => {}) },
    h('option', { value: '' }, t('filter.all')), STATES.map((s) => h('option', { value: s, selected: s === 'pending' }, t('state.' + s))));
  const list = h('div');
  const details = h('div');
  root.replaceChildren(h('div.inline', {}, filter), h('div.grid2', {}, list, details));

  async function load() {
    const mine = ++seq;
    const ask = { op: 'list' };
    if (filter.value) ask.state = filter.value;
    const got = await api(ask);
    const doc = open === null ? null : await api({ op: 'show', id: open }).catch(() => null);
    if (mine !== seq) return;
    requests = got.requests;
    draw(got.pending);
    // A reload never throws away a reason the human is typing.
    const key = doc && `${doc.request.id}:${doc.request.state}`;
    if (key === shown) return;
    shown = key;
    show(doc);
  }

  function draw(pending) {
    list.replaceChildren(panel(`${t('waiting')}: ${pending}`, requests.length === 0 ? h('p.empty', {}, t('empty')) : h('ul.rows', {}, requests.map((r) =>
      h('li', {}, mark(r.state),
        h('button.btn.ghost.grow', { type: 'button', 'aria-current': r.id === open ? 'true' : null, onclick: guarded(async () => { open = r.id; await load(); }) }, r.title),
        h('span.act', {}, r.tier), h('span.act', {}, r.requester), h('span.act', {}, '#' + r.id))))));
  }

  function show(doc) {
    if (!doc) return details.replaceChildren();
    const r = doc.request;
    const reason = h('textarea', { 'aria-label': t('field.reason'), placeholder: t('field.reason') });
    // The digest binds the stamp to the text on this screen.
    const stamp = (op) => guarded(async () => {
      const ask = { op, id: r.id };
      if (op !== 'withdraw') ask.digest = r.digest;
      if (reason.value.trim()) ask.reason = reason.value;
      await api(ask);
      shown = null;
      await load();
    });
    const button = (op, style) => h('button.btn' + style, { type: 'button', onclick: stamp(op) }, t(op));
    const actions = r.state === 'pending' ? [button('approve', '.primary'), button('reject', '.danger')]
      : ['approved', 'expired'].includes(r.state) ? [button('withdraw', '.danger')] : [];
    details.replaceChildren(
      panel(`#${r.id}`, h('div.body', {}, h('div.inline', {}, mark(r.state), h('b', {}, r.title)),
        h('p.small.mute', {}, [r.tier, r.requester, r.subject, when(r.created_at)].filter(Boolean).join(' · ')),
        r.state === 'approved' && r.valid_until && h('p.small.mute', {}, t('valid', { time: when(r.valid_until) })),
        h('pre.out', {}, r.detail),
        actions.length > 0 && h('div.form', {}, reason, h('div.inline', {}, actions)))),
      panel(`${t('stamps')}: ${doc.stamps.length}`, doc.stamps.length === 0 ? h('p.empty', {}, t('stamps.empty')) : h('ul.rows', {}, doc.stamps.map((s) =>
        h('li', {}, h('b', {}, t('verdict.' + s.verdict)), h('span', {}, s.by), h('span.grow.reason', {}, s.reason), h('span.act', {}, when(s.created_at)))))));
  }

  onEvents(() => load().catch(() => {}));
  await load();
  return () => { seq++; };
}
