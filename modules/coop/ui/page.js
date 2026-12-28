// Co-op page: the people you paired with on the left, one of them on the right with messages and shared goals.
// Names, messages and titles are text from another computer: they only ever become text nodes.
const STATES = ['open', 'doing', 'done', 'dropped'];
const SWITCHES = ['messages', 'their_agents', 'my_agents_read'];
const NEAR_MS = 3 * 60 * 1000; // a contact this fresh counts as connected

export default async function mount(root, ctx) {
  const { h, t, api, status, copyBox, guarded, when, toast, onEvents } = ctx;
  let state = { service: {}, peers: [], human: false };
  let open = ''; // the name of the person on the right, '' = the pairing view
  let gen = 0; // a slow answer never lands in a view that was left
  let redraw = async () => {};

  const list = h('ul.coop-list');
  const line = h('p.coop-service.small.mute', { role: 'status' });
  const main = h('div.coop-main');
  const pairing = h('button.btn', { type: 'button', onclick: guarded(() => showPairing()) }, t('ui.pair'));
  root.replaceChildren(h('div.coop', {}, h('section.coop-side', { 'aria-label': t('ui.people') }, h('div.coop-tools', {}, pairing, line), list), main));

  const button = (text, act, cls = 'btn') => h('button.' + cls, { type: 'button', onclick: guarded(act) }, text);
  const field = (label, input, help) => h('label.coop-field.small.mute', {}, label, input, help && h('span', {}, help));
  const groups = (print) => (print ?? '').match(/.{4}/g)?.join(' ') ?? '';
  const person = () => state.peers.find((p) => p.name === open);

  // What cannot be missed by accident asks once more, in place.
  function twice(text, sure, act) {
    let armed = false;
    const b = button(text, async () => {
      if (armed) return act();
      armed = true;
      b.textContent = sure;
      setTimeout(() => { armed = false; b.textContent = text; }, 5000);
    }, 'btn.danger');
    return b;
  }

  // --- the left side

  function mark(p) {
    if (p.problem) return status('failed', t('problem.' + p.problem).split(/[.:]/)[0]);
    if (!p.contact) return status('idle', t('ui.never'));
    if (Date.now() - Date.parse(p.contact) < NEAR_MS) return status('working', t('ui.connected'));
    return status('idle', t('ui.contact', { when: when(p.contact).slice(0, 16) }));
  }

  async function load() {
    state = await api({ op: 'status' });
    const s = state.service;
    pairing.hidden = !state.human;
    line.classList.toggle('coop-bad', !s.running || Boolean(s.problem));
    if (!s.running) line.textContent = t('ui.service.off');
    else if (s.problem) line.textContent = t('ui.service.port', { problem: s.problem });
    else line.textContent = s.listen ? t('ui.service.listens', { address: s.listen }) : t('ui.service.dials');
    list.replaceChildren(...state.peers.map((p) => h('li', { 'aria-current': p.name === open ? 'true' : null },
      h('button.coop-item', { type: 'button', onclick: guarded(() => showPeer(p.name)) }, h('span.coop-name', {}, p.name),
        h('span.coop-meta.small.mute', {}, mark(p), p.unread > 0 && status('needs', t('ui.unread', { count: p.unread })), p.waiting > 0 && h('span', {}, t('ui.waits', { count: p.waiting })))))));
    if (!state.peers.length) list.replaceChildren(h('li.empty', {}, t('ui.none')));
  }

  // --- pairing

  async function showPairing() {
    const mine = ++gen;
    open = '';
    redraw = async () => {};
    await load();
    if (mine !== gen) return;
    if (!state.human) {
      main.replaceChildren(h('div.coop-scroll', {}, h('p.coop-warn', {}, t('ui.barred')), h('p.empty', {}, t('ui.choose'))));
      return;
    }
    const own = await api({ op: 'card' });
    if (mine !== gen) return;
    const card = h('textarea.coop-card', { rows: 3, spellcheck: false, autocomplete: 'off', required: true });
    const name = h('input', { type: 'text', autocomplete: 'off', maxLength: 40, required: true });
    const address = h('input', { type: 'text', autocomplete: 'off', spellcheck: false });
    main.replaceChildren(h('div.coop-scroll', {}, h('h2', {}, t('ui.pair')), h('p.coop-lead', {}, t('ui.pair.how')),
      h('h3', {}, t('ui.card.mine')), copyBox(own.card), !own.card.includes('@') && h('p.small.mute', {}, t('ui.card.noaddress')),
      print('mine', own.fingerprint),
      h('form', { onsubmit: guarded(async () => {
        const got = await api({ op: 'pair', peer: name.value, card: card.value, address: address.value });
        toast(t('said.paired'));
        await showPeer(got.peer.name, true);
      }) }, field(t('ui.card.theirs'), card), field(t('ui.name'), name), field(t('ui.address'), address, t('ui.address.help')),
      h('div.coop-acts', {}, h('button.btn.primary', { type: 'submit' }, t('ui.pair.do'))))));
  }

  const print = (whose, fp) => h('div.coop-print', {}, h('span.small.mute', {}, t('ui.print.' + whose)), h('code', {}, groups(fp)));

  // --- one person

  async function showPeer(name, details = false) {
    const mine = ++gen;
    open = name;
    redraw = async () => {};
    await load();
    const p = person();
    if (mine !== gen || !p) return;
    const own = state.human ? await api({ op: 'card' }) : null;
    if (mine !== gen) return;

    const warn = h('p.coop-warn', { role: 'status' });
    const talk = h('div.coop-talk', { tabIndex: 0, role: 'log', 'aria-label': t('ui.messages') });
    const text = h('textarea', { rows: 3, placeholder: t('ui.write'), 'aria-label': t('ui.write'), maxLength: state.message_bytes });
    const goals = h('div.coop-goals');
    const title = h('input', { type: 'text', maxLength: 200, placeholder: t('ui.goal.new'), 'aria-label': t('ui.goal.new'), autocomplete: 'off', required: true });
    const send = guarded(async () => {
      if (!text.value.trim()) return;
      await api({ op: 'send', peer: name, text: text.value });
      text.value = '';
      await redraw(true);
    });
    const box = h('details.coop-more', { open: details }, h('summary', {}, t('ui.details')));
    const adding = h('form.coop-row', { onsubmit: guarded(async () => {
      await api({ op: 'goal-add', peer: name, title: title.value });
      title.value = '';
      await redraw();
    }) }, title, h('button.btn', { type: 'submit' }, t('ui.goal.add')));
    if (own) box.append(...settings(p, own));
    main.replaceChildren(h('header.coop-head', {}, h('h2', {}, name), warn, own && box), h('div.coop-both', {},
      h('section.coop-pane', { 'aria-label': t('ui.messages') }, h('h3', {}, t('ui.messages')), talk,
        state.may_send && h('form.coop-write', { onsubmit: send }, text, h('div.coop-row', {}, h('span.small.mute.coop-grow', {}, t('ui.leaves')), h('button.btn.primary', { type: 'submit' }, t('ui.send'))))),
      h('section.coop-pane', { 'aria-label': t('ui.goals') }, h('h3', {}, t('ui.goals')), state.may_send && adding, goals)));

    let older = []; // pages the human asked for, before the newest one
    let olderMore = false;
    let drawn = '';
    let ended = false; // whether ended goals are unfolded

    redraw = async (down = false) => {
      const now = person();
      if (!now || mine !== gen) return;
      const problem = now.problem ? t('problem.' + now.problem) : !now.contact && state.human && !now.address && state.service.running && !state.service.listen ? t('ui.noway', { name }) : '';
      warn.textContent = problem;
      warn.hidden = !problem;
      adding.hidden = now.allow.goals === 'off';
      let got;
      try {
        got = await Promise.all([api({ op: 'messages', peer: name }), api({ op: 'goals', peer: name })]);
      } catch (err) {
        if (mine === gen) talk.replaceChildren(h('p.empty', {}, err.message));
        return;
      }
      if (mine !== gen) return;
      const [page, { goals: all }] = got;
      const first = page.messages[0]?.n ?? 0;
      older = older.filter((m) => m.n < first);
      const said = JSON.stringify([older.length, page, all, now.allow.goals]);
      if (said === drawn) return;
      const bottom = down || !drawn || talk.scrollHeight - talk.scrollTop - talk.clientHeight < 60;
      drawn = said;
      const shown = [...older, ...page.messages];
      const more = older.length ? olderMore : page.more;
      const at = talk.scrollTop;
      talk.replaceChildren(more ? button(t('ui.older'), async () => {
        const before = await api({ op: 'messages', peer: name, before: shown[0].n });
        older = [...before.messages, ...older];
        olderMore = before.more;
        await redraw();
      }) : '', ...(shown.length ? shown.map(message) : [h('p.empty', {}, t('ui.nomessages'))]));
      talk.scrollTop = bottom ? talk.scrollHeight : at;
      drawGoals(now, all);
      const last = page.messages.findLast((m) => !m.mine && !m.read);
      if (last && state.human && !document.hidden) {
        await api({ op: 'seen', peer: name, n: last.n });
        await load();
      }
    };

    const by = (x) => (x.by === 'human' ? (x.mine ? t('ui.you') : name) : x.mine ? t('ui.agent.mine') : t('ui.agent.theirs', { name }));
    const message = (m) => h('article.coop-msg' + (m.mine ? '.mine' : '') + (m.by === 'human' ? '' : '.agent'), {},
      h('p.coop-meta.small.mute', {}, h('b', {}, by(m)), h('time', {}, when(m.written).slice(0, 16)), m.mine && h('span', {}, t('message.' + m.state, { why: m.why ? t('why.' + m.why) : '' }))),
      h('p.coop-text', {}, m.text));

    function drawGoals(now, all) {
      if (now.allow.goals === 'off') return goals.replaceChildren(h('p.empty', {}, t('ui.goals.off')));
      const change = (g, key) => guarded(async (e) => { await api({ op: 'goal-set', peer: name, goal: g.id, [key]: e.target.value }); await redraw(); });
      const pick = (g, key, options) => h('select', { 'aria-label': t('ui.goal.' + key) + ': ' + g.title, disabled: !state.may_send, onchange: change(g, key) }, options.map(([value, word]) => h('option', { value, selected: g[key] === value }, word)));
      const row = (g) => h('li' + (g.state === 'done' || g.state === 'dropped' ? '.ended' : ''), {}, h('span.coop-goal', {}, g.title),
        h('span.coop-row', {}, pick(g, 'state', STATES.map((s) => [s, t('state.' + s)])), pick(g, 'owner', [['', t('owner.none')], ['me', t('owner.me')], ['them', name]]),
          h('span.small.mute', {}, by(g), ' · ', when(g.changed).slice(0, 16), g.seq ? ' · ' + t('ui.goal.waits') : '', g.why ? ' · ' + t('message.refused', { why: t('why.' + g.why) }) : '')));
      const live = all.filter((g) => g.state === 'open' || g.state === 'doing');
      const past = all.filter((g) => !live.includes(g));
      return goals.replaceChildren(live.length || past.length ? h('ul', {}, live.map(row)) : h('p.empty', {}, t('ui.nogoals')),
        past.length ? h('details', { open: ended, ontoggle: (e) => { ended = e.target.open; } }, h('summary', {}, t('ui.goal.ended', { count: past.length })), h('ul', {}, past.map(row))) : '');
    }

    await redraw(true);
  }

  function settings(p, own) {
    const allow = async (key, value) => { await api({ op: 'allow', peer: p.name, key, value }); toast(t('said.saved')); await refresh(); };
    const address = h('input', { type: 'text', value: p.address ?? '', autocomplete: 'off', spellcheck: false });
    return [h('p.coop-lead.small', {}, t('ui.sees')), print('theirs', p.fingerprint), print('mine', own.fingerprint),
      ...SWITCHES.map((key) => h('label.coop-switch', {}, h('input', { type: 'checkbox', checked: p.allow[key], onchange: guarded((e) => allow(key, e.target.checked ? 'on' : 'off')) }), t('allow.' + key))),
      field(t('allow.goals'), h('select', { onchange: guarded((e) => allow('goals', e.target.value)) }, ['off', 'see', 'edit'].map((v) => h('option', { value: v, selected: p.allow.goals === v }, t('goals.' + v))))),
      h('form', { onsubmit: guarded(async () => { await api({ op: 'address', peer: p.name, address: address.value }); toast(t('said.saved')); await refresh(); }) },
        field(t('ui.address'), address, t('ui.address.help')),
        h('div.coop-acts', {}, h('button.btn', { type: 'submit' }, t('ui.save')),
          button(t('ui.connect'), async () => { try { await api({ op: 'sync', peer: p.name }); toast(t('said.connected')); } finally { await refresh(); } }),
          twice(t('ui.remove'), t('ui.remove.sure'), async () => { await api({ op: 'remove', peer: p.name }); toast(t('said.removed')); await showPairing(); })))];
  }

  async function refresh() {
    await load();
    await redraw();
  }

  await load();
  if (state.peers.length) await showPeer((state.peers.find((p) => p.unread) ?? state.peers[0]).name);
  else await showPairing();
  onEvents(() => refresh().catch(() => {}));
  const seen = () => { if (!document.hidden) refresh().catch(() => {}); };
  document.addEventListener('visibilitychange', seen);
  // A person who went away sends no event.
  const timer = setInterval(() => { if (!document.hidden) load().catch(() => {}); }, 60000);
  return () => { gen++; clearInterval(timer); document.removeEventListener('visibilitychange', seen); };
}
