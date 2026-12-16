// Control page of the web interface: services, update from git, processes, debug.
// Everything from the system is shown as text; buttons that stop or change something ask twice.
const POLL_MS = 2000;

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, toast } = ctx;
  let gone = false;
  let timer = 0;
  let allow = {};
  let units = [];
  const boxes = { units: h('div'), update: h('div'), debug: h('div'), procs: h('div') };
  root.replaceChildren(h('div.control', {}, boxes.units, h('div.grid2', {}, boxes.update, boxes.debug), boxes.procs));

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
  const mib = (n) => `${(n / 1048576).toFixed(1)} MiB`;
  const age = (s) => (s < 60 ? `${s} s` : s < 3600 ? `${Math.floor(s / 60)} min` : s < 86400 ? `${Math.floor(s / 3600)} h` : `${Math.floor(s / 86400)} d`);
  const wait = (ms) => new Promise((done) => setTimeout(done, ms));
  const table = (keys, rows) => h('div.table-wrap', {}, h('table', {}, h('thead', {}, h('tr', {}, keys.map((k) => h('th', { scope: 'col' }, k ? t(k) : '')))), h('tbody', {}, rows)));

  // patient runs fn again while the core or the web server is going down and up.
  async function patient(fn, tries = 15) {
    for (let i = 0; ; i++) {
      try {
        return await fn();
      } catch (err) {
        if (gone || i >= tries || ![0, 502, 503].includes(err.status)) throw err;
        await wait(1000);
      }
    }
  }

  // --- services

  async function services() {
    const got = await patient(() => api({ op: 'overview' }));
    if (gone) return;
    allow = got.allow;
    units = got.units;
    const act = (action, unit) => async () => {
      await api({ op: 'unit', action, ...(unit ? { unit } : {}) });
      toast(t('sent', { action: t(action), unit: unit ?? t('all') }));
      await wait(2500);
      await services();
      await processes();
    };
    boxes.units.replaceChildren(panel(t('services'), table(['unit', 'state', 'pid', 'memory', 'since', 'restarts', ''], got.units.map((u) => h('tr', {},
      h('td', {}, h('b', {}, u.name), h('div.small.mute', {}, u.description)),
      h('td', {}, status(!u.found || u.active === 'failed' ? 'failed' : u.active === 'active' ? 'working' : 'idle', u.found ? `${u.active} (${u.sub})` : t('missing'))),
      h('td', {}, u.pid ? String(u.pid) : ''), h('td', {}, u.memory ? mib(u.memory) : ''), h('td', {}, u.since ? when(u.since) : ''), h('td', {}, String(u.restarts)),
      h('td', {}, allow.units && u.found && h('div.inline', {}, u.active === 'active'
        ? [twice('restart', act('restart', u.name), ''), twice('stop', act('stop', u.name))]
        : button('start', act('start', u.name))))))),
    h('div.inline', {}, allow.units && twice('restart_all', act('restart'), ''), button('refresh', async () => { await services(); await processes(); }))));
  }

  // --- update from git

  const log = h('div');
  const news = h('div');

  function updates() {
    const go = (rebuild) => async () => {
      await api({ op: 'update', ...(rebuild ? { rebuild } : {}) });
      await follow();
    };
    boxes.update.replaceChildren(panel(t('update'), h('div.body', {}, h('div.inline', {},
      button('check', async () => {
        const c = await api({ op: 'update_check' });
        if (gone) return;
        news.replaceChildren(
          h('p', {}, c.behind ? t('behind', { n: c.behind, head: c.head, target: c.target }) : t('current', { head: c.head })),
          ...c.blocked.map((b) => h('p', {}, status('risk', b))),
          c.commits.length ? h('ul.rows', {}, c.commits.map((x) => h('li', {}, h('span.act', {}, x.id), h('span.grow', {}, x.subject), h('time', {}, when(x.at))))) : '');
      }, '.primary'),
      allow.update && twice('update_now', go(false), ''), allow.update && twice('rebuild', go(true), '')), news, log)));
  }

  // follow shows the update until it ends; the panel itself restarts in between.
  async function follow() {
    clearTimeout(timer);
    let s;
    try {
      s = await patient(() => api({ op: 'update_status' }), 30);
    } catch (err) {
      if (!gone) log.replaceChildren(h('p', {}, status('failed', err.message)));
      return;
    }
    if (gone) return;
    if (s.state === 'none') return;
    log.replaceChildren(h('div.inline', {}, status({ running: 'working', done: 'done' }[s.state] ?? 'failed', t('update.' + s.state)), h('span.small.mute', {}, `${s.from} → ${s.to} · ${s.step} · ${when(s.at)}`)),
      s.log ? h('pre.out', {}, s.log) : '');
    if (s.state === 'running') timer = setTimeout(follow, POLL_MS);
    else await services();
  }

  // --- debug

  function debug() {
    const out = h('div');
    let report = '';
    const show = (text) => { report = text; out.replaceChildren(h('pre.out', {}, text || t('nothing'))); };
    const unit = h('select', { 'aria-label': t('unit') }, [...units.map((u) => u.name), 'kombinat-update.service'].map((u) => h('option', { value: u }, u)));
    boxes.debug.replaceChildren(panel(t('debug'), h('div.body', {}, h('div.inline', {},
      button('doctor', async () => {
        const d = await api({ op: 'doctor' });
        report = d.checks.map((c) => `${c.ok === false ? '✗' : '✓'} ${c.name}: ${c.text}`).join('\n');
        out.replaceChildren(h('ul.rows', {}, d.checks.map((c) => h('li', {}, status(c.ok === false ? 'failed' : 'done', c.name), h('span.grow', {}, c.text)))));
      }, '.primary'),
      unit, button('logs', async () => show((await api({ op: 'logs', unit: unit.value, lines: 200 })).text)),
      button('copy', async () => { if (report) { await navigator.clipboard.writeText(report); toast(t('copied')); } }),
      allow.cache && twice('cache', async () => { const r = await api({ op: 'cache_clear' }); toast(t('cleared', { n: r.files, size: mib(r.bytes) })); }, '')), out)));
  }

  // --- processes

  async function processes() {
    const got = await patient(() => api({ op: 'processes' }));
    if (gone) return;
    const kill = (p, signal) => async () => {
      await api({ op: 'kill', pid: p.pid, start: p.start, signal });
      toast(t('killed', { signal, pid: p.pid }));
      await wait(800);
      await processes();
    };
    boxes.procs.replaceChildren(panel(`${t('processes')}: ${got.processes.length}`, got.processes.length === 0 ? h('p.empty', {}, t('nothing')) : table(['pid', 'unit', 'memory', 'cpu', 'age', 'command', ''], got.processes.map((p) => h('tr', {},
      h('td', {}, String(p.pid)), h('td', {}, p.unit), h('td', {}, mib(p.memory)), h('td', {}, `${p.cpu_seconds} s`), h('td', {}, age(p.seconds)), h('td.cmd', {}, p.command),
      h('td', {}, allow.kill && h('div.inline', {}, twice('term', kill(p, 'TERM'), ''), twice('kill', kill(p, 'KILL')))))))));
  }

  await services();
  updates();
  debug();
  await Promise.all([processes(), follow()]);
  return () => { gone = true; clearTimeout(timer); };
}
