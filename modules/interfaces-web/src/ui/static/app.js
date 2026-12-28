// The panel: places, one pulse for the whole page, command palette, keys.
import { ApiError, call, copyBox, guarded, h, lang, loadTexts, moduleText, pageContext, panel, placeToasts, status, store, t, toast, when } from '/static/lib.js';

const $ = (id) => document.getElementById(id);
const LANGS = ['en', 'pl'];
const THEMES = ['dark', 'light', 'signal'];
const state = { ui: null, pages: [], modules: [], events: [], lastID: 0, online: true, timer: 0, cleanup: null, view: 0, revs: {} };

// --- Start, session, errors.

async function start() {
  clearTimeout(state.timer);
  document.documentElement.dataset.theme = THEMES.includes(store.get('theme')) ? store.get('theme') : 'dark';
  const code = /^#login=([0-9a-f]{64})$/.exec(location.hash)?.[1];
  if (code) {
    history.replaceState(null, '', '/#/');
    try {
      store.set('session', (await call('POST', '/login', { code })).session);
    } catch (err) {
      return err.status === 401 ? showLogin(t('login.failed')) : showError(err);
    }
  }
  if (!store.get('session')) return showLogin();
  try {
    const boot = await call('GET', '/boot');
    state.ui = boot.ui;
    state.pages = boot.pages;
    const theme = store.get('theme') ?? boot.ui.theme;
    document.documentElement.dataset.theme = THEMES.includes(theme) ? theme : 'dark';
    await loadModules();
    const locale = store.get('lang') ?? boot.ui.locale;
    await loadTexts(LANGS.includes(locale) ? locale : 'en', runningPages());
    state.events = await call('GET', '/api/events?limit=' + state.ui.log_limit);
    state.lastID = state.events.at(-1)?.id ?? 0;
  } catch (err) {
    if (err.status !== 401) showError(err);
    return;
  }
  state.online = true;
  chrome();
  const first = store.get('start');
  if (['', '#', '#/'].includes(location.hash) && first && places().some((p) => p.hash === first)) history.replaceState(null, '', '/' + first);
  await route();
  schedule();
}

function bare(...kids) {
  clearTimeout(state.timer);
  closeDialog();
  leave();
  $('top').hidden = $('statusbar').hidden = true;
  $('main').replaceChildren(h('div.login', {}, ...kids));
}

function showLogin(msg = '') {
  bare(h('h1', {}, '■ Kombinat'), h('h2', {}, t('login.title')), msg && h('p.st.failed', {}, msg), h('p', {}, t('login.help')),
    copyBox('kombinat module run interfaces-web -- link'));
}

function showError(err) {
  bare(h('h1', {}, t('error.title')), h('p', {}, err.message),
    err.status === 503 && copyBox('kombinat module enable interfaces-web'),
    [0, 502].includes(err.status) && copyBox('systemctl --user restart kombinat kombinat-web'),
    h('button.btn.primary', { type: 'button', onclick: start }, t('retry')));
}

document.addEventListener('kombinat:logout', () => {
  store.del('session');
  showLogin();
});

// --- Data.

const runningPages = () => state.modules.filter((m) => m.status === 'running' && state.pages.includes(m.name)).map((m) => m.name);
const title = (m) => {
  const key = moduleText(m.name, 'title');
  return key.startsWith('module.') ? m.manifest?.display_name ?? m.name : key;
};

async function loadModules() {
  state.modules = await call('GET', '/api/modules');
}

// One pulse for the whole page: new events decide what reloads.
function schedule() {
  clearTimeout(state.timer);
  state.timer = setTimeout(pulse, pulseSeconds() * 1000);
}

function pulseSeconds() {
  const own = Number(store.get('pulse'));
  return Number.isInteger(own) && own >= 1 && own <= 3600 ? own : state.ui.pulse_seconds;
}

async function pulse() {
  if (document.hidden) return schedule();
  try {
    await refresh();
    if (!state.online) {
      state.online = true;
      statusbar();
    }
  } catch (err) {
    if (err.status === 401) return;
    if (err.status === 503) return showError(err);
    if (state.online) {
      state.online = false;
      statusbar();
    }
  }
  schedule();
}

async function refresh() {
  let fresh = [];
  for (;;) {
    const part = await call('GET', `/api/events?after=${state.lastID || 0}&limit=1000`);
    // "after=0" means the newest events, so keep only what is really new.
    const add = part.filter((e) => e.id > state.lastID);
    if (!add.length) break;
    state.lastID = add.at(-1).id;
    fresh = fresh.concat(add);
    if (part.length < 1000) break;
  }
  if (!fresh.length) return;
  state.events = state.events.concat(fresh).slice(-state.ui.log_limit);
  if (fresh.some((e) => e.action.startsWith('core.module.') && e.action !== 'core.module.run')) {
    // Modules change without a restart: a changed page gets a new address, so the browser loads it again.
    for (const e of fresh.filter((x) => x.action === 'core.module.rescan')) {
      for (const n of [...(e.payload?.added ?? []), ...(e.payload?.changed ?? [])]) state.revs[n] = e.id;
    }
    state.pages = (await call('GET', '/boot')).pages;
    await loadModules();
    await loadTexts(lang, runningPages());
    chrome();
    const here = /^#\/m\/([^/]+)/.exec(location.hash)?.[1];
    if (here && !runningPages().includes(here)) await route();
  }
  statusbar();
  document.dispatchEvent(new CustomEvent('kombinat:events', { detail: fresh }));
}

const failed = (e) => (e.action === 'core.module.run' && e.payload?.status && e.payload.status !== 'ok') || e.action === 'core.module.invalid';

// --- Frame.

function places() {
  return [
    { hash: '#/', name: t('nav.home'), kind: 'home' },
    ...runningPages().map((n) => ({ hash: '#/m/' + n, name: title(state.modules.find((m) => m.name === n)), kind: 'page' })),
    { hash: '#/modules', name: t('nav.modules'), kind: 'modules' },
    { hash: '#/log', name: t('nav.log'), kind: 'log' },
    { hash: '#/config', name: t('nav.config'), kind: 'config' },
  ];
}

function chrome() {
  $('top').hidden = $('statusbar').hidden = false;
  $('skip').textContent = t('skip');
  $('top').replaceChildren(
    h('a.brand', { href: '#/' }, 'Kombinat'),
    h('nav', { 'aria-label': t('nav.label') }, places().map((p) => h('a', { href: p.hash }, p.name)),
      h('details', { hidden: true }, h('summary', { 'aria-label': t('nav.label') }), h('div.menu-more', { onclick: (e) => { e.currentTarget.parentNode.open = false; } }))),
    h('div.push', {},
      h('button.btn', { type: 'button', onclick: palette }, t('palette.open'), h('kbd', {}, bound('palette'))),
      h('button.btn', { type: 'button', onclick: guarded(logout) }, t('logout'))));
  fitPlaces();
  markPlace();
  statusbar();
}

function markPlace() {
  const here = location.hash || '#/';
  for (const a of $('top').querySelectorAll('nav a')) {
    const hash = a.getAttribute('href');
    if (here === hash || (hash !== '#/' && here.startsWith(hash + '/'))) a.setAttribute('aria-current', 'page');
    else a.removeAttribute('aria-current');
  }
}

function statusbar() {
  const running = state.modules.filter((m) => m.status === 'running').length;
  const invalid = state.modules.filter((m) => m.status === 'invalid').length;
  $('statusbar').replaceChildren(
    state.online ? status('working', t('status.online')) : status('failed', t('status.offline')),
    h('span', {}, t('status.modules', { n: running, all: state.modules.length })),
    invalid > 0 && status('failed', t('status.invalid', { n: invalid })) || '',
    h('span.opt', {}, t('status.event', { id: state.lastID })),
    h('span.push', {},
      h('button', { type: 'button', onclick: switchTheme }, t('theme')), ' · ',
      h('button', { type: 'button', onclick: guarded(switchLang) }, lang === 'pl' ? 'EN' : 'PL'), ' · ',
      PANELS.map((id, i) => {
        const a = ACTIONS.find((x) => x.id === id);
        return [i ? ' · ' : '', h('button', { type: 'button', onclick: guarded(() => a.run()) }, `${bound(id)} ${t('bar.' + id)}`)];
      }).flat()));
}

function switchTheme() {
  setTheme(THEMES[(THEMES.indexOf(document.documentElement.dataset.theme) + 1) % THEMES.length]);
}

function setTheme(name) {
  store.set('theme', name);
  document.documentElement.dataset.theme = name;
  fitPlaces();
}

// Tabs that do not fit in one row go into a menu at the end of it, the last ones first.
function fitPlaces() {
  const nav = $('top').querySelector('nav');
  if (!nav) return;
  const more = nav.querySelector('details');
  const menu = more.querySelector('div');
  more.before(...menu.children);
  more.hidden = true;
  const tabs = [...nav.querySelectorAll(':scope > a')];
  const wide = () => tabs.reduce((n, a) => n + (a.parentNode === nav ? a.offsetWidth : 0), more.offsetWidth) > nav.clientWidth;
  while (tabs.length > 1 && wide()) {
    more.hidden = false;
    menu.prepend(tabs.pop());
  }
  more.querySelector('summary').textContent = `+${menu.children.length}`;
}

async function switchLang() {
  const next = lang === 'pl' ? 'en' : 'pl';
  store.set('lang', next);
  await loadTexts(next, runningPages());
  chrome();
  await route();
}

async function logout() {
  await call('POST', '/logout');
  store.del('session');
  showLogin();
}

// --- Routing: a view may return a function that cleans up after it.

function leave() {
  state.view++;
  state.cleanup?.();
  state.cleanup = null;
}

async function route() {
  if (!state.ui || $('top').hidden) return;
  leave();
  const view = state.view;
  markPlace();
  const parts = (location.hash || '#/').slice(2).split('/').map((p) => { try { return decodeURIComponent(p); } catch { return p; } });
  const root = h('div');
  $('main').replaceChildren(root);
  document.title = 'Kombinat';
  const views = { '': home, modules: parts[1] ? moduleView : modulesView, log: logView, config: configView, m: pageView };
  try {
    const undo = await (views[parts[0]] ?? notFound)(root, parts[1] ?? '');
    if (view === state.view) state.cleanup = undo ?? null;
    else undo?.();
  } catch (err) {
    if (view === state.view) root.replaceChildren(h('h1', {}, t('error.view')), h('p', {}, err.message));
  }
}

function onEvents(fn) {
  const wrapped = (e) => fn(e.detail);
  document.addEventListener('kombinat:events', wrapped);
  return () => document.removeEventListener('kombinat:events', wrapped);
}

function eventRow(e) {
  return h('li', {}, h('time', {}, when(e.ts)), h('span.act', {}, e.action), h('span.grow', {}, e.summary),
    failed(e) && status('failed', e.payload?.status ?? t('module.invalid')), h('span.act', {}, e.actor),
    h('button.btn.ghost', { type: 'button', 'aria-label': t('log.details') + ' #' + e.id, onclick: () => eventDialog(e) }, '#' + e.id));
}

function eventDialog(e) {
  showDialog(`#${e.id} ${e.action}`, h('dl.facts', {}, fact(t('log.time'), when(e.ts)), fact(t('log.actor'), e.actor), fact(t('log.subject'), e.subject ?? ''), fact(t('log.summary'), e.summary)),
    h('pre.out', {}, JSON.stringify(e.payload ?? {}, null, 2)));
}

const fact = (k, v) => [h('dt', {}, k), h('dd', {}, v)];

function showDialog(heading, ...kids) {
  const d = $('dialog');
  closeDialog();
  d.className = '';
  delete d.dataset.panel;
  d.replaceChildren(h('div.head', {}, h('h2', {}, heading), h('div.push', {}, h('button.btn', { type: 'button', onclick: closeDialog }, t('close')))), ...kids);
  d.showModal();
  placeToasts();
}

let dialogCleanup = null; // what the open dialog undoes when it goes

// closeDialog runs the cleanup at once: the dialog's own close event comes later, when another
// dialog may be open already.
function closeDialog() {
  const undo = dialogCleanup;
  dialogCleanup = null;
  undo?.();
  if ($('dialog').open) $('dialog').close();
  placeToasts();
}

// --- Views.

function home(root) {
  const draw = () => {
    const bad = state.events.filter(failed).slice(-10).reverse();
    const invalid = state.modules.filter((m) => m.status === 'invalid');
    const running = state.modules.filter((m) => m.status === 'running');
    const kpi = (n, label, href) => h('a.kpi', { href }, h('b', {}, String(n)), h('span', {}, label));
    root.replaceChildren(
      h('h1', {}, t('nav.home')),
      h('div.kpis', {}, kpi(running.length, t('home.running'), '#/modules'), kpi(state.modules.length, t('home.modules'), '#/modules'),
        kpi(bad.length, t('home.failed'), '#/log'), kpi(state.lastID, t('home.events'), '#/log')),
      h('div.grid2', {},
        h('div', {},
          panel(t('home.attention'), bad.length + invalid.length === 0
            ? h('p.empty', {}, t('home.quiet'))
            : h('ul.rows', {}, invalid.map((m) => h('li', {}, status('failed', t('module.invalid')), h('a.grow', { href: '#/modules/' + m.name }, m.name))), bad.map(eventRow))),
          panel(t('home.running'), running.length === 0
            ? h('p.empty', {}, t('home.none'))
            : h('ul.rows', {}, running.map((m) => h('li', {}, status('working', t('module.running')),
              h('a.grow', { href: runningPages().includes(m.name) ? '#/m/' + m.name : '#/modules/' + m.name }, title(m)), h('span.act', {}, m.manifest?.version ?? '')))))),
        panel(t('home.recent'), h('ul.rows', {}, state.events.slice(-15).reverse().map(eventRow)))));
  };
  draw();
  return onEvents(draw);
}

const marks = { running: 'working', disabled: 'idle', stopped: 'idle', invalid: 'failed' };
const mark = (m) => status(marks[m.status] ?? 'idle', t('module.' + m.status));

async function lifecycle(name, action) {
  if (name === 'interfaces-web' && (action === 'disable' || action === 'stop') && !(await confirmDialog(t('module.self')))) return;
  await call('POST', `/api/modules/${encodeURIComponent(name)}/${action}`);
  toast(`${name}: ${action}`);
  await refresh();
}

function confirmDialog(text) {
  return new Promise((done) => {
    const finish = (v) => { done(v); closeDialog(); };
    showDialog(t('confirm'), h('p', {}, text), h('div.inline', {},
      h('button.btn.danger', { type: 'button', onclick: () => finish(true) }, t('continue')),
      h('button.btn', { type: 'button', onclick: () => finish(false) }, t('close'))));
    dialogCleanup = () => done(false);
  });
}

function actions(m) {
  if (m.status === 'invalid') return null;
  const btn = (a, cls = 'btn') => h('button.' + cls, { type: 'button', onclick: guarded(() => lifecycle(m.name, a)) }, t('action.' + a));
  return h('div.inline', {}, !m.state.enabled ? btn('enable') : [m.state.running ? btn('stop') : btn('start'), btn('disable')]);
}

function modulesView(root) {
  const draw = () => root.replaceChildren(
    h('h1', {}, t('nav.modules')),
    h('div.table-wrap', {}, h('table', {},
      h('thead', {}, h('tr', {}, ['module.name', 'module.version', 'module.status', 'module.description', 'module.actions'].map((k) => h('th', { scope: 'col' }, t(k))))),
      h('tbody', {}, state.modules.map((m) => h('tr', {}, h('td', {}, h('a', { href: '#/modules/' + encodeURIComponent(m.name) }, title(m))), h('td', {}, m.manifest?.version ?? ''),
        h('td', {}, mark(m)), h('td', {}, m.manifest?.description ?? (m.problems ?? []).join('; ')), h('td', {}, actions(m))))))));
  draw();
  return onEvents(draw);
}

function moduleView(root, name) {
  const facts = h('div');
  const draw = () => {
    const m = state.modules.find((x) => x.name === name);
    if (!m) return facts.replaceChildren(h('h1', {}, t('notfound')));
    const p = m.manifest?.provides ?? {};
    const list = (x) => (x?.length ? x.join(', ') : '–');
    facts.replaceChildren(
      h('div.head', {}, h('h1', {}, title(m)), mark(m), h('div.push', {}, runningPages().includes(name) && h('a.btn.primary', { href: '#/m/' + name }, t('module.open')), actions(m))),
      h('p', {}, m.manifest?.description ?? ''),
      m.problems?.length ? panel(t('module.problems'), h('ul.rows', {}, m.problems.map((x) => h('li', {}, x)))) : '',
      panel(t('module.contract'), h('div.body', {}, h('dl.facts', {}, fact(t('module.version'), m.manifest?.version ?? '–'),
        fact(t('module.entrypoints'), list(Object.values(m.entrypoints ?? {}).map((e) => `${e.kind} (${e.lang})`))), fact(t('module.depends'), list(m.manifest?.depends)),
        fact('API', list(p.api)), fact(t('module.events'), list(p.events)), fact(t('module.config'), list(p.config)), fact(t('module.locales'), list(m.manifest?.locales))))));
  };
  draw();
  const m = state.modules.find((x) => x.name === name);
  const kinds = ['cli', 'api'].filter((k) => m?.entrypoints?.[k]);
  root.replaceChildren(facts, kinds.length ? runConsole(name, kinds) : '');
  return onEvents(draw);
}

// Splits a command line on blanks; "double quotes" keep blanks together.
function splitArgs(line) {
  return [...line.matchAll(/"((?:[^"\\]|\\.)*)"|(\S+)/g)].map((x) => x[1] !== undefined ? x[1].replace(/\\(.)/g, '$1') : x[2]);
}

function runConsole(name, kinds) {
  const kind = h('select', {}, kinds.map((k) => h('option', { value: k }, k)));
  const args = h('input', { type: 'text', placeholder: '--help', autocomplete: 'off', spellcheck: false });
  const stdin = h('textarea', { spellcheck: false, placeholder: '{"op":"list"}' });
  const out = h('div');
  const form = h('form.form', { onsubmit: guarded(async () => {
    const r = await call('POST', `/api/modules/${encodeURIComponent(name)}/run`, { entrypoint: kind.value, args: splitArgs(args.value), stdin: stdin.value });
    out.replaceChildren(
      h('div.inline', {}, status(r.status === 'ok' ? 'done' : 'failed', r.status), h('span.small.mute', {}, `exit ${r.exit_code} · ${r.duration_ms} ms`)),
      r.stdout ? h('pre.out', {}, pretty(r.stdout)) : '', r.stderr || r.error ? h('pre.out', {}, [r.error, r.stderr].filter(Boolean).join('\n')) : '');
    await refresh();
  }) },
  h('label', {}, t('run.entrypoint'), kind), h('label', {}, t('run.args'), args), h('label', {}, t('run.stdin'), stdin),
  h('div', {}, h('button.btn', { type: 'submit' }, t('run.run'))));
  return panel(t('run.title'), h('div.body', {}, form, out));
}

function pretty(s) {
  try { return JSON.stringify(JSON.parse(s), null, 2); } catch { return s; }
}

function logView(root) {
  const filter = h('input.grow', { type: 'search', placeholder: t('log.filter'), 'aria-label': t('log.filter'), id: 'filter', oninput: () => draw() });
  const only = h('input', { type: 'checkbox', id: 'only-failed', onchange: () => draw() });
  const list = h('div');
  const draw = () => {
    const q = filter.value.trim().toLowerCase();
    const hit = state.events.filter((e) => (!only.checked || failed(e)) && (!q || `${e.id} ${e.actor} ${e.action} ${e.subject ?? ''} ${e.summary}`.toLowerCase().includes(q))).reverse();
    const days = new Map();
    for (const e of hit) {
      const day = when(e.ts).slice(0, 10);
      days.set(day, [...(days.get(day) ?? []), e]);
    }
    list.replaceChildren(...(hit.length ? [...days].map(([day, es]) => panel(`${day}: ${es.length}`, h('ul.rows', {}, es.map(eventRow)))) : [h('p.empty', {}, t('log.empty'))]));
  };
  root.replaceChildren(h('h1', {}, t('nav.log')), h('div.inline', {}, filter, h('label.inline', { htmlFor: 'only-failed' }, only, t('log.failed'))), list);
  draw();
  return onEvents(draw);
}

async function configView(root) {
  const cfg = await call('GET', '/api/config');
  const rows = (table, prefix = '') => Object.entries(table).sort(([a], [b]) => a.localeCompare(b)).flatMap(([k, v]) => v && typeof v === 'object' && !Array.isArray(v)
    ? rows(v, prefix + k + '.') : [h('tr', {}, h('td', {}, prefix + k), h('td', {}, h('code', {}, JSON.stringify(v))))]);
  const table = (name, x) => panel(name, h('div.table-wrap', {}, h('table', {}, h('tbody', {}, rows(x)))));
  root.replaceChildren(h('h1', {}, t('nav.config')), h('p.mute', {}, t('config.help')), table('core', cfg.core),
    ...Object.keys(cfg.modules).sort().map((n) => table(n, cfg.modules[n])));
}

// A module page is modules/NAME/ui/page.js of a running module.
async function pageView(root, name) {
  if (!runningPages().includes(name)) return notFound(root);
  const body = h('div');
  root.replaceChildren(h('div.head', {}, h('h1', {}, title(state.modules.find((m) => m.name === name)))), body);
  return mountPage(body, name);
}

// mountPage fills an element with a module's page and answers how to take it away.
async function mountPage(body, name) {
  const rev = state.revs[name] ? '?v=' + state.revs[name] : '';
  const css = h('link', { rel: 'stylesheet', href: `/m/${name}/page.css${rev}` });
  const page = await import(`/m/${name}/page.js${rev}`);
  css.onerror = () => css.remove();
  document.head.append(css);
  const stops = [() => css.remove()];
  const grants = state.modules.find((m) => m.name === name)?.grants ?? [];
  const undo = await page.default(body, { ...pageContext(name, grants), refresh,
    onEvents: (fn) => stops.push(onEvents((es) => { if (es.some((e) => e.action.startsWith(name + '.'))) fn(); })) });
  return () => { stops.forEach((f) => f()); undo?.(); };
}

function notFound(root) {
  root.replaceChildren(h('h1', {}, t('notfound')), h('a', { href: '#/' }, t('nav.home')));
}

// --- Command palette and keys.

function commands() {
  return [
    ...places().map((p) => ({ name: p.name, run: () => { location.hash = p.hash; } })),
    ...state.modules.map((m) => ({ name: `${t('nav.modules')}: ${title(m)}`, run: () => { location.hash = '#/modules/' + m.name; } })),
    ...state.modules.filter((m) => m.status !== 'invalid').map((m) => {
      const a = m.state.enabled ? 'disable' : 'enable';
      return { name: `${t('action.' + a)}: ${title(m)}`, run: () => lifecycle(m.name, a) };
    }),
    { name: t('theme'), run: switchTheme },
    { name: lang === 'pl' ? 'English' : 'Polski', run: switchLang },
    ...PANELS.map((id) => ({ name: t(ACTIONS.find((a) => a.id === id).text), run: ACTIONS.find((a) => a.id === id).run })),
    { name: t('logout'), run: logout },
  ];
}

function palette() {
  const d = $('dialog');
  closeDialog();
  delete d.dataset.panel;
  let hits = [];
  let at = 0;
  const list = h('ul', { role: 'listbox', id: 'palette-list' });
  const input = h('input', { type: 'text', placeholder: t('palette.placeholder'), 'aria-label': t('palette.open'), role: 'combobox', 'aria-controls': 'palette-list', 'aria-expanded': 'true', autocomplete: 'off' });
  const pick = (c) => { d.close(); Promise.resolve(c.run()).catch((e) => toast(e.message, true)); };
  const draw = () => {
    const words = input.value.toLowerCase().split(/\s+/).filter(Boolean);
    hits = commands().filter((c) => words.every((w) => c.name.toLowerCase().includes(w)));
    at = Math.max(0, Math.min(at, hits.length - 1));
    list.replaceChildren(...hits.map((c, i) => h('li', { role: 'option', id: 'cmd-' + i, 'aria-selected': String(i === at), onclick: () => pick(c) }, c.name)));
    input.setAttribute('aria-activedescendant', hits.length ? 'cmd-' + at : '');
    list.children[at]?.scrollIntoView({ block: 'nearest' });
  };
  input.addEventListener('input', () => { at = 0; draw(); });
  input.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowDown') at++;
    else if (e.key === 'ArrowUp') at--;
    else if (e.key === 'Enter' && hits[at]) { e.preventDefault(); return pick(hits[at]); } else return;
    e.preventDefault();
    draw();
  });
  d.className = 'palette';
  d.replaceChildren(input, list);
  d.showModal();
  placeToasts();
  draw();
  input.focus();
}

// What keys do. `anywhere` keys also work while typing and over an open panel; F1, F2, F3 and
// F9 open panels over the page, so nothing typed on the page is lost. The human may change
// every key (F2); the choice stays in this browser.
const ACTIONS = [
  { id: 'help', key: 'F1', text: 'key.help', run: helpPanel, anywhere: true },
  { id: 'keys', key: 'F2', text: 'key.keys', run: keysPanel, anywhere: true },
  { id: 'settings', key: 'F3', text: 'key.settings', run: settingsPanel, anywhere: true },
  { id: 'control', key: 'F9', text: 'key.control', run: () => controlPanel(), anywhere: true },
  { id: 'palette', key: 'Ctrl+k', text: 'palette.open', run: palette, anywhere: true },
  { id: 'search', key: '/', text: 'key.search', run: search },
  { id: 'theme', key: 't', text: 'theme', run: switchTheme },
  { id: 'lang', key: 'l', text: 'key.lang', run: switchLang },
  { id: 'list', key: '?', text: 'key.keys', run: keysPanel },
];
const PANELS = ['help', 'keys', 'settings', 'control'];

function binds() {
  let own = {};
  try { own = JSON.parse(store.get('binds') ?? '{}') ?? {}; } catch { /* damaged: the defaults */ }
  return new Map(ACTIONS.map((a) => [a.id, typeof own[a.id] === 'string' && own[a.id] ? own[a.id] : a.key]));
}

const keyLabel = (key) => key.split('+').filter(Boolean).map((k) => (k.length === 1 && /[a-z]/.test(k) ? k.toUpperCase() : k)).join(' ') || key;
const bound = (id) => keyLabel(binds().get(id));

// keyName names a key press the way binds are stored: "F9", "Ctrl+k", "?".
function keyName(e) {
  if (['Control', 'Shift', 'Alt', 'Meta', 'AltGraph', 'Dead', 'Process', 'Unidentified'].includes(e.key)) return '';
  const key = e.key.length === 1 ? e.key.toLowerCase() : e.key;
  return (e.ctrlKey || e.metaKey ? 'Ctrl+' : '') + (e.altKey ? 'Alt+' : '') + (e.shiftKey && e.key.length > 1 ? 'Shift+' : '') + (key === ' ' ? 'Space' : key);
}

function search() {
  const f = $('filter');
  if (f) f.focus(); else palette();
}

const keyRow = (key, text) => [h('dt', {}, h('kbd', {}, key)), h('dd', {}, text)];
const keyRows = () => [...ACTIONS.filter((a) => a.id !== 'list').map((a) => keyRow(bound(a.id), t(a.text))),
  keyRow(bound('list'), t('key.keys')), keyRow('1–9', t('key.places')), keyRow('Esc', t('close'))];

// F1: everything in one place, with the documentation of every module.
function helpPanel() {
  const side = h('div');
  const body = h('div');
  const filter = h('input', { type: 'search', placeholder: t('help.filter'), 'aria-label': t('help.filter'), oninput: () => draw() });
  let at = '';
  const open = (id, fill) => guarded(async () => { at = id; draw(); await fill(); body.scrollIntoView({ block: 'nearest' }); });
  const show = (...kids) => body.replaceChildren(...kids);
  const about = () => show(h('h2', {}, t('help.about')), h('p', {}, t('help.about.text')),
    h('h3', {}, t('help.places')), h('dl.facts', {}, places().map((p) => [h('dt', {}, h('a', { href: p.hash, onclick: closeDialog }, p.name)), h('dd', {}, t('help.place.' + p.kind))])),
    h('h3', {}, t('keys')), h('dl.facts', {}, keyRows()));
  const commandsHelp = () => show(h('h2', {}, t('help.commands')), h('p', {}, t('help.commands.text')),
    ...['kombinat module run interfaces-web -- link', 'kombinat module ls', 'kombinat module enable NAME', 'kombinat module run NAME -- help', 'kombinat log --tail 20', 'kombinat config show', 'kombinat --help'].map(copyBox));
  const fix = () => show(h('h2', {}, t('help.fix')), h('p', {}, t('help.fix.text')),
    ...['systemctl --user restart kombinat kombinat-web', 'systemctl --user status kombinat kombinat-web', 'journalctl --user -u kombinat -n 100', 'kombinat module check'].map(copyBox));
  const doc = (m) => async () => {
    const d = await call('GET', '/doc/' + encodeURIComponent(m.name));
    if (at !== m.name) return;
    show(h('div.head', {}, h('h2', {}, title(m)), mark(m), h('div.push', {}, h('a.btn', { href: '#/modules/' + encodeURIComponent(m.name), onclick: closeDialog }, t('nav.modules')))), h('pre.out', {}, d.text));
  };
  const draw = () => {
    const q = filter.value.trim().toLowerCase();
    const row = (id, name, note, fill) => h('li', { 'aria-current': at === id ? 'true' : null }, h('button.btn.ghost.grow', { type: 'button', onclick: open(id, fill) }, name), note);
    const hit = (...words) => !q || words.join(' ').toLowerCase().includes(q);
    side.replaceChildren(h('ul.rows', {},
      [['.about', t('help.about'), about], ['.commands', t('help.commands'), commandsHelp], ['.fix', t('help.fix'), fix]].filter((x) => hit(x[1])).map(([id, name, fill]) => row(id, name, '', fill)),
      state.modules.filter((m) => hit(m.name, title(m), m.manifest?.description ?? '')).map((m) => row(m.name, title(m), mark(m), doc(m)))));
  };
  showDialog(t('key.help'), h('div.helpgrid', {}, h('div', {}, filter, side), body));
  $('dialog').className = 'wide';
  $('dialog').dataset.panel = 'help';
  at = '.about';
  about();
  draw();
  filter.focus();
}

// F2: every key, and a button to change it.
function keysPanel() {
  const now = binds();
  const save = (map) => store.set('binds', JSON.stringify(Object.fromEntries(ACTIONS.filter((a) => map.get(a.id) !== a.key).map((a) => [a.id, map.get(a.id)]))));
  const body = h('div');
  const redraw = () => { statusbar(); keysPanel(); };
  const row = (a) => {
    const btn = h('button.btn', { type: 'button' }, t('key.change'));
    btn.addEventListener('click', () => {
      btn.textContent = t('key.press');
      recording = (e) => {
        if (e.key === 'Escape') { recording = null; return redraw(); }
        const key = keyName(e);
        if (!key) return;
        recording = null;
        const other = ACTIONS.find((o) => o.id !== a.id && now.get(o.id) === key);
        if (other || /^[1-9]$/.test(key) || ['Tab', 'Enter', 'Space'].includes(key)) {
          toast(other ? t('key.taken', { key: keyLabel(key), what: t(other.text) }) : t('key.reserved', { key: keyLabel(key) }), true);
          return redraw();
        }
        // Keys that also work while typing must not be letters.
        if (a.anywhere && key.length === 1) {
          toast(t('key.letter'), true);
          return redraw();
        }
        now.set(a.id, key);
        save(now);
        redraw();
      };
    });
    return h('tr', {}, h('td', {}, h('kbd', {}, keyLabel(now.get(a.id)))), h('td', {}, t(a.text)), h('td', {}, h('div.inline', {}, btn,
      now.get(a.id) !== a.key && h('button.btn.ghost', { type: 'button', onclick: () => { now.set(a.id, a.key); save(now); redraw(); } }, t('key.default', { key: keyLabel(a.key) })))));
  };
  body.replaceChildren(h('div.table-wrap', {}, h('table', {}, h('tbody', {}, ACTIONS.map(row),
    h('tr', {}, h('td', {}, h('kbd', {}, '1–9')), h('td', {}, t('key.places')), h('td')), h('tr', {}, h('td', {}, h('kbd', {}, 'Esc')), h('td', {}, t('close')), h('td'))))),
  h('p', {}, h('button.btn', { type: 'button', onclick: () => { store.del('binds'); redraw(); } }, t('key.reset'))));
  showDialog(t('key.keys'), body);
  $('dialog').dataset.panel = 'keys';
  dialogCleanup = () => { recording = null; };
}

// F3: what this browser prefers; nothing here changes the config of Kombinat.
function settingsPanel() {
  const pick = (current, options, save) => h('select', { onchange: guarded(async (e) => { await save(e.target.value); toast(t('settings.saved')); }) },
    options.map(([v, text]) => h('option', { value: v, selected: v === current }, text)));
  const theme = document.documentElement.dataset.theme;
  const go = (hash, text) => h('a.btn', { href: hash, onclick: closeDialog }, text);
  showDialog(t('key.settings'), h('div.form', {},
    h('label', {}, t('settings.theme'), pick(theme, THEMES.map((x) => [x, t('settings.theme.' + x)]), setTheme)),
    h('label', {}, t('settings.lang'), pick(lang, [['en', 'English'], ['pl', 'Polski']], async (v) => { if (v !== lang) { await switchLang(); settingsPanel(); } })),
    h('label', {}, t('settings.start'), pick(store.get('start') ?? '#/', places().map((p) => [p.hash, p.name]), (v) => store.set('start', v))),
    h('label', {}, t('settings.pulse'), pick(String(pulseSeconds()), [...new Set([1, 2, 3, 5, 10, 30, 60, state.ui.pulse_seconds])].sort((a, b) => a - b).map((n) => [String(n), `${n} s`]), (v) => { store.set('pulse', v); schedule(); }))),
  h('p.small.mute', {}, t('settings.help')),
  h('div.inline', {}, go('#/config', t('nav.config')), go('#/modules', t('nav.modules')), h('button.btn', { type: 'button', onclick: keysPanel }, t('key.keys')),
    h('button.btn.danger', { type: 'button', onclick: guarded(async () => { for (const k of ['theme', 'lang', 'start', 'pulse', 'binds']) store.del(k); closeDialog(); await start(); }) }, t('settings.reset'))));
  $('dialog').dataset.panel = 'settings';
}

// F9: the page of the module that runs the machine room, as a panel over the page.
async function controlPanel() {
  const name = state.ui.control_module;
  const m = state.modules.find((x) => x.name === name);
  const body = h('div');
  showDialog(m ? title(m) : t('key.control'), body);
  $('dialog').className = 'wide';
  $('dialog').dataset.panel = 'control';
  if (!runningPages().includes(name)) {
    body.replaceChildren(h('p', {}, t(m ? 'control.off' : 'control.missing', { name })), m && m.status !== 'invalid'
      ? h('button.btn.primary', { type: 'button', onclick: guarded(async () => {
        await lifecycle(name, m.state.enabled ? 'start' : 'enable');
        await controlPanel();
      }) }, t('action.' + (m.state.enabled ? 'start' : 'enable')))
      : h('a.btn', { href: '#/modules', onclick: closeDialog }, t('nav.modules')));
    return;
  }
  // Closed while loading: the page cleans up as soon as it is there.
  let closed = false;
  let undo = null;
  dialogCleanup = () => { closed = true; undo?.(); };
  try {
    undo = await mountPage(body, name);
    if (closed) undo();
  } catch (err) {
    body.replaceChildren(h('p', {}, status('failed', err.message)));
  }
}

let recording = null; // takes the next key press while F2 waits for one

document.addEventListener('keydown', (e) => {
  if ($('top').hidden) return;
  if (recording) {
    e.preventDefault();
    e.stopPropagation();
    return recording(e);
  }
  const key = keyName(e);
  const map = binds();
  const a = ACTIONS.find((x) => map.get(x.id) === key);
  const typing = /^(INPUT|TEXTAREA|SELECT)$/.test(e.target.tagName) || e.target.isContentEditable;
  if (a && (a.anywhere || !(typing || $('dialog').open))) {
    e.preventDefault();
    // The same key closes its panel again.
    if (PANELS.includes(a.id) && $('dialog').open && $('dialog').dataset.panel === a.id) return closeDialog();
    Promise.resolve(a.run()).catch((err) => toast(err.message, true));
    return;
  }
  if (typing || $('dialog').open || !/^[1-9]$/.test(key)) return;
  const p = places()[Number(key) - 1];
  if (p) location.hash = p.hash;
}, true);

$('dialog').addEventListener('close', () => { if (!$('dialog').open) closeDialog(); });
$('skip').addEventListener('click', (e) => { e.preventDefault(); $('main').focus(); });
window.addEventListener('hashchange', () => (location.hash.startsWith('#login=') ? start() : route()));
// The row of tabs is measured again when the window or the fonts change; a click elsewhere closes its menu.
addEventListener('resize', fitPlaces);
document.fonts.addEventListener('loadingdone', fitPlaces);
addEventListener('click', (e) => { const m = $('top').querySelector('nav details'); if (m && !m.contains(e.target)) m.open = false; });
start().catch((err) => showError(err instanceof ApiError ? err : new ApiError(0, String(err.message ?? err))));
