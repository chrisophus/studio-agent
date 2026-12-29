// Run by TestSharedClient (go test) with node, when there is one. The client
// is driven as the hub's log drives it, with no page and no agent.
import test from 'node:test';
import assert from 'node:assert/strict';
import { Client } from '../web/core/client.js';
import { diffLines } from '../web/core/diff.js';
import { foldRows } from '../web/core/fold.js';

// rig is a client with the session main open. The hub puts what it sends in
// the log, as the real one does.
function rig({ open = true, answers = {} } = {}) {
  const sent = [], did = [];
  const hook = (name) => (...args) => { did.push([name, ...args]); };
  const c = new Client({ name: 'test', version: '1' }, {
    send(msg, key) { sent.push({ ...msg, key }); c.sent(msg); },
    call: async (method) => answers[method] || {},
    changed() {}, jump() {},
    ...Object.fromEntries(['opened', 'forget', 'connect', 'ended', 'alert', 'pick', 'restore', 'settings', 'context'].map((n) => [n, hook(n)])),
  });
  const r = {
    c, sent, did,
    say: (u, sid = 'main') => c.received({ method: 'session/update', params: { sessionId: sid, update: u } }),
    text: (text, messageId) => r.say({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text }, messageId }),
    think: (text) => r.say({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text } }),
    call: (id, status = 'in_progress') => r.say({ sessionUpdate: 'tool_call', toolCallId: id, status, rawInput: { command: 'ls' } }),
    done: (id, status = 'completed') => r.say({ sessionUpdate: 'tool_call_update', toolCallId: id, status }),
    last: (method) => sent.findLast((m) => m.method === method),
    answer: (method, result, error) => c.received({ id: r.last(method).id, result, error }),
    // hub is a message the agent's hub sent itself, and hubAnswer its answer.
    hub: (name, method, params) => c.sent({ id: 'hub:' + name, method, params }),
    hubAnswer: (name, result, error) => c.received({ id: 'hub:' + name, result, error }),
    // rows are the lines of a conversation: a fold as [its line].
    rows: (sid = 'main') => foldRows(c.view(sid).entries).map((x) => (x.fold ? [x.line] : x.entry.text ?? x.entry.kind)),
  };
  c.connected = true;
  if (open) {
    r.hub('initialize', 'initialize', {});
    c.caughtUp();
    r.hubAnswer('initialize', { agentCapabilities: { _meta: { subs: true, unsteer: true }, sessionCapabilities: { fork: {} } } });
    c.want.newCwd = '/p/proj';
    c.sent({ id: 'other', method: 'session/new', params: { cwd: '/p/proj' } });
    c.received({ id: 'other', result: { sessionId: 'main', configOptions: [{ id: 'model', currentValue: 'a', options: [{ value: 'a', name: 'strong: claude-opus' }] }] } });
  }
  return r;
}
const tick = () => new Promise((f) => setImmediate(f));

test('the hub opens the session: the client sends nothing, and reads it in the log', () => {
  const r = rig({ open: false });
  r.c.want.session = 's1';
  r.hub('initialize', 'initialize', {});
  r.hub('load:s1', 'session/load', { sessionId: 's1', cwd: '/its/own', mcpServers: [], _meta: { title: 'T' } });
  r.c.caughtUp();
  r.hubAnswer('initialize', { agentCapabilities: {} });
  r.hubAnswer('load:s1', {});
  assert.deepEqual(r.sent, []);
  assert.equal(r.c.title, 'T');
  assert.equal(r.c.cwd, '/its/own');
  assert.deepEqual(r.did, [['opened', 's1']]);
});

test('a load that fails starts over with the list', () => {
  const r = rig({ open: false });
  r.c.want.session = 'gone';
  r.hub('initialize', 'initialize', {});
  r.hub('load:gone', 'session/load', { sessionId: 'gone' });
  r.c.caughtUp();
  r.hubAnswer('initialize', {});
  r.hubAnswer('load:gone', undefined, { message: 'no such session' });
  assert.deepEqual(r.did, [['forget'], ['connect', ''], ['alert', 'Could not open the session:\nno such session']]);
});

test('with nothing to open the user picks', () => {
  const r = rig({ open: false });
  r.hub('initialize', 'initialize', {});
  r.c.caughtUp();
  r.hubAnswer('initialize', {});
  assert.deepEqual(r.did, [['pick']]);
});

test('a hub that does not do the shared steps is an older agent\'s: the client says so', () => {
  const r = rig({ open: false });
  r.c.oldHub = true;
  r.c.caughtUp();
  assert.deepEqual(r.sent, []);
  assert.match(r.did[0][1], /older studio-agent/);
});

test('commands, reasoning and answered questions fold; what works stays', () => {
  const r = rig();
  r.c.submit('go');
  r.think('hm');
  assert.deepEqual(r.rows(), ['user', 'hm']);
  r.call('1');
  r.call('2');
  assert.deepEqual(r.rows(), ['user', ['1 thought'], 'call', 'call']);
  r.done('2', 'failed');
  r.text('all done');
  assert.deepEqual(r.rows(), ['user', ['1 thought'], 'call', ['1 command (1 failed)'], 'all done']);
  r.done('1');
  assert.deepEqual(r.rows(), ['user', ['2 commands (1 failed), 1 thought'], 'all done']);
});

test('a command that fails after it was folded is counted as failed', () => {
  const r = rig();
  r.call('1');
  r.text('x');
  assert.deepEqual(r.rows(), [['1 command'], 'x']);
  r.done('1', 'failed');
  assert.deepEqual(r.rows(), [['1 command (1 failed)'], 'x']);
});

test('a command the user has open is not folded', () => {
  const r = rig();
  let open = true;
  r.c.main.held = () => open;
  r.call('1', 'completed');
  r.text('x');
  assert.deepEqual(r.rows(), ['call', 'x']);
  open = false;
  r.c.main.note('later');
  assert.deepEqual(r.rows(), [['1 command'], 'x', 'later']);
});

test('a note does not cut a reply in two', () => {
  const r = rig();
  r.text('one ', 'm1');
  r.c.main.note('job 1 ended');
  r.text('two', 'm1');
  r.text('next', 'm2');
  assert.deepEqual(r.rows(), ['one two', 'job 1 ended', 'next']);
});

test('an entry that did not change stays the same object', () => {
  const r = rig();
  r.text('a', 'm1');
  r.text('b', 'm2');
  const before = r.c.main.entries;
  assert.equal(r.c.main.entries, before);
  r.text('c', 'm2');
  assert.equal(r.c.main.entries[0], before[0]);
  assert.notEqual(r.c.main.entries[1], before[1]);
  assert.equal(before[1].text, 'b');
});

test('steers: read where the model read it, taken back, refused, or next', () => {
  const r = rig();
  r.c.submit('go');
  const steer = (t) => { r.c.submit(t); return r.last('session/prompt'); };
  const read = steer('read'), back = steer('back'), bad = steer('bad');
  steer('left');
  assert.equal(read.params._meta.steer, true);
  r.call('1');
  r.c.received({ method: '_studio-agent/steered', params: { steerIds: [read.params._meta.steerId] } });
  r.c.unsteer('main', back.params._meta.steerId);
  r.answer('_studio-agent/unsteer', { removed: true });
  assert.deepEqual(r.did.at(-1), ['restore', 'back']);
  r.c.received({ id: bad.id, error: { message: 'no' } });
  assert.equal(r.c.main.busy, true, "a steer's answer does not end the turn");
  const go = r.sent.find((m) => m.method === 'session/prompt');
  r.c.received({ id: go.id, result: { stopReason: 'cancelled' } });
  assert.equal(r.c.main.busy, false);
  assert.deepEqual(r.c.main.entries.map((e) => (e.kind === 'user' ? e.parts[0].text + ':' + e.steer : e.text ?? e.kind)),
    ['go:undefined', 'bad:failed', 'left:next', 'call', 'read:read', 'stopped']);
});

test('questions: answered here, and dropped when the turn ends', () => {
  const r = rig();
  r.c.submit('go');
  const ask = (id) => r.c.received({ id, method: 'session/request_permission', params: { sessionId: 'main', toolCall: { title: 'rm' }, options: [{ optionId: 'y', name: 'Allow once' }] } });
  ask(7);
  assert.deepEqual(r.c.status.now, ['waiting for you']);
  r.c.answer(r.c.main.entries.at(-1).key, 'y');
  assert.deepEqual(r.sent.at(-1).result, { outcome: { outcome: 'selected', optionId: 'y' } });
  assert.equal(r.sent.at(-1).id, 7);
  ask('8');
  r.answer('session/prompt', { stopReason: 'end_turn' });
  assert.deepEqual(r.c.main.entries.filter((e) => e.kind === 'perm').map((e) => e.answer), ['Answered: Allow once', 'Not answered.']);
});

test('a fork starts with the conversation, but not with what waits in main', () => {
  const r = rig();
  r.c.submit('go');
  r.text('reply');
  r.c.submit('a steer');
  r.c.received({ id: 1, method: 'session/request_permission', params: { sessionId: 'main', options: [] } });
  r.c.submit('/fork look here');
  r.answer('session/fork', { sessionId: 'f', _meta: { agentNumber: 2 } });
  assert.equal(r.c.shown, 'f');
  assert.deepEqual(r.rows('f').slice(0, 2), ['user', 'reply']);
  assert.equal(r.c.view('f').waits, false);
  // The hub is asked to send the fork its first prompt; the client reads it.
  assert.deepEqual(r.last('session/fork').params._meta, { sideThread: true, asSub: true, task: 'look here', then: 'prompt' });
  assert.equal(r.sent.filter((m) => m.method === 'session/prompt' && m.params.sessionId === 'f').length, 0);
  r.hub('task:f', 'session/prompt', { sessionId: 'f', prompt: [{ type: 'text', text: 'look here' }] });
  assert.deepEqual(r.rows('f').slice(-2), ['forked here; /join brings a note back to main, /quit drops this fork', 'user']);
  assert.deepEqual(r.c.chips.map((c) => c.label), ['main', 'agent 2']);
});

test('a join asks the hub to close the fork', () => {
  const r = rig();
  r.c.submit('/fork');
  r.answer('session/fork', { sessionId: 'f', _meta: { agentNumber: 1 } });
  r.c.submit('/join the gist');
  assert.deepEqual(r.last('_studio-agent/join').params, { sessionId: 'f', parentSessionId: 'main', _meta: { then: 'close' }, note: 'the gist' });
  r.answer('_studio-agent/join', { summary: 'S', costUSD: 0.5 });
  assert.equal(r.last('session/close'), undefined);
  r.hub('close:f', 'session/close', { sessionId: 'f' });
  r.hubAnswer('close:f', {});
  assert.equal(r.c.shown, 'main');
  assert.equal(r.c.main.entries.at(-1).text, 'agent 1 joined ($0.50):\nS');
  assert.deepEqual(r.c.chips, []);
});

test("sub-agents are told of in main, but not those there at the start", () => {
  const r = rig();
  const a = { sessionId: 'a', number: 1, state: 'running', task: 'A' };
  r.c.state({ subs: [a], jobs: [] });
  assert.deepEqual(r.rows(), []);
  r.c.state({ subs: [{ ...a, state: 'done', turns: 3, costUSD: 0.001 }, { sessionId: 'b', number: 2, state: 'running', task: 'B' }], jobs: [{ id: 1, state: 'running' }] });
  assert.equal(r.c.jobs[0].state, 'running');
  assert.deepEqual(r.rows(), ['agent 1 done · 3 turns · $0.0010', 'agent 2 started: B']);
});

test('the status, and what the input is for', () => {
  const r = rig();
  assert.equal(r.c.title, 'proj');
  assert.deepEqual(r.c.status, { now: ['ready'], model: 'opus', numbers: [], working: false });
  assert.equal(r.c.placeholder, 'Message the agent');
  r.c.submit('fix it\nplease');
  r.say({ sessionUpdate: 'usage_update', used: 12345, size: 200000, cost: { amount: 0.004 } });
  assert.deepEqual(r.c.status, { now: ['working…'], model: 'opus', numbers: ['12k/200k', '$0.0040'], working: true });
  assert.equal(r.c.title, 'fix it');
  assert.equal(r.c.placeholder, 'Steer the agent');
});

test('commands: its own run here, any other goes to the agent', () => {
  const r = rig();
  r.say({ sessionUpdate: 'available_commands_update', availableCommands: [{ name: 'review', input: { hint: 'pr' } }] });
  assert.deepEqual(r.c.suggest('/re').map((c) => c.name), ['recap', 'review']);
  assert.equal(r.c.suggest('hello'), null);
  r.c.submit('/compact');
  assert.equal(r.c.main.entries.at(-1).text, 'this agent cannot compact its context');
  r.c.submit('/clear');
  assert.deepEqual(r.did.at(-1), ['connect', '']);
  assert.equal(r.c.want.newCwd, '/p/proj');
  r.c.submit('/review 12');
  assert.equal(r.last('session/prompt').params.prompt[0].text, '/review 12');
});

test('a diff shows what differs with three lines around it', () => {
  const lines = diffLines({ oldText: '1\n2\n3\n4\nold\n6', newText: '1\n2\n3\n4\nnew\n6' });
  assert.deepEqual(lines.map((l) => l.kind + ' ' + l.text), ['gap …', 'same 2', 'same 3', 'same 4', 'del old', 'add new', 'same 6']);
  assert.deepEqual(diffLines({ newText: 'a' }), [{ kind: 'add', text: 'a' }]);
});
