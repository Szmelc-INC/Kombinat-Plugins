// Review page: what waits for the human on the left; on the right one work with its picture before and
// after, or one question. Everything shown is data from agents: it only ever becomes text nodes or canvas
// pixels. Remarks go on to the agent through the worker, as the panel's own actor, so its stamps decide.
const LIST_MS = 60000; // things put off come back by themselves
const SAVE_MS = 400; // a remark is kept this long after the last key
const BADGE = 35; // px, the numbered square of page.css with its step from the point
const MOVE = 6; // px a pointer travels before a point becomes a frame
const KEEP_BITMAPS = 8;
const ACTIVE = ['pending_approval', 'queued', 'running'];
const HERE = '#/m/review';

// --- Solids of small blocks, the ones of the projects page. A block is [x, y, z, colour].

const span = (a, b) => Array.from({ length: b - a }, (_, i) => a + i);
const box = (xs, ys, zs) => xs.flatMap((x) => ys.flatMap((y) => zs.map((z) => [x, y, z])));
const three = span(-1, 2);
const SOLIDS = {
  house: [...box(span(-2, 2), three, three).filter(([x, y, z]) => !(x === -2 && y === 1 && z === 1)).map(([x, y, z]) => [x, y, z, y === 1 && z === 0 && x % 2 === 0 ? 'blue' : 'clay']),
    [-1, 0, 2], [0, 0, 2], [-2, -1, 2]],
  bug: [...box(three, three, [0, 1]).map(([x, y, z]) => [x, y, z, z && (x + y) % 2 ? 'dark' : 'green']),
    [2, 0, 0, 'dark'], [3, 1, 1, 'amber'], [3, -1, 1, 'amber'], [-1, 2, -1, 'dark'], [1, 2, -1, 'dark'], [1, -2, -1, 'dark'], [-1, -2, -1, 'dark']],
  cube: box(three, three, three).filter(([x, y, z]) => !(x === 1 && y === 1 && z === 1)).map(([x, y, z]) => [x, y, z, x === 0 && y === 0 ? 'blue' : 'clay']),
  crack: box(three, three, three).map(([x, y, z]) => (x + z > 1 || (x === 1 && y === 1) ? [x + 0.55, y + 0.35, z + 0.35] : [x, y, z])),
  tower: [...box(three, three, [-2, -1]), ...box([-1, 0], [-1, 0], [0, 1, 2]).map(([x, y, z]) => [x, y, z, z === 1 && (x === 0) !== (y === 0) ? 'blue' : 'clay']), [-1, -1, 3]],
};

function svg(tag, attrs, ...kids) {
  const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  el.append(...kids);
  return el;
}

function solid(shape) {
  const S = 22;
  const at = (x, y, z) => `${((x - y) * 0.866 * S).toFixed(1)} ${(((x + y) * 0.5 - z) * S).toFixed(1)}`;
  const face = (side, colour, ...points) => svg('path', { d: `M${points.join('L')}Z`, class: `rv-${colour} rv-${side}` });
  const blocks = [...SOLIDS[shape] ?? SOLIDS.cube].sort((a, b) => a[0] + a[1] + a[2] - b[0] - b[1] - b[2]);
  return svg('svg', { viewBox: '-115 -125 230 230', class: 'rv-solid', 'aria-hidden': 'true' }, ...blocks.flatMap(([x, y, z, c = 'clay']) => {
    const p = (a, b, d) => at(x + a, y + b, z + d);
    return [face('top', c, p(0, 0, 1), p(1, 0, 1), p(1, 1, 1), p(0, 1, 1)), face('left', c, p(0, 1, 0), p(1, 1, 0), p(1, 1, 1), p(0, 1, 1)),
      face('right', c, p(1, 0, 0), p(1, 1, 0), p(1, 1, 1), p(1, 0, 1))];
  }));
}

// --- Geometry of a picture on the stage; pure, so that tests/page.sh can check it.

// fit is where a picture of pw × ph lies on a stage of sw × sh: whole and centred, so its margins are
// not part of it; zoom enlarges it from there and dx, dy move it. A small picture grows at most twice.
export function fit(pw, ph, sw, sh, zoom = 1, dx = 0, dy = 0) {
  const k = Math.min(sw / pw, sh / ph, 2) * zoom;
  const w = pw * k;
  const hh = ph * k;
  return { x: (sw - w) / 2 + dx, y: (sh - hh) / 2 + dy, w, h: hh };
}

// spot turns a point of the stage into fractions of the picture; null beside it, unless it is held in.
export function spot(rect, x, y, hold = false) {
  const fx = (x - rect.x) / rect.w;
  const fy = (y - rect.y) / rect.h;
  if (!hold && (fx < 0 || fx > 1 || fy < 0 || fy > 1)) return null;
  const c = (v) => Math.round(Math.min(1, Math.max(0, v)) * 1e5) / 1e5;
  return { x: c(fx), y: c(fy) };
}

// frame is the rectangle between two corners.
export function frame(a, b) {
  const r = (v) => Math.round(v * 1e5) / 1e5;
  return { x: Math.min(a.x, b.x), y: Math.min(a.y, b.y), w: r(Math.abs(a.x - b.x)), h: r(Math.abs(a.y - b.y)) };
}

// place names the ninth of the picture the middle of a mark lies in.
export function place(m) {
  const third = (v) => Math.min(2, Math.floor(v * 3));
  return [['tl', 't', 'tr'], ['l', 'c', 'r'], ['bl', 'b', 'br']][third(m.y + m.h / 2)][third(m.x + m.w / 2)];
}

// kindOf reads the type of a picture from its first bytes, like the module does.
export function kindOf(b) {
  const s = String.fromCharCode(...b.subarray(0, 12));
  if (s.startsWith('\x89PNG\r\n\x1a\n')) return 'image/png';
  if (s.startsWith('\xff\xd8\xff')) return 'image/jpeg';
  return s.startsWith('RIFF') && s.endsWith('WEBP') ? 'image/webp' : '';
}

const base64 = (b) => {
  let s = '';
  for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode(...b.subarray(i, i + 0x8000));
  return btoa(s);
};

export default async function mount(root, ctx) {
  const { h, t, api, status, guarded, toast, when, onEvents } = ctx;
  let waiting = []; // open ones, then those put off
  let limits = { max_mb: 12, refs: 4, marks: 30, piece: 700 << 10 };
  let cards = new Map(); // project -> { title, shape }
  let cur = null; // the whole item on the right
  let bench = null; // its picture, marks and their list
  let last = null; // { id, text, link }: the decision "take back" undoes
  let fixing = false;
  let gone = false;
  let gen = 0; // a slow answer never lands on an item that was left
  let queue = Promise.resolve(); // what the human writes is kept in the order it was written

  const list = h('section.rv-list', { 'aria-label': t('title') });
  const pane = h('section.rv-pane');
  root.replaceChildren(h('div.rv', {}, list, pane));

  const plural = (key, n) => t(`${key}.${new Intl.PluralRules(ctx.lang === 'pl' ? 'pl' : 'en').select(n)}`, { count: n });
  const card = (x) => cards.get(x.project) ?? { title: x.project || t('ui.noproject'), shape: 'cube' };
  const css = (el, props) => { for (const [k, v] of Object.entries(props)) el.style.setProperty(k, v); };
  const open = () => waiting.filter((x) => x.state === 'open');

  // keep runs one saving after another; the first that fails is told and does not stop the rest.
  function keep(fn) {
    const run = queue.then(fn);
    queue = run.catch((err) => { if (!gone) toast(t('ui.notsaved', { why: err.message }), true); });
    return run;
  }

  // --- Other modules: the projects' names and solids, and the worker. Without them the page still works.

  async function other(module, ...args) {
    if (typeof ctx.call !== 'function') throw new Error(t('ui.oldpanel'));
    const res = await ctx.call(module, '--json', ...args);
    let doc = null;
    try { doc = JSON.parse(res.stdout); } catch { /* the reason is on stderr */ }
    if (res.exit_code !== 0 || doc === null) throw new Error((res.stderr || res.error || res.status || '').trim().split('\n').at(-1).slice(0, 200));
    return doc;
  }

  async function loadCards() {
    try {
      const doc = await other('projects', 'list');
      const all = doc.data?.projects ?? doc.projects ?? [];
      cards = new Map(all.filter((p) => p.live ?? p.title).map((p) => [p.name, { title: (p.live ?? p).title || p.name, shape: (p.live ?? p).shape }]));
    } catch { /* names stand for titles */ }
  }

  // --- Pictures. The panel's security policy loads none by address, so the bytes are drawn on a canvas.

  const bitmaps = new Map(); // "id/file" -> promise of a bitmap, the last used at the end

  function bitmap(id, file) {
    const key = `${id}/${file}`;
    const had = bitmaps.get(key);
    bitmaps.delete(key);
    const got = had ?? load(id, file);
    bitmaps.set(key, got);
    got.catch(() => bitmaps.delete(key));
    for (const k of bitmaps.keys()) {
      if (bitmaps.size <= KEEP_BITMAPS) break;
      bitmaps.delete(k); // not closed: a canvas may still be drawing it
    }
    return got;
  }

  async function load(id, file) {
    const piece = (offset) => api({ op: 'image', id, which: file, offset });
    const bytes = (p) => Uint8Array.from(atob(p.data), (c) => c.charCodeAt(0));
    const first = await piece(0);
    const parts = [bytes(first)];
    const offsets = [];
    for (let at = first.piece; at < first.size; at += first.piece) offsets.push(at);
    let next = 0;
    await Promise.all([0, 1, 2].map(async () => {
      while (next < offsets.length) {
        const n = next++;
        parts[n + 1] = bytes(await piece(offsets[n]));
      }
    }));
    // Marks count from the stored pixels, so a turn noted inside the file is left out.
    return createImageBitmap(new Blob(parts, { type: first.type }), { imageOrientation: 'none' });
  }

  // paint draws a bitmap as sharp as the screen shows it, and only when that size changed.
  function paint(canvas, bmp, w) {
    const wide = Math.max(1, Math.round(Math.min(bmp.width, w * devicePixelRatio)));
    const high = Math.max(1, Math.round(wide * bmp.height / bmp.width));
    if (canvas.width === wide && canvas.height === high && canvas.dataset.drawn) return;
    canvas.width = wide;
    canvas.height = high;
    canvas.dataset.drawn = '1';
    const c = canvas.getContext('2d');
    c.imageSmoothingQuality = 'high';
    c.drawImage(bmp, 0, 0, wide, high);
  }

  // glass shows one more picture over everything: a reference, or the marked picture of the round before.
  async function glass(id, file, name) {
    const canvas = h('canvas', { role: 'img', 'aria-label': name });
    const d = h('dialog.rv-glass', { 'aria-label': name, onclick: () => d.close(), onclose: () => d.remove() }, canvas,
      h('button.btn', { type: 'button', autofocus: true }, t('ui.close')));
    root.append(d);
    d.showModal();
    try {
      const bmp = await bitmap(id, file);
      const r = fit(bmp.width, bmp.height, innerWidth - 48, innerHeight - 110);
      css(canvas, { width: r.w + 'px', height: r.h + 'px' });
      paint(canvas, bmp, r.w);
    } catch (err) {
      d.close();
      toast(err.message, true);
    }
  }

  function thumb(id, file, name) {
    const canvas = h('canvas', { width: 1, height: 1, 'aria-hidden': 'true' });
    bitmap(id, file).then((bmp) => {
      const r = fit(bmp.width, bmp.height, 144, 96);
      css(canvas, { width: r.w / 1.5 + 'px', height: r.h / 1.5 + 'px' });
      paint(canvas, bmp, r.w);
    }).catch(() => canvas.replaceWith(h('span', {}, t('ui.nopic'))));
    return h('button.rv-thumb', { type: 'button', title: name, 'aria-label': name, onclick: () => glass(id, file, name) }, canvas);
  }

  // --- The picture with its slider, its marks and the list of marks. One and the same element stands in the
  // page or, moved into a dialog, over the whole window; so marking works the same in both.

  function makeBench(x) {
    const names = ['before', 'after'].filter((n) => x[n]);
    const marks = x.marks.map((m) => ({ ...m, refs: [...m.refs] }));
    let shown = names.at(-1);
    let marking = false;
    let split = 0.5;
    let zoom = 1;
    let dx = 0;
    let dy = 0;
    let active = null; // the mark the human is at
    let ghost = null; // a place of the round before, pointed at in its list
    let hand = false; // the space bar turns the pointer into a hand
    let cross = null; // the keyboard's own pointer, in fractions
    let act = null; // what the pointer does now
    let dead = false;

    const layers = new Map(names.map((name) => {
      const canvas = h('canvas', { role: 'img', 'aria-label': t('ui.' + name) + ': ' + x.title });
      const pins = h('div.rv-pins');
      const el = h('div.rv-layer', { 'data-name': name }, canvas, pins);
      return [name, { name, canvas, pins, el, bmp: null, size: x[name], rect: null }];
    }));
    const slider = h('input.rv-slider', { type: 'range', min: 0, max: 1000, value: 500, 'aria-label': t('ui.compare'), oninput: () => { split = slider.value / 1000; layout(); } });
    const line = h('div.rv-line', { 'aria-hidden': 'true' });
    const tagBefore = h('span.rv-tag.rv-tag-before', {}, t('ui.before'));
    const tagAfter = h('span.rv-tag.rv-tag-after', {}, t('ui.after'));
    const waitText = h('p.rv-wait', { role: 'status' }, t('ui.loading'));
    const stage = h('div.rv-stage', {}, [...layers.values()].reverse().map((l) => l.el), names.length === 2 && [slider, line], tagBefore, tagAfter, waitText);

    const both = names.length === 2;
    const pick = both && h('div.rv-pick', { role: 'group', 'aria-label': t('ui.which') }, names.map((n) => h('button.btn', { type: 'button', 'data-name': n, onclick: () => { shown = n; layout(); } }, t('ui.' + n))));
    const markBtn = h('button.btn.rv-markbtn', { type: 'button', 'aria-pressed': 'false', onclick: () => setMarking(!marking) }, t('ui.mark'));
    const hint = h('span.rv-hint');
    const zoomText = h('span.rv-zoom');
    const zooms = h('div.rv-zooms', {}, h('button.btn', { type: 'button', 'aria-label': t('ui.zoom.out'), title: t('ui.zoom.out'), onclick: () => zoomTo(zoom / 1.5) }, '−'), zoomText,
      h('button.btn', { type: 'button', 'aria-label': t('ui.zoom.in'), title: t('ui.zoom.in'), onclick: () => zoomTo(zoom * 1.5) }, '+'),
      h('button.btn', { type: 'button', onclick: () => zoomTo(1) }, t('ui.zoom.fit')), h('button.btn', { type: 'button', onclick: () => zoomTo(one()) }, '1:1'));
    const fullBtn = h('button.btn', { type: 'button', onclick: () => (dialog.open ? dialog.close() : full()) }, t('ui.full'));
    const bar = h('div.rv-bar', {}, markBtn, pick, hint, zooms, fullBtn);
    const places = h('ol.rv-places');
    const side = h('aside.rv-side', { 'aria-label': t('ui.places') }, h('h3', {}, t('ui.places')), places,
      h('button.btn.primary.rv-done', { type: 'button', onclick: () => dialog.close() }, t('ui.done')));
    const el = h('div.rv-bench', {}, stage, bar, side);
    const home = h('div.rv-home', {}, el);
    const dialog = h('dialog.rv-full', { 'aria-label': x.title, onclose: () => {
      if (dead) return;
      home.append(el);
      fullBtn.textContent = t('ui.full');
      zoom = 1;
      layout();
      fullBtn.focus();
      changed();
    } });
    home.append(dialog);

    function full() {
      dialog.append(el);
      dialog.showModal();
      fullBtn.textContent = t('ui.close');
      layout();
      stage.focus({ preventScroll: true }); // the space bar and + - 0 work at once
    }

    // ---- where everything lies

    const main = () => layers.get(shown);
    // one is the zoom at which a pixel of the picture is a pixel of the screen.
    const one = () => {
      const l = main();
      return 1 / devicePixelRatio / (fit(l.size.w, l.size.h, stage.clientWidth, stage.clientHeight).w / l.size.w);
    };
    const most = () => Math.max(4, one() * 8);

    function zoomTo(z, px = stage.clientWidth / 2, py = stage.clientHeight / 2) {
      const old = main().rect;
      const at = { x: (px - old.x) / old.w, y: (py - old.y) / old.h };
      zoom = Math.min(most(), Math.max(1, z));
      const now = fit(main().size.w, main().size.h, stage.clientWidth, stage.clientHeight, zoom);
      dx = px - at.x * now.w - now.x;
      dy = py - at.y * now.h - now.y;
      layout();
    }

    function layout() {
      const sw = stage.clientWidth;
      const sh = stage.clientHeight;
      if (dead || !sw || !sh) return;
      const isFull = dialog.open;
      if (!isFull) zoom = 1;
      const big = fit(main().size.w, main().size.h, sw, sh, zoom);
      const slack = (a, s) => Math.max(0, (a - s) / 2);
      dx = Math.min(slack(big.w, sw), Math.max(-slack(big.w, sw), dx));
      dy = Math.min(slack(big.h, sh), Math.max(-slack(big.h, sh), dy));
      const comparing = both && !marking;
      const cut = split * sw;
      for (const l of layers.values()) {
        const r = l.rect = fit(l.size.w, l.size.h, sw, sh, zoom, dx, dy);
        css(l.el, { left: r.x + 'px', top: r.y + 'px', width: r.w + 'px', height: r.h + 'px' });
        l.el.hidden = marking && l.name !== shown;
        // Badges may stand out of the picture, hence the room beside it.
        css(l.el, { 'clip-path': !comparing ? 'none' : l.name === 'before' ? `inset(-40px ${r.x + r.w - cut}px -40px -40px)` : `inset(-40px -40px -40px ${cut - r.x}px)` });
        if (l.bmp && !l.el.hidden) paint(l.canvas, l.bmp, r.w);
        for (const pin of l.pins.children) turn(pin, r);
      }
      css(line, { left: cut + 'px' });
      slider.hidden = line.hidden = !comparing;
      tagBefore.hidden = !names.includes('before') || (marking && shown !== 'before');
      tagAfter.hidden = !names.includes('after') || (marking && shown !== 'after');
      if (pick) {
        pick.hidden = !marking;
        for (const b of pick.children) b.setAttribute('aria-pressed', String(b.dataset.name === shown));
      }
      el.classList.toggle('rv-marking', marking);
      el.classList.toggle('rv-hand', hand || (isFull && !marking && !both));
      el.classList.toggle('rv-has', marks.length > 0);
      zooms.hidden = !isFull;
      zoomText.textContent = Math.round(zoom / one() * 100) + '%';
      hint.textContent = marking ? t(isFull ? 'ui.hint.full' : 'ui.hint.mark') : isFull ? t('ui.hint.zoom') : '';
      side.hidden = marks.length === 0;
      markBtn.setAttribute('aria-pressed', String(marking));
    }

    // turn keeps a badge on the picture: at the top it hangs below its point, at the right it stands to the left.
    function turn(pin, r) {
      pin.classList.toggle('rv-low', Number(pin.dataset.y) * r.h < BADGE);
      pin.classList.toggle('rv-back', Number(pin.dataset.x) * r.w + BADGE > r.w);
    }

    function pinFor(m, extra = '') {
      const pin = h('div.rv-pin' + (m.w > 0 && m.h > 0 ? '.rv-frame' : '') + extra, {}, h('b', {}, String(m.n)));
      pin.dataset.x = m.x;
      pin.dataset.y = m.y;
      css(pin, { left: m.x * 100 + '%', top: m.y * 100 + '%', width: m.w * 100 + '%', height: m.h * 100 + '%' });
      return pin;
    }

    function drawPins() {
      for (const l of layers.values()) {
        l.pins.replaceChildren(...marks.filter((m) => m.picture === l.name).map((m) => {
          const pin = pinFor(m, m === active ? '.rv-active' : '');
          pin.mark = m;
          pin.addEventListener('pointerenter', () => light(m, true));
          pin.addEventListener('pointerleave', () => light(m, false));
          return pin;
        }));
        if (ghost && ghost.picture === l.name) l.pins.append(pinFor(ghost, '.rv-ghost'));
        if (act?.draft && l.name === shown) l.pins.append(pinFor({ ...act.draft, n: '+' }, '.rv-active'));
        if (cross && marking && l.name === shown) {
          const c = h('i.rv-cross');
          css(c, { left: cross.x * 100 + '%', top: cross.y * 100 + '%' });
          l.pins.append(c);
        }
      }
      layout();
    }

    // light shows which row and which badge belong together.
    function light(m, on) {
      for (const pin of stage.querySelectorAll('.rv-pin')) if (pin.mark === m) pin.classList.toggle('rv-lit', on);
      for (const row of places.children) if (row.mark === m) row.classList.toggle('rv-lit', on);
    }

    // ---- marks

    function setMarking(on) {
      marking = on;
      cross = null;
      if (on && active) shown = active.picture;
      drawPins();
      changed();
      if (on) stage.focus({ preventScroll: true });
    }
    stage.tabIndex = 0;

    function choose(m, focus = false) {
      active = m;
      if (m && marking && m.picture !== shown) shown = m.picture;
      for (const row of places.children) row.classList.toggle('rv-active', row.mark === m);
      drawPins();
      if (m && focus) {
        const row = [...places.children].find((r) => r.mark === m);
        row?.scrollIntoView({ block: 'nearest' });
        row?.querySelector('textarea').focus({ preventScroll: true });
      }
    }

    const number = () => marks.forEach((m, i) => { m.n = i + 1; });
    const plain = (m) => ({ n: m.n, picture: m.picture, x: m.x, y: m.y, w: m.w, h: m.h, text: m.text, refs: m.refs });

    function add(at) {
      if (marks.length >= limits.marks) return toast(t('ui.toomany', { count: limits.marks }), true);
      const m = { n: marks.length + 1, picture: shown, w: 0, h: 0, text: '', refs: [], ...at };
      marks.push(m);
      keep(async () => {
        if (!marks.includes(m)) return;
        try {
          await api({ op: 'mark', id: x.id, ...plain(m), n: 0 });
        } catch (err) {
          marks.splice(marks.indexOf(m), 1);
          number();
          drawPlaces();
          throw err;
        }
      }).catch(() => {});
      drawPlaces();
      choose(m, true);
    }

    function save(m) {
      clearTimeout(m.timer);
      m.timer = 0;
      return keep(() => (marks.includes(m) ? api({ op: 'mark', id: x.id, ...plain(m) }) : null)).catch(() => {});
    }
    const later = (m) => { clearTimeout(m.timer); m.timer = setTimeout(() => save(m), SAVE_MS); };

    const remove = (m) => keep(async () => {
      if (!marks.includes(m)) return;
      clearTimeout(m.timer);
      m.timer = 0;
      await api({ op: 'unmark', id: x.id, n: m.n });
      marks.splice(marks.indexOf(m), 1);
      number();
      if (active === m) active = null;
      if (dead) return;
      drawPlaces();
      drawPins();
    }).catch(() => {});

    // flush keeps what is still being typed, before a decision or when the page is left.
    async function flush() {
      for (const m of marks) if (m.timer) save(m);
      await queue;
    }

    // attach sends pictures as references of a mark, piece by piece: one request holds at most 1 MiB.
    async function attach(m, files) {
      for (const f of files) {
        if (m.refs.length + (m.sending ?? 0) >= limits.refs) { toast(t('ui.toomanyrefs', { count: limits.refs }), true); break; }
        if (f.size > limits.max_mb << 20) { toast(t('ui.toobig', { name: f.name || t('ui.pasted'), max: limits.max_mb }), true); continue; }
        const bytes = new Uint8Array(await f.arrayBuffer());
        if (!kindOf(bytes)) { toast(t('ui.badtype', { name: f.name || t('ui.pasted') }), true); continue; }
        m.sending = (m.sending ?? 0) + 1;
        drawPlaces();
        await keep(async () => {
          try {
            let got = { upload: '', offset: 0 };
            while (!got.ref) got = await api({ op: 'upload', id: x.id, upload: got.upload, offset: got.offset, size: bytes.length, data: base64(bytes.subarray(got.offset, got.offset + limits.piece)) });
            if (!marks.includes(m)) return;
            m.refs.push(got.ref.file);
            await api({ op: 'mark', id: x.id, ...plain(m) });
          } finally {
            m.sending--;
            if (!dead) drawPlaces();
          }
        }).catch(() => {});
      }
    }

    const images = (data) => [...data?.files ?? []].filter((f) => f.type.startsWith('image/') || f.type === '');

    function row(m) {
      const text = h('textarea', { rows: 2, value: m.text, placeholder: t('ui.place.text'), 'aria-label': t('ui.place.label', { n: m.n }),
        oninput: () => { m.text = text.value; later(m); note(); }, onchange: () => m.timer && save(m), onfocus: () => { if (active !== m) choose(m); } });
      const file = h('input', { type: 'file', accept: 'image/png,image/jpeg,image/webp', multiple: true, hidden: true, onchange: () => { attach(m, [...file.files]); file.value = ''; } });
      const empty = h('p.rv-empty', {}, t('ui.place.empty'));
      const note = () => { empty.hidden = !!(m.text.trim() || m.refs.length || m.sending); };
      note();
      const li = h('li.rv-place' + (m === active ? '.rv-active' : ''), {
        onpointerenter: () => light(m, true), onpointerleave: () => light(m, false),
        ondragover: (e) => { if (e.dataTransfer.types.includes('Files')) { e.preventDefault(); e.stopPropagation(); li.classList.add('rv-drop'); } },
        ondragleave: () => li.classList.remove('rv-drop'),
        ondrop: (e) => { e.preventDefault(); e.stopPropagation(); li.classList.remove('rv-drop'); attach(m, [...e.dataTransfer.files]); },
      },
      h('header', {}, h('button.rv-num', { type: 'button', 'aria-label': t('ui.place.show', { n: m.n }), onclick: () => { if (!marking) setMarking(true); choose(m); } }, String(m.n)),
        h('span', {}, `${t('ui.' + m.picture)}, ${t('agent.place.' + place(m))}`),
        h('button.btn.ghost', { type: 'button', 'aria-label': t('ui.place.remove', { n: m.n }), onclick: () => remove(m) }, t('ui.remove'))),
      text,
      h('div.rv-refs', {}, m.refs.map((r) => h('span.rv-ref', {}, thumb(x.id, r, t('ui.ref')), h('button.rv-x', { type: 'button', 'aria-label': t('ui.ref.remove'), title: t('ui.ref.remove'), onclick: () => {
        m.refs = m.refs.filter((f) => f !== r);
        save(m);
        drawPlaces();
      } }, '×'))), m.sending > 0 && h('span.rv-sending', { role: 'status' }, t('ui.sending')),
      m.refs.length < limits.refs && h('button.btn.rv-addref', { type: 'button', onclick: () => file.click() }, t('ui.ref.add')), file),
      empty);
      li.mark = m;
      return li;
    }

    function drawPlaces() {
      const was = places.contains(document.activeElement) && document.activeElement.tagName === 'TEXTAREA' ? document.activeElement : null;
      const mine = was?.closest('li').mark;
      const [from, to] = was ? [was.selectionStart, was.selectionEnd] : [0, 0];
      places.replaceChildren(...marks.map(row));
      drawPins();
      changed();
      if (mine && marks.includes(mine)) {
        const box = [...places.children].find((r) => r.mark === mine).querySelector('textarea');
        box.focus({ preventScroll: true });
        box.setSelectionRange(from, to);
      }
    }

    // ---- pointer, wheel and keys

    const at = (e) => { const r = stage.getBoundingClientRect(); return { x: e.clientX - r.left - stage.clientLeft, y: e.clientY - r.top - stage.clientTop }; };

    stage.addEventListener('pointerdown', (e) => {
      const p = at(e);
      const pan = dialog.open && (e.button === 1 || (e.button === 0 && (hand || (!marking && !both))));
      if (pan) {
        e.preventDefault();
        act = { pan: true, from: p, dx, dy };
      } else if (e.button === 0 && marking) {
        const pin = e.target.closest?.('.rv-pin');
        if (pin?.mark && e.target.tagName === 'B') act = { move: pin.mark, from: p, x: pin.mark.x, y: pin.mark.y };
        else {
          const start = spot(main().rect, p.x, p.y);
          if (!start) return;
          act = { start, from: p };
        }
        e.preventDefault();
        cross = null;
      } else if (e.button === 0 && !both && !dialog.open) act = { click: true, from: p };
      else return;
      stage.setPointerCapture(e.pointerId);
    });
    stage.addEventListener('pointermove', (e) => {
      if (!act) return;
      const p = at(e);
      if (Math.hypot(p.x - act.from.x, p.y - act.from.y) > MOVE) act.moved = true;
      const r = main().rect;
      if (act.pan) {
        dx = act.dx + p.x - act.from.x;
        dy = act.dy + p.y - act.from.y;
        layout();
      } else if (act.move && act.moved) {
        const m = act.move;
        const c = (v, size) => Math.round(Math.min(1 - size, Math.max(0, v)) * 1e5) / 1e5;
        m.x = c(act.x + (p.x - act.from.x) / r.w, m.w);
        m.y = c(act.y + (p.y - act.from.y) / r.h, m.h);
        drawPins();
      } else if (act.start && act.moved) {
        act.draft = frame(act.start, spot(r, p.x, p.y, true));
        drawPins();
      }
    });
    const release = (e) => {
      const a = act;
      act = null;
      if (!a) return;
      if (e.type === 'pointercancel') {
        if (a.move) Object.assign(a.move, { x: a.x, y: a.y });
        return drawPins();
      }
      if (a.move) {
        if (a.moved) { save(a.move); drawPlaces(); }
        choose(a.move, !a.moved);
      } else if (a.start) add(a.moved && a.draft?.w > 0 && a.draft?.h > 0 ? a.draft : a.start);
      else if (a.click && !a.moved) full();
    };
    stage.addEventListener('pointerup', release);
    stage.addEventListener('pointercancel', release);
    stage.addEventListener('wheel', (e) => {
      if (!dialog.open) return;
      e.preventDefault();
      const p = at(e);
      zoomTo(zoom * Math.exp(-e.deltaY * (e.deltaMode ? 0.05 : 0.0015)), p.x, p.y);
    }, { passive: false });

    stage.addEventListener('keydown', (e) => {
      if (!marking || e.target !== stage) return;
      const step = e.shiftKey ? 0.05 : 0.01;
      const go = { ArrowLeft: [-step, 0], ArrowRight: [step, 0], ArrowUp: [0, -step], ArrowDown: [0, step] }[e.key];
      if (go) {
        e.preventDefault();
        const c = cross ?? { x: 0.5, y: 0.5 };
        cross = cross ? spot({ x: 0, y: 0, w: 1, h: 1 }, c.x + go[0], c.y + go[1], true) : c;
        drawPins();
      } else if (e.key === 'Enter') {
        e.preventDefault();
        if (cross) add(cross); else { cross = { x: 0.5, y: 0.5 }; drawPins(); }
      } else if (e.key === 'Escape' && !dialog.open) setMarking(false);
    });
    const typing = (e) => /^(TEXTAREA|BUTTON)$/.test(e.target.tagName);
    dialog.addEventListener('keydown', (e) => {
      if (typing(e)) return;
      if (e.key === ' ') { e.preventDefault(); if (!hand) { hand = true; layout(); } }
      if (e.key === '+' || e.key === '=') zoomTo(zoom * 1.5);
      if (e.key === '-') zoomTo(zoom / 1.5);
      if (e.key === '0') zoomTo(1);
    });
    dialog.addEventListener('keyup', (e) => { if (e.key === ' ' && hand) { hand = false; layout(); } });

    // A picture from the clipboard goes to the place the human is at.
    const paste = (e) => {
      const files = images(e.clipboardData);
      if (!files.length || !root.isConnected) return;
      e.preventDefault();
      if (!active) return toast(t('ui.paste.where'), true);
      attach(active, files);
    };
    document.addEventListener('paste', paste);
    const sizes = new ResizeObserver(() => layout());
    sizes.observe(stage);

    Promise.all([...layers.values()].map(async (l) => {
      l.bmp = await bitmap(x.id, l.size.file);
      l.size = { ...l.size, w: l.bmp.width, h: l.bmp.height };
    })).then(() => { waitText.remove(); layout(); }, (err) => { waitText.textContent = t('ui.badpic', { why: err.message }); });
    drawPlaces();

    return { el: home, marks, flush, layout, names,
      point: (m) => { ghost = m; if (m && marking && names.includes(m.picture)) shown = m.picture; drawPins(); },
      focusEmpty: (m) => choose(m, true),
      destroy() {
        flush();
        dead = true;
        dialog.close();
        sizes.disconnect();
        document.removeEventListener('paste', paste);
      } };
  }

  // --- The list.

  function row(x) {
    const c = card(x);
    return h('li', {}, h('button.rv-item', { type: 'button', 'aria-pressed': String(x.id === cur?.id), onclick: guarded(() => { last = null; return show(x.id, true); }) }, solid(c.shape),
      h('span', {}, h('b', {}, x.title), h('small', {}, [c.title, x.kind === 'question' && t('ui.question'), x.round > 1 && t('ui.round', { n: x.round })].filter(Boolean).join(', ')),
        x.state === 'later' && h('small', {}, t('ui.until', { time: when(x.later_until).slice(5, 16) })))));
  }

  function drawList() {
    const now = open();
    const off = waiting.filter((x) => x.state === 'later');
    list.replaceChildren(...[h('ul', {}, now.map(row)),
      off.length > 0 && h('details.rv-off', { open: off.some((x) => x.id === cur?.id) || now.length === 0 }, h('summary', {}, `${t('ui.off')} (${off.length})`), h('ul', {}, off.map(row)))].filter(Boolean));
  }

  async function loadList() {
    const got = await api({ op: 'list', state: 'open,later' });
    if (gone) return;
    waiting = got.items;
    limits = got.limits ?? limits;
    drawList();
  }

  // --- One item.

  const toastBar = () => last && h('div.rv-last', { role: 'status' }, h('span', {}, last.text), last.link && h('a.btn', { href: '#/m/approvals' }, t('ui.approve')),
    h('button.btn', { type: 'button', onclick: guarded(undo) }, t('ui.undo')));

  function drop() {
    bench?.destroy();
    bench = null;
    cur = null;
  }

  async function show(id, scroll = false) {
    const mine = ++gen;
    const { item } = await api({ op: 'show', id });
    if (mine !== gen || gone) return;
    drop();
    cur = item;
    fixing = item.marks.length > 0 || !!item.draft;
    drawList();
    draw();
    if (scroll && list.offsetWidth === root.offsetWidth) pane.scrollIntoView({ block: 'start' });
  }

  // showNext goes on to what waits now, or says that nothing does.
  async function showNext(from = 0) {
    const now = open();
    if (now.length) return show(now[Math.min(from, now.length - 1)].id);
    gen++;
    drop();
    drawList();
    pane.replaceChildren(...[toastBar(), h('div.rv-none', {}, solid('house'), h('h2', {}, t('ui.none')), h('p.rv-mute', {}, t('ui.none.help')))].filter(Boolean));
  }

  const column = (kind, key, items) => items.length > 0 && h('div.rv-' + kind, {}, h('h3', {}, t(key)), h('ul', {}, items.map((s) => h('li', {}, s))));
  let send = null; // the button that sends the remarks, and the one that accepts: their words follow the marks
  let accept = null;
  let form = null;

  function draw() {
    const x = cur;
    const c = card(x);
    const pictures = x.before || x.after;
    if (pictures) bench = makeBench(x);
    const top = pictures ? bench.el : h('div.rv-nopic', {}, solid(c.shape), h('div', {}, x.kind === 'question'
      ? [h('p.rv-mute', {}, x.project ? t('ui.asks', { project: c.title }) : t('ui.asks.none')), h('h2', {}, x.title)]
      : [status('risk', t('ui.nopicture')), h('p.rv-text', {}, x.how || t('ui.nopicture.help'))]));
    const body = h('div.rv-pad', {}, x.kind === 'question' ? question(x, pictures) : work(x, c));
    pane.replaceChildren(...[toastBar(), top, body].filter(Boolean));
    bench?.layout();
    changed();
  }

  function question(x, pictures) {
    const text = h('textarea', { rows: 3, placeholder: t('ui.answer.text'), 'aria-label': t('ui.answer.text') });
    const say = (answer) => decide('answer', { answer }, t('ui.answered', { answer: answer.length > 80 ? answer.slice(0, 80) + '…' : answer }));
    return [pictures && h('h2', {}, x.title), x.how && h('p.rv-text', {}, x.how),
      x.options.length > 0 && h('div.rv-options', {}, x.options.map((o) => h('button.btn', { type: 'button', onclick: guarded(() => say(o.label)) }, h('span', {}, h('b', {}, o.label), o.about && h('small', {}, o.about))))),
      h('form.rv-form', { onsubmit: guarded(async () => {
        if (!text.value.trim()) { text.focus(); throw new Error(t('ui.answer.empty')); }
        await say(text.value.trim());
      }) }, h('label', {}, t(x.options.length ? 'ui.answer.other' : 'ui.answer'), text), h('div.rv-acts', {}, h('button.btn' + (x.options.length ? '' : '.primary'), { type: 'submit' }, t('ui.answer.send')),
        h('button.btn', { type: 'button', onclick: guarded(() => decide('later', {}, t('ui.put'))) }, t('ui.later')))),
      h('p.rv-mute', {}, t('ui.answer.help'))];
  }

  function work(x, c) {
    const note = h('textarea', { rows: 3, value: x.draft ?? '', placeholder: t('ui.fix.text'), 'aria-label': t('ui.fix.text') });
    let timer = 0;
    const store = () => { clearTimeout(timer); timer = 0; const value = note.value; return keep(() => api({ op: 'draft', id: x.id, note: value })).catch(() => {}); };
    note.addEventListener('input', () => { clearTimeout(timer); timer = setTimeout(store, SAVE_MS); });
    note.addEventListener('change', () => { if (timer) store(); });
    send = h('button.btn.primary', { type: 'submit' });
    form = h('form.rv-form', { hidden: !fixing, onsubmit: guarded(async () => {
      if (timer) store();
      await sendFix(x, note);
    }) }, note, send);
    accept = h('button.btn.primary', { type: 'button', onclick: guarded(() => decide('accept', {}, x.next ? t('ui.accepted.next', { next: x.next }) : t('ui.accepted'))) });
    const pictures = x.before || x.after;
    return [h('p.rv-mute', {}, [c.title, x.round > 1 && t('ui.round', { n: x.round })].filter(Boolean).join(', ')), h('h2', {}, x.title),
      h('div.rv-acts', {}, accept, h('button.btn', { type: 'button', onclick: () => { fixing = true; changed(); note.focus(); } }, t('ui.fix')),
        h('button.btn', { type: 'button', onclick: guarded(() => decide('later', {}, t('ui.put'))) }, t('ui.later'))),
      form, before(x), pictures && x.how && h('p.rv-text', {}, x.how),
      h('div.rv-cols', {}, column('ok', 'ui.checked', x.checked), column('un', 'ui.unseen', x.unseen), column('ch', 'ui.changed', x.changed)),
      x.next && h('p.rv-next', {}, h('b', {}, t('ui.next')), ' ', x.next)];
  }

  // before lists what was asked for in the round before, to tick off against the new picture.
  function before(x) {
    const r = x.past?.at(-1);
    if (!r) return null;
    const line = (n, done, ...kids) => {
      const box = h('input', { type: 'checkbox', checked: !!done, onchange: guarded(async () => {
        const value = box.checked;
        try { await api({ op: 'tick', id: x.id, n, done: value }); } catch (err) { box.checked = !value; throw err; }
      }) });
      return h('li', {}, h('label', {}, box, h('span', {}, kids)));
    };
    const old = ['before', 'after'].filter((side) => r.marked?.[side]).map((side) => [side, r.marked[side]]);
    return h('section.rv-before', {}, h('header', {}, h('h3', {}, t('ui.past')), old.map(([side, f]) => { const label = t('ui.past.picture', { side: t('ui.' + side) }); return h('button.btn', { type: 'button', onclick: () => glass(x.id, f, label) }, label); })),
      h('ul', {}, r.note && line(0, r.note_done, r.note), r.marks.map((m) => {
        const li = line(m.n, m.done, h('b.rv-num', {}, String(m.n)), m.text || t('ui.past.ref'));
        li.append(...m.refs.map((f) => thumb(x.id, f, t('ui.ref'))));
        const point = (on) => () => { if (bench?.names.includes(m.picture)) bench.point(on ? { ...m } : null); };
        li.addEventListener('pointerenter', point(true));
        li.addEventListener('pointerleave', point(false));
        li.addEventListener('focusin', point(true));
        li.addEventListener('focusout', point(false));
        return li;
      })));
  }

  // changed sets the words of the buttons after the marks changed.
  function changed() {
    if (!cur || cur.kind !== 'work' || !send) return;
    const n = bench?.marks.length ?? 0;
    if (n) fixing = true;
    form.hidden = !fixing;
    send.textContent = n ? plural('ui.send', n) : t('ui.send');
    accept.classList.toggle('primary', n === 0); // one main button at a time
    accept.textContent = t(n ? 'ui.accept.anyway' : 'ui.accept');
  }

  // --- Decisions.

  async function decide(what, more, text) {
    const id = cur.id;
    const at = Math.max(0, open().findIndex((x) => x.id === id));
    await bench?.flush();
    await queue;
    const got = await api({ op: 'decide', id, decision: what, ...more });
    last = { id, text };
    if (what === 'fix') Object.assign(last, await handOver(got.item, got.request));
    if (gone) return;
    await loadList();
    await showNext(at);
    scrollTo({ top: 0 });
  }

  async function sendFix(x, note) {
    const empty = bench?.marks.find((m) => !m.text.trim() && !m.refs.length && !m.sending);
    if (empty) {
      bench.focusEmpty(empty);
      throw new Error(t('ui.place.finish', { n: empty.n }));
    }
    if (!note.value.trim() && !bench?.marks.length) {
      note.focus();
      throw new Error(t('ui.fix.empty'));
    }
    await decide('fix', { note: note.value });
  }

  // handOver goes on with the conversation of the job the work came from. When that cannot be, the remarks
  // wait among the answers, where the next agent of the project reads them.
  async function handOver(x, request) {
    const waits = { text: t('ui.sent.waits') };
    if (!x.job || !request) return waits;
    try {
      const first = await other('worker', 'show', String(x.job));
      const turns = first.session ? (await other('worker', 'list', '--limit', '500')).filter((j) => j.session === first.session) : [first];
      const ran = turns.filter((j) => j.started_at);
      if (!ran.length || turns.some((j) => ACTIVE.includes(j.state))) return waits;
      const from = ran.reduce((a, b) => (b.id > a.id ? b : a));
      const j = await other('worker', 'enqueue', from.agent, '--continue', String(from.id), '--stdin', { stdin: request });
      await api({ op: 'sent', id: x.id, job: j.id });
      return j.state === 'pending_approval' ? { text: t('ui.sent.stamp'), link: true } : { text: t('ui.sent') };
    } catch {
      return waits;
    }
  }

  async function undo() {
    const { id } = last;
    const { item } = await api({ op: 'show', id });
    if (item.sent) {
      let j = null;
      try { j = await other('worker', 'show', String(item.sent)); } catch { /* the worker forgot it */ }
      if (j && !['pending_approval', 'queued', 'cancelled', 'failed'].includes(j.state)) throw new Error(t('ui.undo.late'));
      if (j && ['pending_approval', 'queued'].includes(j.state)) await other('worker', 'cancel', String(j.id));
    }
    await api({ op: 'undo', id });
    last = null;
    await loadList();
    await show(id);
  }

  // --- Start, news and the way out.

  // A file dropped beside a place must not take the browser away from the page.
  const guard = (e) => { if (e.dataTransfer?.types.includes('Files')) { e.preventDefault(); if (e.type === 'drop') toast(t('ui.drop.where'), true); } };
  root.addEventListener('dragover', guard);
  root.addEventListener('drop', guard);

  await Promise.all([loadList(), loadCards()]);
  drawList();
  // #/m/review/ID opens one item, #/m/review/project/NAME the first of a project.
  const [first, second] = location.hash.startsWith(HERE + '/') ? location.hash.slice(HERE.length + 1).split('/').map((p) => { try { return decodeURIComponent(p); } catch { return p; } }) : [];
  const wanted = waiting.find((x) => (first === 'project' ? x.project === second && x.state === 'open' : String(x.id) === first));
  if (wanted) await show(wanted.id); else await showNext();

  // News: the list always follows; the item on the right only when it is no longer the one shown.
  const look = async () => {
    await loadList();
    const now = cur && waiting.find((x) => x.id === cur.id);
    if (cur && now && now.round === cur.round) return;
    if (cur && now) return show(cur.id);
    if (cur || open().length) await showNext();
  };
  let busy = false;
  const news = async () => {
    if (busy || gone || document.hidden) return;
    busy = true;
    try { await look(); } catch { /* the next look tries again */ } finally { busy = false; }
  };
  let soon = 0;
  onEvents(() => { clearTimeout(soon); soon = setTimeout(news, 600); });
  const timer = setInterval(news, LIST_MS);
  return () => { gone = true; gen++; clearInterval(timer); clearTimeout(soon); drop(); };
}
