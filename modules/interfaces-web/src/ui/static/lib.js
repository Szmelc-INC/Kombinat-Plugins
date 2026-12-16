// Shared helpers: DOM, session, API calls, texts. Everything shown goes through
// textContent: module output and event text are untrusted data.

export function h(tag, props = {}, ...kids) {
  const [name, ...classes] = tag.split('.');
  const el = document.createElement(name || 'div');
  if (classes.length) el.className = classes.join(' ');
  for (const [k, v] of Object.entries(props ?? {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k in el && k !== 'list') el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  el.append(...kids.flat().filter((x) => x !== null && x !== undefined && x !== false));
  return el;
}

// Per-viewer conveniences only; a browser that blocks storage still works until reload.
const memory = new Map();
export const store = {
  get(k) {
    try { return localStorage.getItem('kombinat.' + k) ?? memory.get(k) ?? null; } catch { return memory.get(k) ?? null; }
  },
  set(k, v) {
    memory.set(k, v);
    try { localStorage.setItem('kombinat.' + k, v); } catch { /* kept in memory */ }
  },
  del(k) {
    memory.delete(k);
    try { localStorage.removeItem('kombinat.' + k); } catch { /* nothing stored */ }
  },
};

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.status = status;
  }
}

export async function call(method, path, body) {
  const headers = { Authorization: 'Bearer ' + (store.get('session') ?? '') };
  if (method !== 'GET') headers['Content-Type'] = 'application/json';
  let res;
  try {
    res = await fetch(path, { method, headers, body: method === 'GET' ? undefined : JSON.stringify(body ?? {}) });
  } catch {
    throw new ApiError(0, t('error.server'));
  }
  let doc;
  try {
    doc = await res.json();
  } catch {
    throw new ApiError(res.status, 'HTTP ' + res.status);
  }
  if (!res.ok || doc.ok === false) {
    if (res.status === 401 && path !== '/login') document.dispatchEvent(new Event('kombinat:logout'));
    throw new ApiError(res.status, doc.error ?? 'HTTP ' + res.status);
  }
  return doc.data;
}

// --- Texts: the interface's own packs plus the packs of module pages.

let texts = {};
export let lang = 'en';

async function pack(module, locale) {
  try {
    const res = await fetch(`/m/${module}/locales/${locale}.json`);
    const doc = res.ok ? await res.json() : {};
    return doc && typeof doc === 'object' ? doc : {};
  } catch {
    return {};
  }
}

export async function loadTexts(locale, modules) {
  lang = locale;
  const packs = await Promise.all([...new Set(['interfaces-web', ...modules])].flatMap((m) => [pack(m, 'en'), locale === 'en' ? {} : pack(m, locale)]));
  texts = Object.assign({}, ...packs);
  document.documentElement.lang = locale;
}

export function moduleText(module, key, vars = {}) {
  const full = `module.${module}.${key}`;
  return (texts[full] ?? FALLBACK[full] ?? full).replace(/\{([A-Za-z]\w*)\}/g, (m, n) => (Object.hasOwn(vars, n) ? String(vars[n]) : m));
}

export const t = (key, vars) => moduleText('interfaces-web', key, vars);

// Shown before the packs can be read (no session, core offline).
const FALLBACK = {
  'module.interfaces-web.login.title': 'Log in',
  'module.interfaces-web.login.help': 'Run this command in a terminal and open the link it prints. The link works once.',
  'module.interfaces-web.login.failed': 'The link is used or expired. Make a new one.',
  'module.interfaces-web.copy': 'Copy',
  'module.interfaces-web.copied': 'Copied',
  'module.interfaces-web.retry': 'Try again',
  'module.interfaces-web.error.title': 'Kombinat cannot be reached',
  'module.interfaces-web.error.server': 'The web interface does not answer.',
};

// --- Small widgets.

const toasts = document.getElementById('toasts');
// placeToasts moves the messages into an open dialog, which covers the rest of the page, and
// back; whoever opens, redraws or closes a dialog calls it.
export function placeToasts() {
  const home = document.querySelector('dialog[open]') ?? document.body;
  if (toasts.parentNode !== home) home.append(toasts);
}

export function toast(msg, bad = false) {
  const el = h(bad ? 'div.toast.bad' : 'div.toast', {}, String(msg));
  toasts.append(el);
  placeToasts();
  setTimeout(() => el.remove(), bad ? 8000 : 3500);
}

// guarded runs one action of a button: no double clicks, errors as a toast.
export function guarded(fn) {
  return async (e) => {
    e?.preventDefault?.();
    const btn = e?.submitter ?? (e?.currentTarget instanceof HTMLButtonElement ? e.currentTarget : null);
    if (btn?.disabled) return;
    if (btn) btn.disabled = true;
    try {
      await fn(e);
    } catch (err) {
      toast(err.message, true);
    } finally {
      if (btn) btn.disabled = false;
    }
  };
}

const pad = (n) => String(n).padStart(2, '0');
export function when(ts) {
  const d = new Date(ts);
  if (Number.isNaN(+d)) return '';
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

export function copyBox(text) {
  return h('div.inline', {}, h('pre.out.grow', {}, text),
    h('button.btn', { type: 'button', onclick: guarded(async () => { await navigator.clipboard.writeText(text); toast(t('copied')); }) }, t('copy')));
}

export function status(kind, word) {
  return h('span.st.' + kind, {}, word);
}

export function panel(title, body, actions = null) {
  return h('section.panel', {}, h('header', {}, h('span', {}, title), actions), body);
}

// --- What a module page may do: run its own module, and read the log when the
// module holds the events.read grant (DECISIONS.md 34), nothing else.

export function pageContext(module, grants = []) {
  const run = (req) => call('POST', `/api/modules/${module}/run`, req);
  return {
    module, h, toast, guarded, when, status, panel, copyBox, lang,
    // events reads the log: {after, before, limit, actor, action, subject, q, wait}.
    async events(query = {}) {
      if (!grants.includes('events.read')) throw new Error(`${module} does not hold the events.read grant`);
      const q = new URLSearchParams();
      for (const [k, v] of Object.entries(query)) if (v !== undefined && v !== null && v !== '') q.set(k, String(v));
      return call('GET', '/api/events?' + q.toString());
    },
    t: (key, vars) => moduleText(module, key, vars),
    run,
    // cli runs the cli entrypoint and answers the whole run result.
    cli: (...args) => run({ entrypoint: 'cli', args }),
    // api sends one JSON request to the api entrypoint and answers its data.
    async api(request) {
      const res = await run({ entrypoint: 'api', stdin: JSON.stringify(request) });
      let doc;
      try {
        doc = JSON.parse(res.stdout);
      } catch {
        throw new Error(res.error || res.stderr.trim() || res.status);
      }
      if (doc.ok === false) throw new Error(typeof doc.error === 'string' ? doc.error : doc.error?.message ?? res.status);
      return doc.data;
    },
  };
}
