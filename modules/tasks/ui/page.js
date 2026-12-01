// Tasks page of the web interface: list and filter on the left, one task on the right.
const STATUSES = ['idea', 'planned', 'queued', 'running', 'done', 'failed', 'dropped'];
const MARKS = { running: 'working', done: 'done', failed: 'failed' };

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, onEvents } = ctx;
  let tasks = [];
  let open = null;
  let seq = 0;
  let dirty = false; // unsaved typing in the details
  let shownID = null;
  const mark = (s) => status(MARKS[s] ?? 'idle', t('status.' + s));
  const options = (selected, first) => [first && h('option', { value: '' }, first),
    ...STATUSES.map((s) => h('option', { value: s, selected: s === selected }, t('status.' + s)))];

  const title = h('input.grow', { type: 'text', required: true, maxLength: 200, placeholder: t('field.title'), 'aria-label': t('field.title'), autocomplete: 'off' });
  const filter = h('select', { 'aria-label': t('field.status'), onchange: () => draw() }, options('', t('filter.all')));
  const list = h('div');
  const details = h('div', { oninput: () => { dirty = true; } });
  root.replaceChildren(
    h('form.inline', { onsubmit: guarded(async () => {
      const made = await api({ op: 'add', title: title.value.trim() });
      title.value = '';
      open = made.task?.id ?? open;
      await load();
    }) }, title, h('button.btn.primary', { type: 'submit' }, t('add')), filter),
    h('div.grid2', {}, list, details));

  async function load() {
    const mine = ++seq;
    const got = (await api({ op: 'list' })).tasks;
    const shown = open === null ? null : await api({ op: 'show', id: open }).catch(() => null);
    if (mine !== seq) return;
    tasks = got;
    // A reload never throws away what the human is typing.
    if (dirty && shownID === open && shown) return draw();
    if (!shown) open = null;
    draw();
    show(shown);
  }

  function draw() {
    const rows = tasks.filter((x) => !filter.value || x.status === filter.value);
    list.replaceChildren(panel(`${t('title')}: ${rows.length}`, rows.length === 0 ? h('p.empty', {}, t('empty')) : h('ul.rows', {}, rows.map((x) =>
      h('li', {}, mark(x.status),
        h('button.btn.ghost.grow', { type: 'button', 'aria-current': x.id === open ? 'true' : null, onclick: guarded(async () => { open = x.id; await load(); }) }, x.title),
        x.owner && h('span.act', {}, x.owner), x.comments > 0 && h('span.act', {}, `${t('comments')}: ${x.comments}`), h('span.act', {}, '#' + x.id))))));
  }

  function show(doc) {
    dirty = false;
    shownID = doc?.task.id ?? null;
    if (!doc) return details.replaceChildren();
    const { task, children, comments } = doc;
    const f = {
      title: h('input', { type: 'text', value: task.title, required: true, maxLength: 200 }),
      status: h('select', {}, options(task.status)),
      priority: h('input', { type: 'number', step: 1, value: String(task.priority) }),
      owner: h('input', { type: 'text', value: task.owner ?? '', autocomplete: 'off' }),
    };
    const save = guarded(async () => {
      const change = { op: 'update', id: task.id };
      if (f.title.value !== task.title) change.title = f.title.value;
      if (f.status.value !== task.status) change.status = f.status.value;
      if (Number(f.priority.value) !== task.priority) change.priority = Number(f.priority.value);
      if (f.owner.value !== (task.owner ?? '')) change.owner = f.owner.value;
      if (Object.keys(change).length > 2) await api(change);
      dirty = false;
      await load();
    });
    // Deleting asks once: the first click arms the button.
    let armed = false;
    const del = h('button.btn.danger', { type: 'button', onclick: guarded(async (e) => {
      if (!armed) {
        armed = true;
        del.textContent = t('delete.sure');
        return;
      }
      await api({ op: 'delete', id: task.id });
      open = null;
      await load();
    }) }, t('delete'));
    const body = task.body && Object.keys(task.body).length > 0 ? h('pre.out', {}, JSON.stringify(task.body, null, 2)) : '';
    details.replaceChildren(
      panel(`#${task.id}`, h('div.body', {}, h('form.form', { onsubmit: save },
        ...Object.entries(f).map(([k, el]) => h('label', {}, t('field.' + k), el)),
        h('div.inline', {}, h('button.btn', { type: 'submit' }, t('save')), del)), body,
      h('p.small.mute', {}, when(task.updated_at)))),
      children.length ? panel(t('children'), h('ul.rows', {}, children.map((c) => h('li', {}, mark(c.status),
        h('button.btn.ghost.grow', { type: 'button', onclick: guarded(async () => { open = c.id; await load(); }) }, c.title))))) : '',
      panel(`${t('comments')}: ${count(comments)}`, h('div.body', {}, comments.map((c) => thread(task.id, c)), form(task.id, null))));
  }

  const count = (cs) => cs.reduce((n, c) => n + 1 + count(c.replies), 0);

  function thread(task, c) {
    const slot = h('div');
    return h('div.well', {}, h('div.inline.small.mute', {}, h('b', {}, c.author), when(c.created_at),
      h('button.btn.ghost', { type: 'button', onclick: () => slot.replaceChildren(form(task, c.id)) }, t('reply'))),
    h('div.prose', {}, c.text), slot, c.replies.map((r) => thread(task, r)));
  }

  function form(task, replyTo) {
    const text = h('textarea', { required: true, 'aria-label': t('comment') });
    return h('form.form', { onsubmit: guarded(async () => {
      const req = { op: 'comment.add', task, text: text.value };
      if (replyTo !== null) req.reply_to = replyTo;
      await api(req);
      dirty = false;
      await load();
    }) }, text, h('div', {}, h('button.btn', { type: 'submit' }, t('comment'))));
  }

  onEvents(() => load().catch(() => {}));
  await load();
  return () => { seq++; };
}
