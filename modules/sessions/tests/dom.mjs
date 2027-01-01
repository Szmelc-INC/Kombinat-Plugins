// The little of a browser's document that the page test needs; no layout, no styles.
const camel = (s) => s.replace(/-([a-z])/g, (_, c) => c.toUpperCase());
class El {
  constructor(tag) {
    Object.assign(this, { tagName: tag.toUpperCase(), nodes: [], parent: null, className: '', attrs: {}, on: {}, dataset: {}, value: '', disabled: false,
      hidden: false, open: false, readOnly: false, href: '', type: '', title: '', scrollTop: 0, scrollHeight: 0, clientHeight: 0 });
    this.classList = { toggle: () => {}, add: () => {}, remove: () => {} };
  }
  put(xs) { return xs.filter((x) => x !== '').map((x) => { const n = x instanceof El ? x : String(x); if (n instanceof El) { n.remove(); n.parent = this; } return n; }); }
  append(...xs) { this.nodes.push(...this.put(xs.flatMap((x) => (x instanceof El && x.tagName === '#' ? x.nodes : [x])))); }
  prepend(...xs) { this.nodes.unshift(...this.put(xs)); }
  replaceChildren(...xs) { for (const n of this.nodes) if (n instanceof El) n.parent = null; this.nodes = []; this.append(...xs); }
  remove() { if (this.parent) this.parent.nodes = this.parent.nodes.filter((n) => n !== this); this.parent = null; }
  setAttribute(k, v) { if (k.startsWith('data-')) this.dataset[camel(k.slice(5))] = String(v); else this.attrs[k] = String(v); }
  addEventListener(k, fn) { (this.on[k] ??= []).push(fn); }
  async fire(k, e = {}) { for (const fn of this.on[k] ?? []) await fn({ preventDefault() {}, stopPropagation() {}, currentTarget: this, target: this, ...e }); }
  get firstChild() { return this.nodes[0] ?? null; }
  get textContent() { return this.nodes.map((n) => (n instanceof El ? n.textContent : n)).join(''); }
  set textContent(s) { this.replaceChildren(s); }
  is(sel) { const [tag, ...cls] = sel.split('.'); return (!tag || this.tagName === tag.toUpperCase()) && cls.every((c) => this.className.split(' ').includes(c)); }
  querySelectorAll(sel) { return this.nodes.filter((n) => n instanceof El).flatMap((n) => [...(n.is(sel) ? [n] : []), ...n.querySelectorAll(sel)]); }
  querySelector(sel) { return this.querySelectorAll(sel)[0] ?? null; }
  contains(x) { return x === this || this.nodes.some((n) => n instanceof El && n.contains(x)); }
  getBoundingClientRect() { return { top: 0, left: 0, width: 0, height: 0 }; }
  focus() {}
  scrollIntoView() {}
  requestSubmit() { return this.fire('submit'); }
}
export const timers = [];
Object.assign(globalThis, {
  document: { createElement: (t) => new El(t), createDocumentFragment: () => new El('#'), body: new El('body'), activeElement: null, hidden: false },
  window: { addEventListener() {}, removeEventListener() {}, innerHeight: 900 },
  location: { hash: '' },
  IntersectionObserver: class { observe() {} unobserve() {} disconnect() {} },
  setInterval: (fn) => timers.push(fn), clearInterval() {},
});
// as in the panel's lib.js
export function h(tag, props = {}, ...kids) {
  const [name, ...classes] = tag.split('.');
  const el = new El(name || 'div');
  el.className = classes.join(' ');
  for (const [k, v] of Object.entries(props ?? {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k in el && k !== 'list') el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  el.append(...kids.flat(Infinity).filter((x) => x !== null && x !== undefined && x !== false));
  return el;
}
export const toasts = [];
export const settle = async () => { for (let i = 0; i < 60; i++) await Promise.resolve(); await new Promise((r) => { setTimeout(r, 0); }); };
// what a page gets from the panel; t answers with the key and the values, so a test sees which text was asked for
export const context = (more) => ({
  h, lang: 'en', when: (x) => String(x), onEvents() {}, copyBox: (s) => h('pre', {}, s), status: (kind, word) => h('span.st.' + kind, {}, word),
  t: (key, vars) => (vars ? `${key}${JSON.stringify(vars)}` : key), toast: (s) => toasts.push(s),
  panel: (title, body, actions = null) => h('section.panel', {}, h('header', {}, h('span', {}, title), actions), body),
  guarded: (fn) => async (e) => { try { await fn(e); } catch (err) { toasts.push(err.message); } }, ...more,
});
