// The conversations page in a made-up document: when there is a box to write in, what it says instead, and
// what becomes of a message on its way and of one that is refused.
import assert from 'node:assert/strict';
import { context, settle, timers, toasts, h } from './dom.mjs';

const { default: mount, reader, turnsOf } = await import(process.argv[2]);
let jobs = [];
let enqueue = null; // answers the next message
let tell = null; // answers the next message to a job that is not over
const calls = [];
const past = ['s1', 's2'].map((id) => ({ id, title: 'Talk ' + id, status: 'history', project: 'p', dir: '/p', kind: 'history', live: false }));
const api = async ({ op }) => ({ list: { sessions: [], lost: [] }, history: { sessions: past }, page: { entries: [], start: 0, end: 0, more: false } })[op];
const fine = (doc) => ({ status: 'ok', exit_code: 0, stdout: JSON.stringify(doc), stderr: '' });
const call = async (module, _json, cmd, ...args) => {
  assert.equal(module, 'worker');
  if (cmd === 'enqueue') { calls.push(args); return enqueue(); }
  if (cmd === 'tell') { calls.push(args); return tell(); }
  return fine(cmd === 'list' ? jobs : cmd === 'show' ? jobs.find((j) => j.id === Number(args[0])) : { agents: [], workdir: {} });
};
const root = h('div');
await mount(root, context({ api, call }));
await settle();
const [list, live] = timers;
const refresh = async () => { list(); live(); await settle(); };
const box = () => root.querySelector('.ses-compose-box');
const open = async (id) => { await root.querySelectorAll('button.ses-item').find((b) => b.textContent.includes(id)).fire('click'); await settle(); };
const show = async (...js) => { jobs = js; await refresh(); await open('s2'); await open('s1'); };
const job = (id, by, reply, more = {}) => ({ id, session: 's1', agent: 'a', tier: 'exec', requested_by: by, started_at: 'x', state: 'done', reply, ...more });
const ok = { ok: true, gated: true };
const no = (why) => ({ ok: false, why });
const unstarted = { state: 'cancelled', started_at: undefined };
const form = () => box().querySelector('form');
const type = (s) => { form().querySelector('textarea').value = s; };

// ---- a box only where the worker takes the message, and what stands there instead
await show(job(53, 'cli', ok));
assert.ok(form(), 'a job from the command line gets a box');
assert.match(box().textContent, /ui\.send\.how\.gated/, 'its first answer waits for an approval, and the box says so');
await show(job(53, 'web', { ok: true, until: '2030-01-01T00:00:00Z' }));
assert.match(box().textContent, /ui\.send\.how\.covered/);
await show(job(53, 'web', { ok: true }));
assert.match(box().textContent, /ui\.send\.how\{/, 'no approval needed');
for (const [text, ...js] of [
  [/ui\.send\.workflows/, job(1, 'module:workflows', no('requester'))],
  [/ui\.send\.workflows/, job(1, 'module:workflows', no('requester'), { state: 'running' })],
  [/ui\.send\.workflows/, job(1, 'module:workflows', no('requester'), { state: 'pending_approval', started_at: undefined })],
  [/ui\.send\.module\{"who":"assistant"\}/, job(1, 'module:assistant', no('requester'))],
  [/ui\.send\.other\{"who":"api"\}/, job(1, 'api', no('requester'))],
  [/ui\.send\.settings/, job(1, 'cli', no('settings'))],
  [/ui\.send\.place\{"who":"cli"\}/, job(2, 'web', no('unstarted'), unstarted), job(1, 'cli', no('requester'))],
  [/ui\.send\.module/, job(1, 'module:assistant')], // a worker before 0.10.0
]) {
  await show(...js);
  assert.equal(form(), null, `no box: ${text}`);
  assert.match(box().textContent, text);
  assert.match(box().textContent, /ui\.send\.readonly/);
}
await show(job(1, 'module:workflows', no('requester')));
assert.equal(box().querySelector('a').href, '#/m/workflows', 'the way to where remarks go');
await show(job(2, 'cli', no('unstarted'), unstarted), job(1, 'cli', ok));
assert.ok(form(), 'a turn that never ran leaves the one before it open');

// ---- a message on its way: its job is on the list before the worker answers
await show(job(1, 'cli', ok));
type('How long is it?');
let answer;
enqueue = () => new Promise((r) => { answer = r; });
const sent = form().fire('submit');
await settle();
await form().fire('submit');
assert.equal(calls.length, 1, 'pressed twice, sent once');
const two = job(2, 'web', no('active'), { state: 'pending_approval', started_at: undefined });
jobs = [two, job(1, 'cli', no('active'))];
await refresh();
assert.ok(form(), 'the box waits for the answer');
answer(fine(two));
await sent;
await refresh();
assert.deepEqual(calls.at(-1), ['a', '--continue', '1', '--prompt', 'How long is it?']);
assert.match(box().textContent, /ui\.send\.stamp/);
assert.doesNotMatch(root.textContent, /ui\.send\.kept/, 'a message that went is never called unsent');
assert.equal(box().querySelector('textarea'), null);
jobs = [{ ...two, state: 'done', started_at: 'x', reply: ok }, job(1, 'cli', no('later'))];
await refresh();
assert.equal(form().querySelector('textarea').value, '', 'the box opens empty');
assert.deepEqual(toasts, []);

// two on their way at once: the answer to one changes nothing for the other
const other = job(5, 'web', ok, { session: 's2' });
await show(job(1, 'cli', ok), other);
const answers = [];
enqueue = () => new Promise((r) => { answers.push(r); });
type('One');
const one = form().fire('submit');
await open('s2');
type('Two');
const second = form().fire('submit');
await settle();
jobs = [job(6, 'web', no('active'), { session: 's2', state: 'queued', started_at: undefined }), two, job(1, 'cli', no('active')), { ...other, reply: no('active') }];
answers[0](fine(two));
await one;
await refresh();
assert.equal(form().querySelector('textarea').value, 'Two', 'the other box still waits');
answers[1](fine(jobs[0]));
await second;
await refresh();
assert.match(box().textContent, /ui\.send\.waiting/);
assert.doesNotMatch(root.textContent, /ui\.send\.kept/);
assert.deepEqual(toasts, []);

// ---- a message refused: plain words, and the text stays
const refuse = (words) => { enqueue = async () => ({ status: 'error', exit_code: 4, stdout: '', stderr: `worker: a note of the log\nworker: ${words}\n` }); };
for (const [words, text] of [
  ['--continue: job 2 went on with this conversation after job 1: continue job 2', /^ui\.refused\.later$/],
  ['--continue: job 1 cannot be continued: claude.sh: the saved conversation 0 is gone (or was never saved)', /^ui\.refused\.gone$/],
  ['--continue: job 1 cannot be continued: signal: killed', /^ui\.refused\{"why":"job 1 cannot be continued: signal: killed"\}$/],
  ['--continue: job 1 was queued by cli, and only its requester may continue it (you are web)', /^ui\.refused\.old$/],
]) {
  await show(job(1, 'cli', ok));
  type('Still here');
  refuse(words);
  await form().fire('submit');
  assert.match(toasts.pop(), text);
  assert.equal(form().querySelector('textarea').value, 'Still here');
}
// refused because it may not go on any more: the box says why at once and keeps the text
jobs = [job(1, 'cli', no('requester'))];
await form().fire('submit');
assert.match(toasts.pop(), /^ui\.send\.place/);
assert.equal(form(), null);
const kept = box().querySelector('textarea');
assert.deepEqual([kept.value, kept.readOnly], ['Still here', true]);
assert.match(box().textContent, /ui\.send\.kept/);
await refresh();
assert.equal(box().querySelector('textarea'), kept, 'a refresh leaves the text alone while it is copied');
jobs = [job(1, 'cli', ok)];
await refresh();
assert.equal(form().querySelector('textarea').value, 'Still here', 'and gives it back when the box opens again');

// ---- a job that is not over: the same box reaches its agent, also one of a workflow, when the worker says so
const lines = () => root.querySelectorAll('div.ses-letter').map((x) => `${x.dataset.state}:${x.querySelector('p').textContent}`);
const busy = (state, takes, more = {}) => job(9, 'module:workflows', no('requester'), { state, takes, messages: [], ...more });
const now = { ok: true, when: 'now', max_bytes: 20 };
await show(busy('queued', { ok: true, when: 'start', max_bytes: 20 }, { started_at: undefined }));
assert.match(box().textContent, /ui\.tell\.start/, 'it waits: with its prompt');
type('Typed while it waited');
jobs = [busy('running', now)];
await refresh();
assert.match(box().textContent, /ui\.tell\.now/, 'it works: into the work');
assert.equal(form().querySelector('textarea').value, 'Typed while it waited', 'the text lives through the change');
type('Use larch');
const count = calls.length;
tell = async () => fine({ job: 9, message: { id: 1, state: 'sent', text: 'Use larch' }, when: 'now' });
await form().fire('submit');
assert.equal(calls.length, count + 1);
assert.deepEqual(calls.at(-1), ['9', '--stdin', { stdin: 'Use larch' }], 'to that job, and no new one');
assert.deepEqual([lines(), form().querySelector('textarea').value], [['sent:Use larch'], '']);
jobs = [busy('running', now, { messages: [{ id: 1, state: 'read', text: 'Use larch' }, { id: 2, state: 'sent', text: 'And <b>oil</b> it' }] })];
await refresh();
assert.deepEqual(lines(), ['read:Use larch', 'sent:And <b>oil</b> it']);
type('x'.repeat(21));
await form().fire('submit');
assert.match(toasts.pop(), /^ui\.tell\.long\{"max":20\}$/);
// it ended first: nothing is lost, neither what is typed nor what the agent never got
type('Too late');
tell = async () => { jobs = [job(9, 'web', ok, { messages: jobs[0].messages.map((m) => ({ ...m, state: m.id === 1 ? 'read' : 'unread' })) })]; return { status: 'error', exit_code: 4, stdout: '', stderr: 'worker: job 9 takes no message: it has ended' }; };
await form().fire('submit');
assert.equal(toasts.pop(), 'ui.tell.late');
await refresh();
assert.deepEqual(lines(), ['unread:And <b>oil</b> it'], 'only what the agent never got stays');
assert.match(box().textContent, /ui\.send\.how/, 'the box now goes on with the conversation');
await root.querySelector('div.ses-letter').querySelector('button').fire('click');
assert.equal(form().querySelector('textarea').value, 'Too late\n\nAnd <b>oil</b> it');
// where the worker takes none, the page says why
for (const why of ['actor', 'off', 'full', 'stopping', 'starting', 'settings', 'agent']) {
  await show(busy('running', no(why), { requested_by: 'web' }));
  assert.equal(form(), null);
  assert.match(box().textContent, new RegExp('ui\\.tell\\.no\\.' + why));
}

// ---- the reader alone, as the web panel takes it for a step: orders bear no human's name, what was told does
const shelf = h('div');
const book = reader(context({ api: async (q) => (q.after === undefined ? { entries: [{ kind: 'user', text: 'Order' }, { kind: 'agent', text: '<i>x</i>' }], start: 0, end: 5, more: false }
  : { entries: [{ kind: 'user', text: 'Mine', told: true }], start: 5, end: 9, more: false }) }), shelf, { orders: true });
await book.open('s9');
assert.match(shelf.textContent, /who\.order.*Order.*<i>x<\/i>/);
assert.equal(await book.follow(), true);
assert.match(shelf.textContent, /who\.user.*Mine/);
assert.equal(book.end(), 9);
book.stop();
assert.equal(await book.follow(), false, 'closed, it asks no more');

assert.equal(turnsOf(jobs, 'another'), null);
process.exit(0);
