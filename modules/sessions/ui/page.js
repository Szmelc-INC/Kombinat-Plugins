// Conversations page: sessions on the left; on the right one conversation with its pictures in place
// and a box to write in at the bottom. Everything shown is data from somebody's conversations: it only
// ever becomes text nodes or canvas pixels. Writing goes through the worker module, as the panel's own
// actor (ctx.call), so the worker's rules and stamps decide; this page stamps nothing.
const MARKS = { waiting: 'needs', failed: 'failed', working: 'working', ready: 'idle', done: 'done', history: 'idle' };
const LIST_MS = 15000; // the list of sessions and of the worker's jobs
const LIVE_MS = 2000; // an open conversation, only while its agent works or a message of it waits
const THUMB_W = 480;
const THUMB_H = 320;
const ACTIVE = ['pending_approval', 'queued', 'running'];
const MINE = ['cli', 'web', 'tui', 'api']; // for a worker before 0.10.0, which does not say who may write on (reply)
// Refusals of the worker that have a plain text here; the others show its own reason.
const REFUSED = [[/ was queued by /, 'ui.refused.old'], [/ went on with this conversation|continues job \d+ already| is not finished/, 'ui.refused.later'],
  [/ is gone \(or was never saved\)$|the directory (?:of job \d+ changed|job \d+ ran in is gone)/, 'ui.refused.gone'], [/ is open right now/, 'ui.refused.open']];
// Why the worker (0.11.0) takes no message for a job that is not over.
const NO_TELL = ['actor', 'off', 'full', 'stopping', 'starting', 'settings', 'agent'];
const PLACES = ['cli', 'web', 'tui']; // where the human works from; only these are worth a hint at the setting

// turnsOf looks at the worker's jobs of one conversation: the last, the one a message would go on from, and
// who leads it when the human may only read: a module, an agent, or a place that is not on the human's list.
export function turnsOf(jobs, session) {
  const newest = (xs) => xs.reduce((a, b) => (b.id > a.id ? b : a));
  const turns = jobs.filter((j) => j.session === session);
  if (!turns.length) return null;
  const last = newest(turns);
  const ran = turns.filter((j) => j.started_at);
  const from = ran.length ? newest(ran) : null;
  const theirs = (j) => (j.reply ? j.reply.why === 'requester' : !MINE.includes(j.requested_by));
  // A last turn that never ran says nothing of the one the message goes on from.
  const leader = theirs(last) ? last : !ACTIVE.includes(last.state) && from && theirs(from) ? from : null;
  return { last, from, leader: leader?.requested_by ?? '' };
}

// What both the reader and the page write.
const firstLine = (s) => (s ?? '').trim().split('\n')[0].slice(0, 160);

// reader shows one conversation in `body` and reads on in it, for this page and for the web panel, which takes it from
// here for the agent of a step (DECISIONS.md 89 of Kombinat). ctx is that of this module; nothing here writes.
// open(id, waits) draws the last page; with waits a conversation that is not there yet is an empty one. follow(waits)
// draws what was added and answers whether it could look. below is a node that stays under the last entry; orders says
// that a program wrote the prompts, so that only what was told to the agent at work bears the human's name.
export function reader(ctx, body, { below = null, onEntries = () => {}, orders = false } = {}) {
  const { h, t, api, guarded, when } = ctx;
  const places = new WeakMap(); // picture element -> where its bytes are
  const talk = h('div.ses-talk', { role: 'log', 'aria-live': 'polite' });
  const plural = (base, n) => t(`${base}.${new Intl.PluralRules(ctx.lang === 'pl' ? 'pl' : 'en').select(n)}`, { count: n });
  let id = '';
  let gen = 0; // a slow answer never lands in a conversation that was left
  let end = 0;
  let busy = false;
  let tailOps = null; // the open block of operations at the end, which new ones join

  async function open(session, waits = false) {
    const mine = ++gen;
    id = session;
    end = 0;
    let page;
    try {
      page = await api({ op: 'page', id });
    } catch (err) {
      if (!waits) throw err;
      page = { entries: [], start: 0, end: 0, more: false }; // a new conversation whose agent has not written yet
    }
    if (mine !== gen) return;
    end = page.end;
    let start = page.start;
    tailOps = null;
    talk.replaceChildren();
    const more = h('button.btn.ses-older', { type: 'button', hidden: !page.more, onclick: guarded(async () => {
      const older = await api({ op: 'page', id: session, before: start });
      if (mine !== gen) return;
      const tall = body.scrollHeight;
      const keep = tailOps;
      const box = document.createDocumentFragment();
      tailOps = null;
      draw(session, older.entries, box);
      tailOps = keep;
      talk.prepend(box);
      start = older.start;
      more.hidden = !older.more;
      body.scrollTop += body.scrollHeight - tall;
    }) }, t('ui.older'));
    draw(session, page.entries, talk);
    body.replaceChildren(...[more, talk, below].filter(Boolean));
    if (page.entries.length === 0 && !page.more && !waits) talk.append(h('p.empty', {}, t('ui.silent')));
    body.scrollTop = body.scrollHeight;
  }

  // What was added since the last look; the view follows only when the human is at the end.
  async function follow(waits = false) {
    if (busy || !id) return false;
    const mine = gen;
    busy = true;
    try {
      let page;
      do {
        try {
          page = await api({ op: 'page', id, after: end });
        } catch (err) {
          if (waits && end === 0) return false; // not written yet
          throw err;
        }
        if (mine !== gen) return false;
        end = page.end;
        const atEnd = body.scrollHeight - body.scrollTop - body.clientHeight < 80;
        if (page.entries.length) talk.querySelector(':scope > p.empty')?.remove();
        draw(id, page.entries, talk);
        onEntries(page.entries);
        if (atEnd) body.scrollTop = body.scrollHeight;
      } while (page.more);
      return true;
    } finally {
      busy = false;
    }
  }

  function close() {
    gen++;
    id = '';
    viewer.close();
  }

  // Messages are bubbles, the human's on the right; a run of tool calls and results folds into one
  // block of operations, whose pictures stay visible below it.
  function draw(id, entries, into) {
    for (const e of entries) {
      if (e.kind === 'tool' || e.kind === 'result') {
        if (!tailOps) {
          tailOps = opsBlock();
          into.append(tailOps.el);
        }
        tailOps.add(id, e);
        continue;
      }
      tailOps = null;
      into.append(message(id, e));
    }
  }

  function message(id, e) {
    const time = e.at && h('time', {}, when(e.at).slice(5, 16));
    if (e.kind === 'interrupted') return h('p.ses-note', {}, t('ui.interrupted'));
    if (e.kind === 'summary') return h('details.ses-note.ses-summary', {}, h('summary', {}, t('ui.summary')), h('div.ses-text', {}, prose(e.text ?? '')));
    const who = e.kind === 'user' ? 'user' : 'agent';
    const box = h('div.ses-text', {}, prose(e.text ?? ''));
    const pics = (e.pictures ?? []).map((p) => picture(id, p));
    return h('article.ses-msg.ses-' + who, {},
      h('div.ses-who', {}, t('who.' + (orders && who === 'user' && !e.told ? 'order' : who)), time && ' · ', time),
      h('div.ses-bubble', {}, box, e.length ? wholeButton(id, e, (full) => box.replaceChildren(...prose(full))) : null,
        pics.length ? h('div.ses-strip', {}, pics) : null));
  }

  function opsBlock() {
    const rows = h('ol.ses-oplist');
    const strip = h('div.ses-strip');
    const label = h('span.ses-opsum');
    const det = h('details.ses-opgroup', {}, h('summary', {}, label), rows);
    const el = h('div.ses-ops', {}, det, strip);
    let calls = 0;
    let bad = 0;
    const names = [];
    const update = () => {
      label.replaceChildren(h('b', {}, plural('ui.ops', calls || rows.children.length)),
        names.length ? ` · ${names.slice(0, 4).join(', ')}${names.length > 4 ? '…' : ''}` : '',
        bad ? h('span.ses-bad', {}, ` · ${plural('ui.opsbad', bad)}`) : '');
      el.classList.toggle('ses-ops-bad', bad > 0);
      strip.hidden = strip.children.length === 0;
    };
    return {
      el,
      add(id, e) {
        if (e.kind === 'tool') {
          calls++;
          if (e.tool && !names.includes(e.tool)) names.push(e.tool);
        }
        if (e.failed) bad++;
        rows.append(op(id, e));
        for (const p of e.pictures ?? []) strip.append(picture(id, p));
        update();
      },
    };
  }

  function op(id, e) {
    const out = h('pre.out', {}, e.kind === 'tool' ? e.detail || e.text || '' : e.text || t('ui.quiet'));
    const line = e.kind === 'tool'
      ? [h('span.ses-tag', {}, e.tool || '?'), h('span.ses-optext', {}, firstLine(e.text))]
      : [h('span.ses-tag.ses-res', {}, e.failed ? t('ui.error') : '↳'), h('span.ses-optext', {}, firstLine(e.text) || t((e.pictures ?? []).length ? 'ui.picture' : 'ui.quiet'))];
    return h('li', {}, h('details.ses-op' + (e.failed ? '.ses-op-bad' : ''), {}, h('summary', {}, line), out,
      e.length ? wholeButton(id, e, (full) => { out.textContent = full; }) : null));
  }

  function wholeButton(id, e, put) {
    const b = h('button.btn.ghost', { type: 'button', onclick: guarded(async () => {
      put((await api({ op: 'text', id, offset: e.offset, block: e.block })).text);
      b.remove();
    }) }, t('ui.whole', { count: e.length }));
    return b;
  }

  // ---- pictures: drawn by themselves when they come near, a few at a time ----------------------
  // The page's security policy loads no pictures by address, so the bytes are drawn on a canvas.

  const near = new IntersectionObserver((seen) => {
    for (const x of seen) if (x.isIntersecting) { near.unobserve(x.target); waiting.push(x.target); pump(); }
  }, { root: body, rootMargin: '800px 0px' });
  const waiting = [];
  let loading = 0;

  function picture(id, p) {
    const el = h('button.ses-pic', { type: 'button', title: t('ui.picture.open'), 'aria-label': t('ui.picture.open'), onclick: () => viewer.show(el) },
      h('span.ses-picwait', {}, t('ui.picture')));
    places.set(el, { id, p });
    near.observe(el);
    return el;
  }

  function pump() {
    while (loading < 2 && waiting.length) {
      const el = waiting.shift();
      if (!el.isConnected) continue;
      loading++;
      thumb(el).finally(() => { loading--; pump(); });
    }
  }

  async function bitmap(place) {
    const got = await api({ op: 'picture', id: place.id, ...place.p });
    return createImageBitmap(new Blob([Uint8Array.from(atob(got.data), (c) => c.charCodeAt(0))], { type: got.type }));
  }

  async function thumb(el) {
    try {
      const bmp = await bitmap(places.get(el));
      const k = Math.min(1, THUMB_W / bmp.width, THUMB_H / bmp.height);
      const c = h('canvas', { width: Math.max(1, Math.round(bmp.width * k)), height: Math.max(1, Math.round(bmp.height * k)), 'aria-hidden': 'true' });
      c.getContext('2d').drawImage(bmp, 0, 0, c.width, c.height);
      el.dataset.size = `${bmp.width}×${bmp.height}`;
      el.title = `${t('ui.picture.open')} (${el.dataset.size})`;
      bmp.close();
      el.replaceChildren(c);
    } catch (err) {
      el.dataset.bad = '1';
      el.replaceChildren(h('span.ses-picwait.ses-bad', {}, t('ui.picture.bad', { why: err.message })));
    }
  }

  // The whole picture over the panel: fitted to the window or 1:1, the others of this conversation with the arrows.
  const viewer = (() => {
    let el = null;
    let all = [];
    let at = 0;
    let one = false;
    let turn = 0;
    const stage = h('div.ses-view-stage');
    const count = h('span');
    const size = h('span.mute');
    const scale = h('button.btn', { type: 'button', onclick: () => setOne(!one) });
    const keys = (e) => {
      if (!el) return;
      const go = { Escape: close, ArrowLeft: () => step(-1), ArrowRight: () => step(1) }[e.key];
      if (!go) return;
      e.preventDefault();
      e.stopImmediatePropagation();
      go();
    };
    const setOne = (v) => {
      one = v;
      el?.classList.toggle('one', one);
      el?.classList.toggle('fit', !one);
      scale.textContent = t(one ? 'ui.view.fit' : 'ui.view.one');
    };
    let drag = null;
    stage.addEventListener('pointerdown', (e) => { if (one && e.target.tagName === 'CANVAS') { drag = { x: e.clientX, y: e.clientY, l: stage.scrollLeft, t: stage.scrollTop, moved: false }; stage.setPointerCapture(e.pointerId); } });
    stage.addEventListener('pointermove', (e) => { if (!drag) return; const dx = e.clientX - drag.x; const dy = e.clientY - drag.y; if (Math.abs(dx) + Math.abs(dy) > 4) drag.moved = true; stage.scrollLeft = drag.l - dx; stage.scrollTop = drag.t - dy; });
    stage.addEventListener('pointerup', () => { setTimeout(() => { drag = null; }); });
    stage.addEventListener('click', (e) => {
      if (e.target === stage) return close();
      if (e.target.tagName === 'CANVAS' && !drag?.moved) setOne(!one);
    });
    async function draw() {
      const mine = ++turn;
      const place = places.get(all[at]);
      count.textContent = `${at + 1} / ${all.length}`;
      size.textContent = all[at].dataset.size ?? '';
      stage.replaceChildren(h('p.empty', {}, t('ui.loading')));
      try {
        const bmp = await bitmap(place); // the whole picture again, never the small one
        if (mine !== turn || !el) return bmp.close();
        const c = h('canvas', { width: bmp.width, height: bmp.height, role: 'img', 'aria-label': t('ui.picture') });
        c.getContext('2d').drawImage(bmp, 0, 0);
        size.textContent = `${bmp.width}×${bmp.height}`;
        bmp.close();
        stage.replaceChildren(c);
        stage.scrollTo(0, 0);
      } catch (err) {
        if (mine === turn) stage.replaceChildren(h('p.empty.ses-bad', {}, t('ui.picture.bad', { why: err.message })));
      }
    }
    function step(d) {
      if (all.length < 2) return;
      at = (at + d + all.length) % all.length;
      draw();
    }
    function show(pic) {
      all = [...talk.querySelectorAll('.ses-pic:not([data-bad])')];
      at = Math.max(0, all.indexOf(pic));
      if (!all.length) return;
      if (!el) {
        el = h('div.ses-view', { role: 'dialog', 'aria-modal': 'true', 'aria-label': t('ui.picture') },
          h('div.ses-view-bar', {}, count, size, h('span.grow'),
            h('button.btn', { type: 'button', 'aria-label': t('ui.view.prev'), title: '←', onclick: () => step(-1) }, '←'),
            h('button.btn', { type: 'button', 'aria-label': t('ui.view.next'), title: '→', onclick: () => step(1) }, '→'),
            scale, h('button.btn.ses-view-close', { type: 'button', 'aria-label': t('ui.view.close'), title: 'Esc', onclick: close }, '×')),
          stage);
        document.body.append(el);
        window.addEventListener('keydown', keys, true);
      }
      setOne(false);
      draw();
      el.querySelector('.ses-view-close').focus();
    }
    function close() {
      if (!el) return;
      turn++;
      window.removeEventListener('keydown', keys, true);
      el.remove();
      el = null;
      stage.replaceChildren();
      all[at]?.focus?.();
    }
    return { show, close };
  })();

  // A small part of Markdown, as nodes: fenced code, headings, lists, bold and inline code.
  function prose(text) {
    const out = [];
    let code = null;
    let para = [];
    let items = null;
    const flush = () => { if (para.length) out.push(h('p', {}, inline(para.join('\n')))); para = []; };
    const close = () => { if (items) out.push(items); items = null; };
    for (const l of text.split('\n')) {
      if (/^\s*```/.test(l)) {
        if (code) { out.push(h('pre.out', {}, code.join('\n'))); code = null; } else { flush(); close(); code = []; }
      } else if (code) code.push(l);
      else if (l.trim() === '') { flush(); close(); }
      else if (/^#{1,6}\s/.test(l)) { flush(); close(); out.push(h('h4', {}, inline(l.replace(/^#+\s+/, '')))); }
      else if (/^\s*([-*]|\d+\.)\s/.test(l)) {
        flush();
        const numbered = /^\s*\d+\./.test(l);
        if (!items || (items.tagName === 'OL') !== numbered) { close(); items = h(numbered ? 'ol' : 'ul'); }
        items.append(h('li', {}, inline(l.trim().replace(/^([-*]|\d+\.)\s+/, ''))));
      } else { close(); para.push(l); }
    }
    flush();
    close();
    if (code) out.push(h('pre.out', {}, code.join('\n')));
    return out;
  }
  const inline = (s) => s.split(/(\*\*[^*\n]+\*\*|`[^`\n]+`)/).map((x) => x.length > 4 && x.startsWith('**') && x.endsWith('**') ? h('b', {}, x.slice(2, -2))
    : x.length > 2 && x.startsWith('`') && x.endsWith('`') ? h('code', {}, x.slice(1, -1)) : x);

  return { open, follow, close, stop: () => { close(); near.disconnect(); }, prose, end: () => end };
}

export default async function mount(root, ctx) {
  const { h, t, api, status, panel, guarded, when, copyBox, onEvents, toast } = ctx;
  let running = [];
  let past = [];
  let lost = []; // conversations that were open and are gone, with the command that takes each up again
  let jobs = [];
  let registry = null;
  let workerWhy = typeof ctx.call === 'function' ? '' : t('ui.send.oldpanel');
  let open = null;
  let view = 'talk';
  let filter = '';
  let gen = 0; // a slow answer never lands in a view that was left
  let following = false; // an open conversation is read on only while its agent works
  let tracked = null; // the worker job of the last message sent here: {id, session, text}
  let letters = { job: 0, list: [] }; // what was written to the last job of the open conversation while it was not over
  const posting = new Set(); // conversations a message is on its way to
  const unfolded = new Set();

  const search = h('input.grow', { type: 'search', placeholder: t('ui.search'), 'aria-label': t('ui.search'), autocomplete: 'off', oninput: () => drawList() });
  const chips = h('div.ses-chips', { role: 'group', 'aria-label': t('ui.filter') });
  const fresh = h('button.btn.primary.ses-new', { type: 'button', onclick: guarded(() => startNew()) }, t('ui.new'));
  const list = h('div.ses-list');
  const main = h('div.ses-main');
  root.replaceChildren(h('div.ses', {}, h('section.ses-side', { 'aria-label': t('title') }, h('div.ses-tools', {}, h('div.ses-row', {}, search, fresh), chips), list), main));

  const everyone = () => [...running, ...past.filter((p) => !running.some((r) => r.id === p.id))];
  const matches = (s) => (!filter || s.status === filter) && search.value.trim().toLowerCase().split(/\s+/)
    .every((w) => `${s.title} ${s.project} ${s.dir} ${s.last_prompt ?? ''} ${s.reason ?? ''}`.toLowerCase().includes(w));

  // ---- the worker, as the panel's own actor ------------------------------------------------

  async function wk(...args) {
    const res = await ctx.call('worker', '--json', ...args);
    let doc = null;
    try { doc = JSON.parse(res.stdout); } catch { /* the reason is on stderr */ }
    // The reason is the last line; notes of the worker's log may stand before it.
    if (res.exit_code !== 0 || doc === null) throw new Error(firstLine((res.stderr || res.error || res.status || '').trim().split('\n').at(-1)).replace(/^worker:\s*/, ''));
    return doc;
  }

  async function loadJobs() {
    if (typeof ctx.call !== 'function') return;
    try {
      jobs = await wk('list', '--limit', '500');
      if (!registry) registry = await wk('registry');
      workerWhy = '';
    } catch (err) {
      jobs = [];
      workerWhy = t('ui.send.noworker', { why: err.message });
    }
  }

  // A conversation the worker keeps runs in a folder named by its id: name the worker instead.
  const byWorker = (s) => jobs.some((j) => j.session === s.id && !j.dir && !j.resumes);
  const where = (s) => (byWorker(s) ? t('ui.byworker') : s.project);
  const inRoot = (dir, roots) => roots.some((r) => dir === r || dir.startsWith(r.endsWith('/') ? r : r + '/'));

  // Who leads a conversation the human may not write in, and what to do instead.
  function theirs(who) {
    if (who === 'module:workflows') return { why: t('ui.send.workflows'), link: h('a.btn', { href: '#/m/workflows' }, t('ui.send.workflows.open')) };
    if (who.startsWith('module:')) return { why: t('ui.send.module', { who: who.slice(7) }) };
    return { why: t(PLACES.includes(who) ? 'ui.send.place' : 'ui.send.other', { who }) };
  }

  // How the human may write on in conversation s, or why not. Whether they may is the worker's word.
  function how(s) {
    if (workerWhy) return { why: workerWhy };
    const talk = turnsOf(jobs, s.id);
    if (talk) {
      const { last, from, leader } = talk;
      if (ACTIVE.includes(last.state)) {
        if (last.takes?.ok) return { wait: last, tell: last.takes.when, most: last.takes.max_bytes };
        const no = NO_TELL.includes(last.takes?.why) ? t('ui.tell.no.' + last.takes.why) : '';
        return { wait: last, more: no, ...(leader && theirs(leader)) };
      }
      if (leader) return theirs(leader);
      if (from) {
        if (from.reply && !from.reply.ok) return { why: t(from.reply.why === 'settings' ? 'ui.send.settings' : 'ui.refused.later') };
        const old = !from.reply; // a worker before 0.10.0: guess from the job
        return { args: ['--continue', String(from.id)], agent: from.agent,
          gated: old ? from.tier === 'exec' || !!from.dir || !!from.tools || !!from.resumes : !!from.reply.gated,
          until: old ? (!from.tools && Date.parse(from.stamp_until ?? '') > Date.now() ? from.stamp_until : null) : from.reply.until ?? null };
      }
      if (!last.resumes) return { why: t('ui.send.never') };
    }
    if (s.live && !(s.entrypoint ?? '').startsWith('sdk')) return { why: t(s.kind === 'background' ? 'ui.send.background' : 'ui.send.terminal', { pid: s.pid ?? '?' }), terminal: true };
    if (s.live) return { why: t('ui.send.program') };
    if (s.kind === 'background') return { why: t('ui.send.background', { pid: s.pid ?? '?' }) };
    const full = (registry?.agents ?? []).filter((a) => a.access === 'full' && a.found);
    const agent = full.find((a) => a.name.includes('claude')) ?? full[0];
    if (!s.local_dir) return { why: t('ui.send.nodir') };
    if (!agent) return { why: t('ui.send.noagent') };
    const wd = registry.workdir ?? {};
    if (!wd.allowed || !inRoot(s.local_dir, wd.roots ?? [])) return { why: t('ui.send.roots', { dir: s.local_dir }), setting: true };
    return { args: ['--resume', s.id, '--dir', s.local_dir], agent: agent.name, gated: true, resume: true };
  }

  // ---- the list ---------------------------------------------------------------------------

  function item(s) {
    return h('li', { 'aria-current': s.id === open?.id ? 'true' : null },
      h('button.ses-item', { type: 'button', onclick: guarded(() => choose(s)) },
        h('span.ses-title', {}, s.title),
        h('span.ses-meta', {}, s.status !== 'history' && status(MARKS[s.status] ?? 'idle', t('status.' + s.status)),
          h('span', {}, where(s)), s.since && h('time', {}, when(s.since).slice(5, 16))),
        s.reason && s.status !== 'done' && h('span.ses-why', {}, s.reason)));
  }

  // What was open and is gone. A closed window looks the same as a restarted computer, so the words
  // say only that it was open.
  function lostPart(items) {
    const hide = (id) => guarded(async () => {
      await api({ op: 'hide', id });
      await load(false);
    });
    return h('section.ses-lost', { 'aria-label': t('ui.lost') },
      h('header', {}, h('h3', {}, `${t('ui.lost')}\u00a0·\u00a0${items.length}`), h('button.btn.ghost', { type: 'button', onclick: hide('all') }, t('ui.lost.hideall'))),
      h('p.small.mute', {}, t('ui.lost.help')),
      h('ul', {}, items.map((s) => h('li', { 'aria-current': s.id === open?.id ? 'true' : null },
        h('button.ses-item', { type: 'button', onclick: guarded(() => choose(s, true)) }, h('span.ses-title', {}, s.title),
          h('span.ses-meta', {}, h('span', {}, `${s.project} · ${t(s.host === 'windows' ? 'ui.lost.windows' : 'ui.lost.linux')}`), h('time', {}, when(s.since).slice(5, 16)))),
        h('div.ses-again', {}, copyBox(s.resume), h('button.btn.ghost', { type: 'button', onclick: hide(s.id) }, t('ui.lost.hide')))))));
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
      const key = byWorker(s) ? '\u0000worker' : s.dir;
      if (!groups.has(key)) groups.set(key, []);
      groups.get(key).push(s);
    }
    const part = (key, items) => items.length > 0 && [h('h3', {}, `${t(key)} · ${items.length}`), h('ul', {}, items.map(item))];
    const searching = search.value.trim() !== '' || filter === 'history';
    const missing = filter ? [] : lost.filter(matches);
    list.replaceChildren(...[
      missing.length > 0 && lostPart(missing),
      part('ui.running', now.filter((s) => s.kind !== 'background')), part('ui.background', now.filter((s) => s.kind === 'background')),
      groups.size > 0 && [h('h3', {}, t('ui.history')), ...[...groups].map(([dir, items]) => h('details', {
        open: searching || unfolded.has(dir),
        ontoggle: (e) => { if (!searching) unfolded[e.target.open ? 'add' : 'delete'](dir); },
      }, h('summary', { title: dir.startsWith('\u0000') ? '' : dir }, `${where(items[0])} · ${items.length}`), h('ul', {}, items.map(item))))],
      now.length + groups.size + missing.length === 0 && h('p.empty', {}, t('ui.none')),
    ].flat().filter(Boolean));
  }

  async function load(withPast) {
    const [a, b] = await Promise.all([api({ op: 'list' }), withPast ? api({ op: 'history' }) : null, loadJobs()]);
    running = a.sessions;
    lost = a.lost ?? [];
    if (b) past = b.sessions;
    if (open) {
      const now = everyone().find((s) => s.id === open.id);
      if (now?.status === 'working' && book.end() > 0) following = true;
      if (now && (now.status !== open.status || now.title !== open.title)) { open = now; drawHead(); } else if (now) open = now;
      if (view === 'talk') drawCompose();
    }
    drawList();
  }

  // ---- one conversation -------------------------------------------------------------------

  const head = h('header.ses-head');
  const body = h('div.ses-body');
  const sending = h('div.ses-sending');
  const compose = h('div.ses-compose-box');
  const book = reader(ctx, body, { below: sending, onEntries: (entries) => {
    if (tracked && entries.some((e) => e.kind === 'user')) tracked.seen = true;
    drawSending();
  } });
  const { prose } = book;

  function drawHead() {
    head.replaceChildren(h('h2', {}, open.title), h('div.ses-headrow', {}, status(MARKS[open.status] ?? 'idle', t('status.' + open.status)),
      h('span.small.mute', {}, where(open)), h('div.ses-chips', { role: 'tablist' }, ['talk', 'files', 'facts'].map((v) => h('button', {
        type: 'button', role: 'tab', 'aria-selected': String(v === view), onclick: guarded(() => { view = v; return choose(open); }),
      }, t('ui.' + v))))));
  }

  async function choose(s, force = false) {
    const mine = ++gen;
    following = false;
    if (!force && open?.id !== s.id && !everyone().includes(s)) return;
    if (open?.id !== s.id) view = 'talk';
    if (tracked && tracked.session !== s.id) tracked = null;
    if (open?.id !== s.id) letters = { job: 0, list: [] };
    open = s;
    book.close();
    drawHead();
    drawList();
    body.replaceChildren(h('p.empty', {}, t('ui.loading')));
    compose.replaceChildren();
    main.replaceChildren(head, body, compose);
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
    await book.open(s.id, !!tracked);
    if (mine !== gen) return;
    following = s.status === 'working' || !!tracked;
    drawSending();
    drawCompose();
    body.scrollTop = body.scrollHeight;
    const last = turnsOf(jobs, s.id)?.last;
    if (!last?.told) return;
    const got = await wk('messages', String(last.id)).catch(() => null);
    if (got && mine === gen) keep(got);
  }

  async function follow() {
    if (!following || view !== 'talk' || !open) return;
    const mine = gen;
    const read = await book.follow(!!tracked);
    if (read && mine === gen) following = open.status === 'working' || !!tracked; // one more look after the work ended
  }

  // ---- writing ---------------------------------------------------------------------------

  // Messages to a job that works stand below the conversation with what became of each; once it is over, only those its
  // agent never got, to be sent again.
  function letterRows() {
    const over = !jobs.some((j) => j.id === letters.job && ACTIVE.includes(j.state));
    return letters.list.filter((m) => !over || m.state === 'unread').map((m) => h('div.ses-letter', { 'data-state': m.state }, h('p', {}, m.text),
      status({ read: 'done', unread: 'failed' }[m.state] ?? 'idle', t('ui.tell.' + m.state)),
      m.state === 'unread' && h('button.btn.ghost', { type: 'button', onclick: () => {
        const box = compose.querySelector('textarea');
        if (box && !box.readOnly) { box.value = [box.value.trim(), m.text].filter(Boolean).join('\n\n'); box.focus(); }
      } }, t('ui.tell.again'))));
  }

  function keep(doc) {
    letters = { job: doc.job ?? doc.id, list: doc.messages ?? [] };
    drawSending();
  }

  // The message sent last, until the conversation itself shows it, with what its job does.
  function drawSending() {
    if (!tracked) return sending.replaceChildren(...letterRows());
    const j = jobs.find((x) => x.id === tracked.id);
    const st = j?.state ?? 'queued';
    const bad = st === 'failed' || st === 'cancelled';
    const mark = { running: 'working', failed: 'failed', cancelled: 'failed', done: 'done' }[st] ?? 'needs';
    sending.replaceChildren(...[!tracked.seen && tracked.text && h('article.ses-msg.ses-user.ses-wait', {}, h('div.ses-who', {}, t('who.user')), h('div.ses-bubble', {}, h('div.ses-text', {}, prose(tracked.text)))),
      h('p.ses-state' + (bad ? '.ses-bad' : ''), {}, status(mark, t('ui.job.' + st)),
        st === 'pending_approval' && h('a.btn', { href: '#/m/approvals' }, t('ui.send.approve')),
        bad && j?.error && h('span', {}, firstLine(j.error))), ...letterRows()].filter(Boolean));
  }

  // refused says in plain words why a message did not go. The worker is asked again first: when the
  // conversation cannot go on any more, the reason is the one the box would show. The text stays typed.
  async function refused(s, err) {
    await loadJobs();
    const now = how(s);
    if (!now.args) throw new Error(now.why ?? t('ui.send.busy'));
    const plain = REFUSED.find(([re]) => re.test(err.message))?.[1];
    throw new Error(plain ? t(plain) : t('ui.refused', { why: err.message.replace(/^--[a-z-]+: /, '') }));
  }

  function drawCompose() {
    if (!open || view !== 'talk') return compose.replaceChildren();
    if (posting.has(open.id)) return; // its job may be on the list before the worker has answered
    const way = how(open);
    if (way.wait && (!tracked || tracked.id !== way.wait.id)) tracked = { id: way.wait.id, session: open.id, text: '', seen: true };
    const was = compose.querySelector('textarea');
    if (way.tell) return drawTell(way, was);
    if (!way.args) {
      const mine = way.wait && !way.why;
      const words = t(!mine ? 'ui.send.readonly' : way.wait.state === 'pending_approval' ? 'ui.send.stamp' : 'ui.send.waiting');
      const why = [way.why ?? t('ui.send.busy'), way.more].filter(Boolean).join(' ');
      if (compose.firstChild?.dataset.lock === words + why) return; // a text being copied keeps its selection
      // What was typed and not sent stays, to be copied or sent when the box opens again.
      const kept = was?.value.trim() ? h('textarea', { rows: 3, readOnly: true, value: was.value, 'aria-label': t('ui.send.kept') }) : null;
      compose.replaceChildren(h('div.ses-lock', { role: 'note', 'data-lock': words + why }, h('b', {}, words), ' ', why, way.link && h('p', {}, way.link),
        way.setting && h('p.small.mute', {}, t('ui.send.roots.how')),
        way.terminal && open.resume && h('p.small.mute', {}, t('ui.send.terminal.how'))),
      ...(kept ? [h('div.ses-compose', {}, h('p.ses-how', {}, t('ui.send.kept')), kept)] : []));
      return;
    }
    if (was && compose.firstChild?.dataset.how === way.args.join(' ')) return; // keep what is being typed
    const text = h('textarea', { rows: 3, placeholder: t('ui.send.placeholder'), 'aria-label': t('ui.send.placeholder'), value: was?.value ?? '' });
    const form = h('form.ses-compose', { 'data-how': way.args.join(' '), onsubmit: guarded(async () => {
      const said = text.value.trim();
      const s = open;
      if (!said || posting.has(s.id)) return;
      let j = null;
      posting.add(s.id);
      try {
        j = await wk('enqueue', way.agent, ...way.args, '--prompt', said).catch((err) => refused(s, err));
        text.value = '';
      } finally {
        posting.delete(s.id);
        if (!j) drawCompose();
      }
      jobs = [j, ...jobs.filter((x) => x.id !== j.id)];
      if (open?.id !== s.id) return; // another conversation was opened meanwhile
      tracked = { id: j.id, session: s.id, text: said, seen: false };
      following = true;
      drawSending();
      drawCompose();
      body.scrollTop = body.scrollHeight;
    }) },
    h('p.ses-how', {}, t(way.until ? 'ui.send.how.covered' : way.resume ? 'ui.send.how.resume' : way.gated ? 'ui.send.how.gated' : 'ui.send.how', { agent: way.agent, until: way.until ? new Date(way.until).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }) : '' })),
    text, h('button.btn.primary', { type: 'submit' }, t('ui.send')));
    setForm(form, text, was);
  }

  function setForm(form, text, was) {
    text.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); form.requestSubmit(); } });
    const typing = was && document.activeElement === was;
    const at = typing ? [was.selectionStart, was.selectionEnd] : null;
    compose.replaceChildren(form);
    if (typing) { text.focus(); text.setSelectionRange(...at); }
  }

  // The box of a job that is not over: its agent gets the message while it works, or with its prompt. The worker decides
  // again when it is sent; a message it does not take stays typed.
  function drawTell(way, was) {
    const sign = `tell ${way.wait.id} ${way.tell}`;
    if (was && compose.firstChild?.dataset.how === sign) return;
    const text = h('textarea', { rows: 3, placeholder: t('ui.send.placeholder'), 'aria-label': t('ui.send.placeholder'), value: was?.value ?? '' });
    const form = h('form.ses-compose', { 'data-how': sign, onsubmit: guarded(async () => {
      const said = text.value.trim();
      const s = open;
      if (!said || posting.has(s.id)) return;
      if (new TextEncoder().encode(said).length > way.most) throw new Error(t('ui.tell.long', { max: way.most }));
      posting.add(s.id);
      let sent = null;
      try {
        sent = await wk('tell', String(way.wait.id), '--stdin', { stdin: said });
        text.value = '';
      } catch (err) {
        await loadJobs();
        throw new Error(jobs.some((j) => j.id === way.wait.id && ACTIVE.includes(j.state)) ? t('ui.refused', { why: err.message }) : t('ui.tell.late'));
      } finally {
        posting.delete(s.id);
        if (!sent) drawCompose();
      }
      if (open?.id !== s.id) return;
      keep({ job: sent.job, messages: [...(letters.job === sent.job ? letters.list.filter((m) => m.id !== sent.message.id) : []), sent.message] });
      body.scrollTop = body.scrollHeight;
    }) }, h('p.ses-how', {}, t('ui.tell.' + way.tell, { agent: way.wait.agent })), text, h('button.btn.primary', { type: 'submit' }, t('ui.send')));
    setForm(form, text, was);
  }

  // A new conversation: the worker keeps it, so the next message continues it here.
  async function startNew() {
    if (workerWhy) throw new Error(workerWhy);
    await loadJobs();
    if (workerWhy) throw new Error(workerWhy);
    gen++;
    open = null;
    book.close();
    drawList();
    const agents = (registry?.agents ?? []).filter((a) => a.found);
    const pick = h('select', { 'aria-label': t('ui.new.agent') }, agents.map((a) => h('option', { value: a.name, selected: a.name === 'claude' }, `${a.name}${a.gated ? ' · ' + t('ui.new.gated') : ''}`)));
    const text = h('textarea', { rows: 6, placeholder: t('ui.send.placeholder'), 'aria-label': t('ui.send.placeholder') });
    const form = h('form.ses-compose.ses-first', { onsubmit: guarded(async () => {
      const said = text.value.trim();
      if (!said) return;
      const j = await wk('enqueue', pick.value, '--keep-session', '--prompt', said);
      tracked = { id: j.id, session: j.session, text: said, seen: false };
      jobs = [j, ...jobs.filter((x) => x.id !== j.id)];
      await choose({ id: j.session, title: j.title, status: 'working', project: '', dir: '', kind: 'history', live: false }, true);
    }) }, h('label', {}, t('ui.new.agent'), ' ', pick), h('p.ses-how', {}, t('ui.new.help')), text, h('button.btn.primary', { type: 'submit' }, t('ui.send')));
    text.addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); form.requestSubmit(); } });
    main.replaceChildren(h('header.ses-head', {}, h('h2', {}, t('ui.new'))), h('div.ses-body', {}, agents.length ? form : h('p.empty', {}, t('ui.send.noagent'))));
    text.focus();
  }

  // While a message of this page waits or runs, its job and the conversation are looked at often.
  async function live() {
    if (!open || view !== 'talk') return;
    if (tracked) {
      try {
        const j = await wk('show', String(tracked.id));
        jobs = [j, ...jobs.filter((x) => x.id !== j.id)];
        if (j.messages?.length) keep(j);
        if (!ACTIVE.includes(j.state)) {
          following = true;
          await follow();
          if (j.state === 'done') tracked = null;
          following = open.status === 'working';
          await load(true);
        }
      } catch { /* the next look tries again */ }
      drawSending();
      drawCompose();
    }
    await follow();
  }

  // ---- files and details ------------------------------------------------------------------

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
  if (workerWhy && typeof ctx.call === 'function') toast(workerWhy, true);
  onEvents(() => load(true).catch(() => {}));
  const seen = (fn) => () => { if (!document.hidden) fn().catch(() => {}); };
  const timers = [setInterval(seen(() => load(false)), LIST_MS), setInterval(seen(live), LIVE_MS)];
  return () => { gen++; open = null; book.stop(); timers.forEach(clearInterval); };
}
