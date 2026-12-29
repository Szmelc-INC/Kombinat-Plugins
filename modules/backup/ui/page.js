// Backup page: when the last good copy was made, where it is, and a button that makes one now.
const KINDS = ['target', 'space', 'database', 'unreadable', 'damaged', 'internal'];

export default async function mount(root, ctx) {
  const { h, t, api, panel, status, guarded, when, copyBox, toast, onEvents } = ctx;
  let gone = false;
  let seq = 0;
  let timer = 0;
  const checked = new Map(); // name of a copy -> what the last check here said
  const box = h('div.bak');
  root.replaceChildren(box);

  const time = (ts) => when(ts).slice(0, 16);
  const size = (n) => (n < 1048576 ? `${Math.ceil(n / 1024)} KB` : `${(n / 1048576).toFixed(1)} MB`);
  const why = (f) => t('fail.' + (KINDS.includes(f.code) ? f.code : 'internal'));

  async function make() {
    box.querySelector('.bak-state')?.replaceChildren(status('working', t('ui.running')));
    for (const b of box.querySelectorAll('li button')) b.disabled = true;
    try {
      const { done, copy } = await api({ op: 'now' });
      toast(done ? t('ui.made', { files: copy.files, size: size(copy.bytes) }) : t('ui.slow'));
    } finally {
      await load();
    }
  }

  async function check(name) {
    const d = await api({ op: 'check', name });
    checked.set(name, d.good ? { ok: true, text: t('ui.check.good', { files: d.files }) } : { ok: false, text: t('ui.check.bad', { count: d.bad.length }) });
    await load();
  }

  function draw(d) {
    const at = d.last?.at ?? d.known?.at;
    const daily = !d.daily.enabled ? 'ui.daily.off' : !d.daily.worker ? 'ui.daily.noworker' : d.daily.old_settings ? 'ui.daily.old' : 'ui.daily';
    const mark = d.running ? status('working', t('ui.running')) : !d.last ? status('needs', t('ui.none')) : d.daily.late ? status('needs', t('ui.late')) : status('done', t('ui.good'));
    const folder = d.target.windows ?? d.target.dir;
    box.replaceChildren(...[
      panel(t('ui.last'), h('div.body', {},
        h('p.bak-when', {}, at ? time(at) : '–'),
        h('p.bak-state', {}, mark),
        d.target.problem && h('p.bak-bad', { role: 'alert' }, why(d.target.problem), d.known ? ' ' + t('ui.unseen', { at: time(d.known.at) }) : ''),
        d.failed && h('p.bak-bad', { role: 'alert' }, h('b', {}, t('ui.failed', { at: time(d.failed.at) })), ' ', why(d.failed)),
        h('button.btn.primary', { type: 'button', disabled: d.running, onclick: guarded(make) }, t('ui.now')),
        h('p.small.mute', {}, t(daily, { hour: d.daily.hour })),
        d.last?.skipped?.large && h('p.small', {}, t('ui.large', { count: d.last.skipped.large })))),
      panel(t('ui.where'), h('div.body', {}, copyBox(folder),
        d.target.inside && h('div.bak-warn', {}, h('p', {}, t('ui.inside')), h('pre.out', {}, '[target]\ndir = "/mnt/c/Kombinat-Backup"')),
        h('p.small.mute', {}, t('ui.private')))),
      d.copies.length > 0 && panel(`${t('ui.copies')} · ${d.copies.length}`, h('div.body', {}, h('p.small.mute', {}, t('ui.keep', { count: d.keep })),
        h('ul.rows', {}, d.copies.map((c) => {
          const said = checked.get(c.name);
          return h('li', {}, h('time', {}, time(c.at)), h('span.grow', { title: c.name }, t('ui.row', { files: c.files, size: size(c.bytes) })),
            said && h(said.ok ? 'span.small' : 'span.small.bak-bad', {}, said.text),
            h('button.btn.ghost', { type: 'button', disabled: d.running, onclick: guarded(() => check(c.name)) }, t('ui.check')));
        })))),
      panel(t('ui.without'), h('div.body', {}, h('p', {}, t('ui.without.text')), h('p.small.mute', {}, t('ui.restore')))),
    ].filter(Boolean));
  }

  async function load() {
    const mine = ++seq;
    const d = await api({ op: 'status' });
    if (gone || mine !== seq) return;
    draw(d);
    clearTimeout(timer);
    if (d.running) timer = setTimeout(() => load().catch(() => {}), 3000);
  }

  await load();
  onEvents(() => load().catch(() => {}));
  return () => { gone = true; clearTimeout(timer); };
}
