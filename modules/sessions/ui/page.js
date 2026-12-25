// Sessions page: what runs and what came before on the left, one conversation on the right.
// Everything shown is data from somebody's conversations: it only ever becomes text nodes.
const MARKS = { waiting: 'needs', failed: 'failed', working: 'working', ready: 'idle', done: 'done', history: 'idle' };
const LIST_MS = 30000;
const TALK_MS = 10000;

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, copyBox, onEvents } = ctx;
  let running = [];
  let past = [];
  let open = null;
  let view = 'talk';
  let filter = '';
  let gen = 0; // a slow answer never lands in a view that was left
  let end = 0;
  let talking = false;
  let following = false; // an open conversation is read on only while its agent works
  const unfolded = new Set();

  const search = h('input.grow', { type: 'search', placeholder: t('ui.search'), 'aria-label': t('ui.search'), autocomplete: 'off', oninput: () => drawList() });
  const chips = h('div.ses-chips', { role: 'group', 'aria-label': t('ui.filter') });
  const list = h('div.ses-list');
  const main = h('div.ses-main');
  root.replaceChildren(h('div.ses', {}, h('section.ses-side', { 'aria-label': t('title') }, h('div.ses-tools', {}, search, chips), list), main));

  const everyone = () => [...running, ...past.filter((p) => !running.some((r) => r.id === p.id))];
  const matches = (s) => (!filter || s.status === filter) && search.value.trim().toLowerCase().split(/\s+/)
    .every((w) => `${s.title} ${s.project} ${s.dir} ${s.last_prompt ?? ''} ${s.reason ?? ''}`.toLowerCase().includes(w));

  function item(s) {
    return h('li', { 'aria-current': s.id === open?.id ? 'true' : null },
      h('button.ses-item', { type: 'button', onclick: guarded(() => choose(s)) },
        h('span.ses-title', {}, s.title),
        h('span.ses-meta', {}, s.status !== 'history' && status(MARKS[s.status] ?? 'idle', t('status.' + s.status)),
          h('span', {}, s.project), s.since && h('time', {}, when(s.since).slice(5, 16))),
        s.reason && s.status !== 'done' && h('span.ses-why', {}, s.reason)));
  }

  // Only states that have sessions get a chip, with their number.
  function drawChips() {
    const all = everyone();
    const chip = (value, name, n) => h('button', { type: 'button', 'aria-pressed': String(filter === value), onclick: () => { filter = value; drawList(); } }, name, h('span', {}, String(n)));
    chips.replaceChildren(chip('', t('ui.all'), all.length), ...['waiting', 'working', 'ready', 'failed', 'done', 'history']
      .map((s) => [s, all.filter((x) => x.status === s).length]).filter(([s, n]) => n > 0 || s === filter).map(([s, n]) => chip(s, t('status.' + s), n)));
  }

  function drawList() {
    drawChips();
    const now = running.filter(matches);
    const groups = new Map();
    for (const s of past.filter((p) => !running.some((r) => r.id === p.id)).filter(matches)) {
      if (!groups.has(s.dir)) groups.set(s.dir, []);
      groups.get(s.dir).push(s);
    }
    const part = (key, items) => items.length > 0 && [h('h3', {}, `${t(key)} · ${items.length}`), h('ul', {}, items.map(item))];
    const searching = search.value.trim() !== '' || filter === 'history';
    list.replaceChildren(...[
      part('ui.running', now.filter((s) => s.kind !== 'background')), part('ui.background', now.filter((s) => s.kind === 'background')),
      groups.size > 0 && [h('h3', {}, t('ui.history')), ...[...groups].map(([dir, items]) => h('details', {
        open: searching || unfolded.has(dir),
        ontoggle: (e) => { if (!searching) unfolded[e.target.open ? 'add' : 'delete'](dir); },
      }, h('summary', { title: dir }, `${items[0].project} · ${items.length}`), h('ul', {}, items.map(item))))],
      now.length + groups.size === 0 && h('p.empty', {}, t('ui.none')),
    ].flat().filter(Boolean));
  }

  async function load(withPast) {
    const [a, b] = await Promise.all([api({ op: 'list' }), withPast ? api({ op: 'history' }) : null]);
    running = a.sessions;
    if (b) past = b.sessions;
    if (open) {
      const fresh = everyone().find((s) => s.id === open.id);
      if (fresh?.status === 'working' && end > 0) following = true;
      if (fresh && (fresh.status !== open.status || fresh.title !== open.title)) { open = fresh; drawHead(); } else if (fresh) open = fresh;
    }
    drawList();
  }

  const head = h('header.ses-head');
  const body = h('div.ses-body');

  function drawHead() {
    head.replaceChildren(h('h2', {}, open.title), h('div.ses-headrow', {}, status(MARKS[open.status] ?? 'idle', t('status.' + open.status)),
      h('span.small.mute', {}, open.project), h('div.ses-chips', { role: 'tablist' }, ['talk', 'files', 'facts'].map((v) => h('button', {
        type: 'button', role: 'tab', 'aria-selected': String(v === view), onclick: guarded(() => { view = v; return choose(open); }),
      }, t('ui.' + v))))));
  }

  async function choose(s) {
    const mine = ++gen;
    following = false;
    if (open?.id !== s.id && !everyone().includes(s)) return;
    open = s;
    drawHead();
    drawList();
    body.replaceChildren(h('p.empty', {}, t('ui.loading')));
    main.replaceChildren(head, body);
    try {
      await fill(s, mine);
    } catch (err) {
      if (mine === gen) body.replaceChildren(h('p.empty', {}, err.message));
    }
  }

  async function fill(s, mine) {
    if (view === 'facts') return body.replaceChildren(facts(s));
    if (view === 'files') {
      const { files } = await api({ op: 'files', id: s.id });
      if (mine === gen) body.replaceChildren(fileList(s.id, files));
      return;
    }
    const page = await api({ op: 'page', id: s.id });
    if (mine !== gen) return;
    end = page.end;
    following = s.status === 'working';
    let start = page.start;
    const more = h('button.btn', { type: 'button', hidden: !page.more, onclick: guarded(async () => {
      const older = await api({ op: 'page', id: s.id, before: start });
      if (mine !== gen) return;
      const tall = body.scrollHeight;
      more.after(...draw(s.id, older.entries));
      start = older.start;
      more.hidden = !older.more;
      body.scrollTop += body.scrollHeight - tall;
    }) }, t('ui.older'));
    body.replaceChildren(more, ...draw(s.id, page.entries));
    if (page.entries.length === 0 && !page.more) body.append(h('p.empty', {}, t('ui.silent')));
    body.scrollTop = body.scrollHeight;
  }

  // What was added since the last look; the view follows only when the human is at the end.
  async function follow() {
    if (talking || !following || view !== 'talk' || !open) return;
    const mine = gen;
    talking = true;
    try {
      let page;
      do {
        page = await api({ op: 'page', id: open.id, after: end });
        if (mine !== gen) return;
        end = page.end;
        following = open.status === 'working'; // one more look after the work ended
        const atEnd = body.scrollHeight - body.scrollTop - body.clientHeight < 80;
        body.append(...draw(open.id, page.entries));
        if (atEnd) body.scrollTop = body.scrollHeight;
      } while (page.more);
    } finally {
      talking = false;
    }
  }

  // A run of tool calls and results folds into one line, so the talk stays readable.
  function draw(id, entries) {
    const out = [];
    let tools = [];
    const flush = () => {
      const calls = tools.filter((e) => e.kind === 'tool');
      const names = [...new Set(calls.map((e) => e.tool))].slice(0, 4).join(', ');
      if (tools.length > 2) out.push(h('details.ses-group', {}, h('summary', {}, `${t('ui.tools', { count: calls.length })} ${names}`), drawEach(id, tools)));
      else out.push(...drawEach(id, tools));
      tools = [];
    };
    for (const e of entries) {
      if (e.kind === 'tool' || e.kind === 'result') { tools.push(e); continue; }
      flush();
      out.push(...drawEach(id, [e]));
    }
    flush();
    return out;
  }

  function drawEach(id, entries) {
    return entries.map((e) => {
      const time = e.at && h('time', {}, when(e.at).slice(5, 16));
      const pictures = (e.pictures ?? []).map((p) => pictureButton(id, p));
      const text = () => {
        const box = h('div.ses-text', {}, prose(e.text ?? ''));
        return e.length ? [box, wholeButton(id, e, (full) => box.replaceChildren(...prose(full)))] : [box];
      };
      if (e.kind === 'user' || e.kind === 'agent') {
        return h('article.ses-' + e.kind, {}, h('div.ses-who', {}, t('who.' + e.kind), ' ', time), ...text(), ...pictures);
      }
      if (e.kind === 'interrupted') return h('p.ses-note', {}, t('ui.interrupted'));
      if (e.kind === 'summary') return h('details.ses-tool', {}, h('summary', {}, t('ui.summary')), ...text());
      const out = h('pre.out', {}, e.kind === 'tool' ? e.detail || e.text || '' : e.text || t('ui.quiet'));
      return h('details.ses-tool' + (e.failed ? '.ses-failed' : ''), {},
        h('summary', {}, e.kind === 'tool' ? [h('b', {}, e.tool), ' ', e.text] : `↳ ${firstLine(e.text) || t(pictures.length ? 'ui.picture' : 'ui.quiet')}`),
        out, e.length && wholeButton(id, e, (full) => { out.textContent = full; }), ...pictures);
    });
  }

  const firstLine = (s) => (s ?? '').trim().split('\n')[0].slice(0, 160);

  function wholeButton(id, e, put) {
    const b = h('button.btn.ghost', { type: 'button', onclick: guarded(async () => {
      put((await api({ op: 'text', id, offset: e.offset, block: e.block })).text);
      b.remove();
    }) }, t('ui.whole', { count: e.length }));
    return b;
  }

  // The page's security policy loads no pictures by address, so the bytes are drawn on a canvas.
  function pictureButton(id, p) {
    const b = h('button.btn.ghost', { type: 'button', onclick: guarded(async () => {
      const got = await api({ op: 'picture', id, ...p });
      const bitmap = await createImageBitmap(new Blob([Uint8Array.from(atob(got.data), (c) => c.charCodeAt(0))], { type: got.type }));
      const canvas = h('canvas.ses-picture', { width: bitmap.width, height: bitmap.height, role: 'img', 'aria-label': t('ui.picture') });
      canvas.getContext('2d').drawImage(bitmap, 0, 0);
      b.replaceWith(canvas);
    }) }, t('ui.picture'));
    return b;
  }

  // A small part of Markdown, as nodes: fenced code, headings, lists, bold and inline code.
  function prose(text) {
    const out = [];
    let code = null;
    let para = [];
    const flush = () => { if (para.length) out.push(h('p', {}, inline(para.join('\n')))); para = []; };
    for (const l of text.split('\n')) {
      if (/^\s*```/.test(l)) {
        if (code) { out.push(h('pre.out', {}, code.join('\n'))); code = null; } else { flush(); code = []; }
      } else if (code) code.push(l);
      else if (l.trim() === '') flush();
      else if (/^#{1,6}\s/.test(l)) { flush(); out.push(h('h4', {}, inline(l.replace(/^#+\s+/, '')))); }
      else if (/^\s*([-*]|\d+\.)\s/.test(l)) { flush(); out.push(h('p.ses-li', {}, inline(l.trim().replace(/^[-*]\s/, '• ')))); }
      else para.push(l);
    }
    flush();
    if (code) out.push(h('pre.out', {}, code.join('\n')));
    return out;
  }
  const inline = (s) => s.split(/(\*\*[^*\n]+\*\*|`[^`\n]+`)/).map((x) => x.length > 4 && x.startsWith('**') && x.endsWith('**') ? h('b', {}, x.slice(2, -2))
    : x.length > 2 && x.startsWith('`') && x.endsWith('`') ? h('code', {}, x.slice(1, -1)) : x);

  function fileList(id, files) {
    if (files.length === 0) return h('p.empty', {}, t('ui.nofiles'));
    return h('ul.rows', {}, files.map((f) => {
      const box = h('div');
      return h('li', {}, h('button.btn.ghost.grow', { type: 'button', disabled: !f.exists, title: f.path, onclick: guarded(async () => {
        if (box.firstChild) return box.replaceChildren();
        const got = await api({ op: 'file', id, path: f.path });
        box.replaceChildren(h('pre.out', {}, got.binary ? t('ui.binary') : got.text), got.cut ? h('p.small.mute', {}, t('ui.cut')) : '');
      }) }, f.path), h('span.act', {}, f.exists ? t('ui.changes', { count: f.writes + f.edits }) : t('ui.gone')), h('time', {}, when(f.at).slice(5, 16)), box);
    }));
  }

  function facts(s) {
    const rows = { dir: s.dir, host: s.host, id: s.id, pid: s.pid, version: s.version, started: s.started_at && when(s.started_at), since: s.since && when(s.since), prompt: s.last_prompt, reason: s.reason };
    return h('div', {}, h('dl.facts', {}, Object.entries(rows).filter(([, v]) => v).flatMap(([k, v]) => [h('dt', {}, t('fact.' + k)), h('dd', {}, String(v))])),
      s.resume && panel(t('ui.resume'), h('div.body', {}, h('p.small.mute', {}, t(s.live && s.kind !== 'background' ? 'ui.resume.live' : 'ui.resume.help')), copyBox(s.resume))));
  }

  main.replaceChildren(h('p.empty', {}, t('ui.choose')));
  await load(true);
  onEvents(() => load(true).catch(() => {}));
  const seen = (fn) => () => { if (!document.hidden) fn().catch(() => {}); };
  const timers = [setInterval(seen(() => load(false)), LIST_MS), setInterval(seen(follow), TALK_MS)];
  return () => { gen++; open = null; timers.forEach(clearInterval); };
}
