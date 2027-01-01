// Run by TestSharedClient (go test) with node, when there is one. The client
// is driven as the hub's log drives it, with no page and no agent.
import test from 'node:test';
import assert from 'node:assert/strict';
import { Client } from '../web/core/client.js';
import { diffLines } from '../web/core/diff.js';
import { foldRows } from '../web/core/fold.js';
import { Suggester } from '../web/core/suggest.js';

// rig is a client with the session main open. The hub puts what it sends in
// the log, as the real one does.
function rig({ open = true, answers = {} } = {}) {
  const sent = [], did = [];
  const hook = (name) => (...args) => { did.push([name, ...args]); };
  const c = new Client({ name: 'test', version: '1' }, {
    send(msg, key) { sent.push({ ...msg, key }); c.sent(msg); },
    call: async (method) => answers[method] || {},
    changed() {}, jump() {},
    ...Object.fromEntries(['opened', 'forget', 'connect', 'ended', 'alert', 'pick', 'restore', 'settings', 'context', 'jobs'].map((n) => [n, hook(n)])),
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

test('the model and the effort: set by value or name, with or without the context', () => {
  const r = rig();
  const opts = () => [
    { id: 'model', currentValue: 'strong', options: [{ value: 'strong', name: 'strong: claude-opus-5-5' }, { value: 'fast', name: 'fast: claude-haiku-5-5' }] },
    { id: 'effort', currentValue: 'high', options: [{ value: 'high', name: 'high' }, { value: 'low', name: 'low' }] },
  ];
  r.c.main.options = opts();
  r.c.submit('/model haiku-5-5');
  assert.deepEqual(r.last('session/set_config_option').params, { sessionId: 'main', configId: 'model', value: 'fast' });
  const after = opts();
  after[0].currentValue = 'fast';
  r.answer('session/set_config_option', { configOptions: after, _meta: { trim: { before: 212000, after: 38000, costUSD: 0.04 } } });
  assert.equal(r.c.main.entries.at(-1).text, 'model: opus-5-5 → haiku-5-5 · context 212k → 38k · $0.04');
  r.c.submit('/model strong keep');
  assert.deepEqual(r.last('session/set_config_option').params._meta, { trim: false });
  r.answer('session/set_config_option', { configOptions: opts() });
  assert.equal(r.c.main.entries.at(-1).text, 'model: haiku-5-5 → opus-5-5 · context kept');
  r.c.submit('/effort low');
  r.answer('session/set_config_option', {});
  assert.equal(r.c.main.entries.at(-1).text, 'effort: high → low');
  r.c.submit('/model gpt');
  assert.equal(r.c.main.entries.at(-1).text, 'no model "gpt" (have strong, fast)');
  r.c.submit('/effort');
  assert.equal(r.c.main.entries.at(-1).text, 'effort: high (have high, low)');
  r.c.submit('go');
  assert.equal(r.c.settingRefusal('model'), 'the session is working; change the model when the turn ends');
  r.c.main.options = [];
  assert.equal(r.c.settingRefusal('effort'), 'this agent has no effort option');
});

test('/clear starts the new session with the model and effort of the old one', () => {
  const r = rig();
  r.c.main.options = [{ id: 'model', currentValue: 'fast', options: [{ value: 'strong', name: 'strong: x' }, { value: 'fast', name: 'fast: y' }] }];
  r.c.submit('/clear');
  assert.deepEqual(r.did.at(-1), ['connect', '']);
  // The shell starts another agent; its hub greets it, and the client starts the session.
  r.c.reset();
  r.c.want.session = '';
  r.c.connected = true;
  r.hub('initialize', 'initialize', {});
  r.c.caughtUp();
  r.hubAnswer('initialize', { agentCapabilities: {} });
  r.answer('session/new', { sessionId: 'n', configOptions: [{ id: 'model', currentValue: 'strong', options: [{ value: 'strong', name: 'strong: x' }, { value: 'fast', name: 'fast: y' }] }] });
  assert.deepEqual(r.last('session/set_config_option').params, { sessionId: 'n', configId: 'model', value: 'fast', _meta: { trim: false } });
});

test('/undo puts back the last turn and says what it did', () => {
  const r = rig();
  r.c.submit('/undo');
  assert.equal(r.c.main.entries.at(-1).text, 'this agent cannot undo');
  r.c.caps.undo = true;
  r.c.submit('/undo');
  assert.deepEqual(r.last('_studio-agent/undo').params, { sessionId: 'main' });
  assert.equal(r.c.status.now[0], 'undoing…');
  r.answer('_studio-agent/undo', { files: ['a.go', 'b.go'], request: 'fix it\nplease', committed: true, left: 2 });
  assert.equal(r.c.main.entries.at(-1).text, 'undid the changes of “fix it” to 2 files:\n  a.go\n  b.go\n' +
    'The commits of that turn are still in the history: the files now differ from them.\n/undo again goes back one more turn (2 left).');
  assert.equal(r.c.status.now[0], 'ready');
});

test('/mcp lists the servers, and the tools of one', async () => {
  const r = rig({ answers: { '_studio-agent/mcp': { servers: [
    { name: 'gh', transport: 'stdio', state: 'started', tools: 1, toolList: [{ name: 'issues', description: 'List issues\nmore' }] },
    { name: 'web', transport: 'http', state: 'failed', error: 'refused' },
    { name: 'db', transport: 'stdio', state: 'pending' },
  ] } } });
  r.c.submit('/mcp gh');
  await tick();
  assert.equal(r.c.main.entries.at(-1).text, "gh · stdio · started · 1 tool\n  issues: List issues\nweb · http · failed: refused\ndb · stdio · not started yet\nservers start with the session's first prompt");
});

test('a ! line runs a command with no model call; the session works until it ends', () => {
  const r = rig();
  r.c.submit('!');
  assert.equal(r.c.main.entries.at(-1).text, 'type a command after !, for example !ls');
  r.c.submit('! ls -l');
  assert.deepEqual(r.last('_studio-agent/run').params, { sessionId: 'main', command: 'ls -l' });
  assert.equal(r.last('session/prompt'), undefined);
  assert.deepEqual(r.rows(), [r.rows()[0], 'user']);
  assert.equal(r.c.main.busy, true);
  r.call('own');
  r.c.submit('!pwd');
  assert.equal(r.c.main.entries.at(-1).text, 'the session is working; run the command when it is done');
  r.done('own');
  r.answer('_studio-agent/run', { output: 'x', exit: 0 });
  assert.equal(r.c.main.busy, false);
  // Their own command is not folded away when it ends.
  assert.equal(r.c.main.entries.find((e) => e.kind === 'call').folded, undefined);
  r.c.submit('!pwd');
  r.answer('_studio-agent/run', undefined, { code: -32601, message: 'method not found' });
  assert.equal(r.c.main.entries.at(-1).text, 'this agent cannot run commands for you');
});

test("in a sub-agent's view the session's commands are refused", () => {
  const r = rig();
  r.c.state({ subs: [{ sessionId: 'a', number: 1, state: 'running', task: 'A' }], jobs: [] });
  r.c.show('a');
  for (const t of ['/compact', '/model x', '!ls', '/join']) {
    r.c.submit(t);
    assert.equal(r.c.view('a').entries.at(-1).text, 'this applies to the main session; /main switches back', t);
  }
  assert.equal(r.last('_studio-agent/run'), undefined);
});

test('a job is found by its number, and stopped by it', async () => {
  const calls = [];
  const r = rig();
  r.c.hooks.call = async (method, params) => { calls.push([method, params]); return { details: [{ id: 3, state: 'running' }] }; };
  assert.equal((await r.c.job('3')).state, 'running');
  await r.c.stopJob('3');
  assert.deepEqual(calls.at(-1), ['_studio-agent/job_stop', { sessionId: 'main', id: 3 }]);
});

test('a diff shows what differs with three lines around it', () => {
  const lines = diffLines({ oldText: '1\n2\n3\n4\nold\n6', newText: '1\n2\n3\n4\nnew\n6' });
  assert.deepEqual(lines.map((l) => l.kind + ' ' + l.text), ['gap …', 'same 2', 'same 3', 'same 4', 'del old', 'add new', 'same 6']);
  assert.deepEqual(diffLines({ newText: 'a' }), [{ kind: 'add', text: 'a' }]);
});

test('a suggestion is asked for when a turn ends with a reply, and dropped by the next', async () => {
  const r = rig({ answers: { '_studio-agent/suggest': { text: ' run the tests ' } } });
  const s = new Suggester();
  let typed = '';
  const update = () => s.update(r.c, () => !typed, () => {});
  r.c.caps.suggest = true;
  update();
  const turn = async (end = () => r.text('done', 'm' + r.sent.length)) => {
    r.c.submit('go', []);
    update();
    end();
    r.answer('session/prompt', { stopReason: 'end_turn' });
    update();
    await tick();
  };
  await turn();
  assert.equal(s.for('main'), 'run the tests');
  r.c.submit('more', []);
  update();
  assert.equal(s.for('main'), '', 'a new turn drops it');
  r.answer('session/prompt', { stopReason: 'end_turn' });
  typed = 'half a message';
  update();
  await tick();
  assert.equal(s.for('main'), '', 'nothing is offered over typed text');
  typed = '';
  await turn(() => r.c.view('main').note('stopped'));
  assert.equal(s.for('main'), '', 'nor after a stopped turn');
});


test('only active jobs get chips, even before a finished job is acknowledged', () => {
  const { c } = rig();
  c.state({ jobs: [
    { id: 1, state: 'running' },
    { id: 2, state: 'exited', draining: true },
    { id: 3, state: 'exited', done: false },
    { id: 4, state: 'exited', done: true },
  ] });
  assert.deepEqual(c.chips.map(({ job, busy }) => [job, busy]), [[1, true], [2, true]]);
  c.state({ jobs: [{ id: 3, state: 'exited', done: false }] });
  assert.deepEqual(c.chips, []);
});

test('/jobs and /jobs all open local web views rather than sending prompts', () => {
  const { c, sent, did } = rig();
  assert.deepEqual(c.suggest('/job').map(({ name }) => name), ['jobs']);
  c.submit('/jobs');
  c.submit('/jobs all');
  assert.deepEqual(did.filter(([name]) => name === 'jobs'), [['jobs', false], ['jobs', true]]);
  assert.deepEqual(sent, []);
});

test('invalid /jobs arguments show usage in the current web view', () => {
  const { c, sent, did } = rig();
  c.state({ subs: [{ sessionId: 'a', number: 1, state: 'running', task: 'A' }], jobs: [] });
  c.show('a');
  c.submit('/jobs al');
  assert.equal(c.view('a').entries.at(-1)?.text, 'usage: /jobs [all]');
  assert.ok(!did.some(([name]) => name === 'jobs'));
  assert.deepEqual(sent, []);
});
