// @ts-check
// A client of a studio agent, without a screen and without a connection. The
// agent's hub keeps a log of every JSON-RPC message between the agent and its
// clients (studio-agent share; the web page reads it from /api/stream). What
// a client shows is a function of that log: give each message to sent or
// received, draw what the fields hold when changed is called, and send what
// send is given.
//
// The shell (the page, a terminal) passes the hooks:
import { Conversation } from './conversation.js';
import { errText, kTokens, modelLabel, money, baseName, option } from './format.js';

/** @import { Option } from './format.js' */
/** @import { Part } from './conversation.js' */
/**
 * @typedef {object} Hooks
 * @property {(msg: any, key: string) => void} send adds a message to the log, and so to the agent. Clients that may
 *   each send the same message give it the same key, and the hub takes one.
 * @property {(method: string, params: any) => Promise<any>} call asks the agent something for this client alone: the
 *   answer comes back here and is not in the log. It rejects with the agent's error.
 * @property {() => void} changed something shown has changed.
 * @property {() => void} jump show the end of the conversation.
 * @property {(sid: string) => void} opened the main session is open.
 * @property {() => void} forget the session last open cannot be opened: do not come back to it.
 * @property {(session: string) => void} connect read a hub's log from its start: the one that holds the session, or a new one.
 * @property {(why: string) => void} ended the agent is of no use any more.
 * @property {(text: string) => void} alert say this outside any conversation.
 * @property {() => void} pick there is no session: let the user pick or start one.
 * @property {(text: string) => void} restore a steer was taken back: its text goes back to the input.
 * @property {() => void} settings the main session's settings were answered.
 * @property {() => void} context show what the context holds (contextReport).
 * @property {(all: boolean) => void} [jobs] open the jobs list (all includes finished jobs).
 */

/** A shell that exited can still have a process holding its output open.
 * @param {{ state?: string, draining?: boolean }} job
 */
export const jobActive = (job) => job.state === 'running' || !!job.draining;

/** The job's state in a few words. @param {{ state?: string, exit?: number, draining?: boolean }} job */
export function jobState(job) {
  const state = job.state === 'exited' ? 'exited ' + (job.exit ?? 0) : (job.state ?? '');
  return state + (job.draining ? ', a process it started still runs' : '');
}

/** The client's own commands. Any other /word goes to the agent as typed, which loads the skill of that name. */
export const commands = [
  { name: 'fork', hint: '[message]', description: 'Follow a side thought in a copy of this session' },
  { name: 'join', hint: '[what to bring]', description: 'Bring a fork back into main as a note' },
  { name: 'quit', description: 'In a fork: drop it and go back to main' },
  { name: 'main', description: 'Show the main session' },
  { name: 'compact', hint: '[note]', description: 'Compact the context now' },
  { name: 'context', description: 'What the context holds' },
  { name: 'recap', description: 'A sentence or two on what the session is doing' },
  { name: 'jobs', hint: '[all]', description: 'List background jobs (all: finished ones too)' },
  { name: 'background', description: 'Move the running commands to background jobs' },
  { name: 'clear', description: 'A new session in the same directory, with the same model and effort' },
  { name: 'model', hint: '[value] [keep]', description: 'Show or set the model; keep keeps the context as it is' },
  { name: 'effort', hint: '[value]', description: 'Show or set the effort' },
  { name: 'mcp', hint: '[server]', description: "The session's MCP servers, or the tools of one" },
  { name: 'undo', description: 'Put back the files the last turn changed (again: the turn before it)' },
];

// The commands that act on the main session, refused in a sub-agent's view.
const mainOnly = ['model', 'effort', 'context', 'mcp', 'compact', 'recap', 'undo', 'clear', 'fork', 'background'];
const onMain = 'this applies to the main session; /main switches back';

/** @param {any} id */
const keyOf = (id) => JSON.stringify(id);

// Said when the log lacks what an agent's hub sends at its start.
const oldAgent = 'This agent was started by an older studio-agent, which this page cannot open.\nEnd it with `studio-agent stop <session>` and open the session again.';

// Read is what a client knows from the log it has read.
class Read {
  live = false; // the log has been read up to where it was when opened
  inited = false; // the agent answered initialize
  /** What the agent says it can do. @type {any} */
  caps = {};
  canFork = false;
  sid = ''; // the main session
  isOpen = false; // its load or new was answered
  cwd = '';
  /** The session's sub-agents and forks. @type {any[]} */
  subs = [];
  /** Its background jobs. @type {any[]} */
  jobs = [];
  /** @type {{ name: string, description?: string, input?: { hint?: string } }[]} */
  skills = [];
  /** The requests in the log the agent has not answered yet. @type {Map<string, any>} */
  reqs = new Map();
  /** A setting's value when a change of it was sent, by the request's key. @type {Map<string, string>} */
  before = new Map();
  /** @type {Map<string, Conversation>} */
  views = new Map();
  shown = '';
  // The state each sub-agent was last seen in, to say in main when one
  // starts or ends; null until the first answer, which says nothing.
  /** @type {Map<string, string> | null} */
  seenSubs = null;
}

export class Client extends Read {
  /** @param {{ name: string, version: string }} info @param {Hooks} hooks */
  constructor(info, hooks) {
    super();
    this.info = info;
    this.hooks = hooks;
    /** Marks this client's own requests in the log: their ids start with it. */
    this.me = Math.random().toString(36).slice(2, 8);
    this.idSeq = 0;
    this.sendSeq = 0;
    this.steerSeq = 0;
    this.defaultCwd = '';
    // What this client is after once the agent answers: a session to open, or
    // a directory to start one in; and the session to show then.
    // settings: the model and effort a new session is given once it opens.
    this.want = { session: '', newCwd: '', show: '', settings: /** @type {Record<string, string> | null} */ (null) };
    this.connected = false;
    this.opening = false;
    this.detachedElsewhere = false;
    // What a session this client starts is given. Someone is typing: the
    // agent may ask before a destructive command.
    /** @type {Record<string, any>} */
    this.newMeta = { confirm: 'destructive', mode: 'interactive' };
    /** The MCP servers of the sessions it starts and forks. @type {any[]} */
    this.mcpServers = [];
    /** Set by the shell from the hub's hello: it does not do the shared steps itself. */
    this.oldHub = false;
    this.epoch = 0; // counts logs; what was asked under an older one is dropped
  }

  /** Forgets everything read, to read a log from its start. */
  reset() {
    this.epoch++;
    Object.assign(this, new Read());
  }

  // ---- conversations ---

  /** @param {string} sid */
  view(sid) {
    let v = this.views.get(sid);
    if (!v) this.views.set(sid, v = new Conversation(sid, () => sid === this.sid));
    return v;
  }
  /** The conversation on screen. */
  get cur() { return this.views.get(this.shown); }
  get main() { return this.view(this.sid); }

  /** @param {string} sid */
  show(sid) {
    this.shown = sid;
    this.view(sid);
    this.hooks.changed();
    this.hooks.jump();
  }

  // ---- sending ---

  /** @param {any} msg @param {string} [key] */
  send(msg, key) { this.hooks.send(msg, key || this.me + '-m' + (++this.sendSeq)); }

  /** @param {string} method @param {any} params @param {string} [key] */
  request(method, params, key) { this.send({ jsonrpc: '2.0', id: this.me + '-' + (++this.idSeq), method, params }, key); }

  /** @param {string} method @param {any} params */
  notify(method, params) { this.send({ jsonrpc: '2.0', method, params }); }

  /** @param {any} id */
  mine(id) { return typeof id === 'string' && id.startsWith(this.me + '-'); }

  /**
   * Sends what the user typed to the conversation on screen, or runs it when
   * it is one of the client's own commands.
   * @param {string} text @param {{ mimeType: string, data: string }[]} [images]
   */
  submit(text, images = []) {
    const v = this.cur;
    if (!v || (!images.length && this.command(text))) return;
    /** @type {Part[]} */
    const prompt = [];
    if (text) prompt.push({ type: 'text', text });
    for (const im of images) prompt.push({ type: 'image', mimeType: im.mimeType, data: im.data });
    /** @type {any} */
    const params = { sessionId: v.sid, prompt };
    if (v.busy) params._meta = { steer: true, steerId: this.me + '-s' + (++this.steerSeq) };
    this.request('session/prompt', params);
  }

  /** Ends the turn of the conversation on screen. */
  stop() { if (this.shown) this.notify('session/cancel', { sessionId: this.shown }); }

  /** Asks for a steer back. @param {string} sid @param {string} steerId */
  unsteer(sid, steerId) { this.request('_studio-agent/unsteer', { sessionId: sid, steerId }); }

  /** Answers a permission question. @param {string} key @param {string} optionId */
  answer(key, optionId) { this.send({ jsonrpc: '2.0', id: JSON.parse(key), result: { outcome: { outcome: 'selected', optionId } } }); }

  /**
   * Sets the main session's model or effort. A model change trims the
   * context to suit the new model unless keep.
   * @param {string} configId 'model' or 'effort' @param {string} value @param {boolean} [keep]
   */
  setOption(configId, value, keep = false) {
    /** @type {any} */
    const params = { sessionId: this.sid, configId, value };
    if (keep && configId === 'model') params._meta = { trim: false };
    this.request('session/set_config_option', params);
  }

  // ---- opening a session ---

  /** The log has been read up to where it was when it was opened. */
  caughtUp() {
    if (this.live) return;
    this.live = true;
    this.hooks.changed();
    this.hooks.jump();
    this.ensure();
  }

  // ensure does the next step toward what the client is after. The agent's
  // hub greets the agent and opens the session the agent holds, and the log
  // shows both; what is left to a client is to start a new session.
  ensure() {
    if (!this.live || this.opening) return;
    // A hub from before it did those steps: its clients did, and this one
    // does not know how.
    if (this.oldHub) { this.hooks.ended(oldAgent); return; }
    /** @param {string} m */
    const waiting = (m) => [...this.reqs.values()].some((r) => r.method === m);
    if (!this.inited) return;
    if (this.isOpen || waiting('session/load') || waiting('session/new')) return;
    if (this.want.session) this.hooks.alert('The agent has not opened session ' + this.want.session + '.');
    else if (this.want.newCwd) this.newSession(this.want.newCwd);
    else { this.hooks.changed(); this.hooks.pick(); }
  }

  /** @param {string} cwd */
  newSession(cwd) {
    this.opening = true;
    this.want.newCwd = '';
    this.request('session/new', { cwd, mcpServers: this.mcpServers, _meta: this.newMeta });
    this.opening = false;
  }

  /** Starts a session in cwd. Each has an agent of its own, so with one open a new hub is. @param {string} cwd */
  startNew(cwd) {
    this.want.newCwd = cwd;
    if (this.isOpen || !this.connected) this.hooks.connect('');
    else this.ensure();
  }

  /** @param {string} sid @param {any} r */
  opened(sid, r) {
    this.sid = sid;
    this.isOpen = true;
    this.want.session = sid;
    const v = this.view(sid);
    v.options = r.configOptions || [];
    const u = r._meta && r._meta.usage;
    if (u && !v.usage) v.usage = { used: u.used, size: u.size, cost: u.costUnknown ? null : { amount: u.costUSD } };
    v.endStream();
    v.ready = true;
    this.hooks.opened(sid);
    this.show(sid);
  }

  // ---- the log ---

  /** A message a client, this one or another, sent the agent. @param {any} msg */
  sent(msg) {
    if (msg.method === undefined) { // an answer to a question
      const chosen = msg.result && msg.result.outcome && msg.result.outcome.optionId;
      for (const v of this.views.values()) if (v.settle(keyOf(msg.id), chosen)) break;
      this.hooks.changed();
      return;
    }
    if (msg.id === undefined) return;
    this.reqs.set(keyOf(msg.id), msg);
    const p = msg.params || {};
    switch (msg.method) {
      case 'session/load': {
        // The conversation is replayed before the load is answered.
        this.sid = p.sessionId;
        this.isOpen = false;
        this.cwd = p.cwd || '';
        const old = this.views.get(p.sessionId);
        this.views.delete(p.sessionId);
        this.main.title = (p._meta && p._meta.title) || (old ? old.title : '');
        this.show(p.sessionId);
        break;
      }
      case 'session/prompt':
        this.view(p.sessionId).prompted(p.prompt || [], p._meta || {});
        if (this.mine(msg.id)) this.hooks.jump();
        break;
      case '_studio-agent/compact':
        this.view(p.sessionId).phase = 'compacting context';
        break;
      case '_studio-agent/join':
        this.view(p.sessionId).phase = 'writing a note for main';
        break;
      case '_studio-agent/undo':
        this.view(p.sessionId).phase = 'undoing';
        break;
      case '_studio-agent/run': {
        // A command the person runs is a turn of theirs: it shows as their
        // line, then as a command, and the session works until it ends.
        const v = this.view(p.sessionId);
        v.endStream();
        v.add({ kind: 'user', parts: [{ type: 'text', text: '!' + (p.command || '') }] });
        v.pending++;
        if (this.mine(msg.id)) this.hooks.jump();
        break;
      }
      case 'session/set_config_option': {
        const o = option(this.view(p.sessionId).options, p.configId);
        this.before.set(keyOf(msg.id), o ? String(o.currentValue ?? '') : '');
        break;
      }
    }
    this.hooks.changed();
  }

  /** A message from the agent. @param {any} msg */
  received(msg) {
    const p = msg.params || {};
    if (msg.method === undefined) {
      const req = this.reqs.get(keyOf(msg.id));
      if (!req) return;
      this.reqs.delete(keyOf(msg.id));
      const err = msg.error ? Object.assign(new Error(msg.error.message), { code: msg.error.code, data: msg.error.data }) : null;
      this.reply(req, msg.result || {}, err);
      this.hooks.changed();
      return;
    }
    if (msg.id !== undefined) {
      if (msg.method === 'session/request_permission') this.ask(msg.id, p);
      else if (this.live) this.send({ jsonrpc: '2.0', id: msg.id, error: { code: -32601, message: msg.method + ' is not supported by this client' } });
      return;
    }
    switch (msg.method) {
      case 'session/update': {
        const u = p.update || {};
        this.view(p.sessionId).update(u);
        if (u.sessionUpdate === 'available_commands_update' && p.sessionId === this.sid) this.skills = u.availableCommands || [];
        break;
      }
      case '_studio-agent/woken_turn':
        this.view(p.sessionId).wokenTurn(!!p.running);
        break;
      case '_studio-agent/status':
        this.view(p.sessionId).phase = p.status || '';
        break;
      case '_studio-agent/steered':
        for (const id of p.steerIds || []) for (const v of this.views.values()) v.steered(id);
        break;
      case '_studio-agent/detached':
        this.detachedElsewhere = true;
        break;
    }
    this.hooks.changed();
  }

  /** @param {any} id @param {any} p */
  ask(id, p) {
    this.view(p.sessionId).ask(keyOf(id), p);
    if (this.live && p.sessionId !== this.shown) this.show(p.sessionId); // it waits for an answer
    this.hooks.changed();
    if (this.live) this.hooks.jump();
  }

  /** The agent's answer to a request in the log. @param {any} req @param {any} r @param {any} err */
  reply(req, r, err) {
    const p = req.params || {}, own = this.mine(req.id);
    switch (req.method) {
      case 'initialize':
        if (err) { this.hooks.ended('The agent refused the connection:\n' + errText(err)); return; }
        this.inited = true;
        this.caps = Object.assign({}, (r.agentCapabilities || {})._meta, r._meta);
        this.canFork = !!((r.agentCapabilities || {}).sessionCapabilities || {}).fork;
        this.ensure();
        break;
      case 'session/load':
        if (err) {
          // This hub's agent has no session; start over with the list.
          this.hooks.forget();
          this.hooks.connect('');
          this.hooks.alert('Could not open the session:\n' + errText(err));
          return;
        }
        this.opened(p.sessionId, r);
        break;
      case 'session/new':
        if (err) { this.hooks.alert('Could not start a session:\n' + errText(err)); this.hooks.pick(); return; }
        this.cwd = p.cwd || '';
        this.opened(r.sessionId, r);
        if (own) this.keepSettings();
        break;
      case 'session/prompt': {
        const v = this.view(p.sessionId);
        // A steer's turn is the one already running.
        if (!p._meta || !p._meta.steer) v.promptDone(r, err ? errText(err) : undefined);
        else if (err) v.steerFailed(p._meta.steerId, errText(err));
        break;
      }
      case 'session/set_config_option': {
        const v = this.view(p.sessionId), from = this.before.get(keyOf(req.id)) || '';
        this.before.delete(keyOf(req.id));
        if (err) { v.note(errText(err), true); break; }
        v.options = r.configOptions || v.options;
        v.note(settingText(p, from, v.options, r._meta && r._meta.trim));
        this.hooks.settings();
        break;
      }
      case '_studio-agent/undo': {
        const v = this.view(p.sessionId);
        v.phase = '';
        v.note(err ? errText(err) : undoText(r), !!err);
        break;
      }
      case '_studio-agent/run': {
        const v = this.view(p.sessionId);
        v.pending = Math.max(0, v.pending - 1);
        v.turnEnded();
        if (err && err.code === -32601) v.note('this agent cannot run commands for you');
        else if (err) v.note(errText(err), true);
        break;
      }
      case '_studio-agent/compact': {
        const v = this.view(p.sessionId);
        v.phase = '';
        if (err) v.note(errText(err), true);
        else if (r.skipped) v.note('not compacted: ' + r.skipped);
        else {
          v.note('compacted: context ' + kTokens(r.before) + ' → ' + kTokens(r.after) + ' · ' + money(r.costUSD || 0));
          if (v.usage) v.usage.used = r.after;
        }
        break;
      }
      case '_studio-agent/unsteer': {
        const v = this.view(p.sessionId);
        if (err || !r.removed) {
          if (own) v.note('too late to take that back: the agent has read it');
          break;
        }
        const text = v.unsteer(p.steerId);
        if (own && text !== undefined) this.hooks.restore(text);
        break;
      }
      case 'session/fork':
        this.forked(req, r, err);
        break;
      case '_studio-agent/join':
        this.joined(req, r, err);
        break;
      case 'session/close': {
        const v = this.views.get(p.sessionId);
        if (!v || p.sessionId === this.sid) break;
        if (err) { v.note(errText(err), true); break; }
        v.over = true;
        this.subs = this.subs.filter((s) => s.sessionId !== p.sessionId);
        if (this.shown === p.sessionId) this.show(this.sid);
        break;
      }
    }
  }

  // ---- forks, sub-agents, jobs ---

  /** @param {string} message */
  fork(message) {
    if (!this.canFork) { this.main.note('this agent cannot fork a session'); return; }
    this.request('session/fork', {
      sessionId: this.sid, cwd: this.cwd, mcpServers: this.mcpServers,
      // then: the hub sends the fork its first prompt, the task, when it is made.
      _meta: { sideThread: true, asSub: !!this.caps.subs, task: message, then: message ? 'prompt' : undefined },
    });
  }

  /** @param {any} req @param {any} r @param {any} err */
  forked(req, r, err) {
    const p = req.params || {}, main = this.view(p.sessionId);
    if (err) { main.note('could not fork: ' + errText(err), true); return; }
    const task = (p._meta && p._meta.task) || '';
    const v = this.view(r.sessionId);
    v.fork = true;
    v.options = r.configOptions || [];
    v.usage = main.usage;
    v.info = { sessionId: r.sessionId, number: r._meta && r._meta.agentNumber, task: 'fork: ' + task, state: 'done' };
    v.copy(main);
    let text = v.name + ' started: forked from this conversation';
    if (r._meta && r._meta.forkedWhileBusy) text += ' (from its last completed step)';
    main.note(text);
    v.note('forked here; /join brings a note back to main, /quit drops this fork');
    if (!this.subs.some((s) => s.sessionId === r.sessionId)) this.subs.push(v.info);
    if (this.mine(req.id)) this.show(r.sessionId);
  }

  /** Brings the fork on screen, or the only open one, back into main. @param {string} keep */
  join(keep) {
    let v = this.cur;
    if (!v || !v.fork) {
      const open = [...this.views.values()].filter((x) => x.fork && !x.over);
      if (open.length !== 1) { (v || this.main).note(open.length ? open.length + ' forks are open: switch to one and /join there' : 'there is no fork to join'); return; }
      v = open[0];
    }
    if (v.busy) { v.note('this fork is working: /join when its turn ends'); return; }
    /** @type {any} */
    // then: the hub closes the fork once it is joined.
    const params = { sessionId: v.sid, parentSessionId: this.sid, _meta: { then: 'close' } };
    if (keep) params.note = keep;
    this.request('_studio-agent/join', params);
  }

  /** @param {any} req @param {any} r @param {any} err */
  joined(req, r, err) {
    const p = req.params || {}, v = this.view(p.sessionId);
    v.phase = '';
    if (err) { v.note('could not join: ' + errText(err), true); return; }
    if (r.skipped) this.main.note(v.name + ' added nothing; it has ended');
    else this.main.note(v.name + ' joined (' + money(r.costUSD || 0) + '):\n' + (r.summary || ''));
    if (this.shown === p.sessionId) this.show(this.sid);
  }

  /**
   * What the hub reads of the session for its clients: its sub-agents and
   * forks, and its jobs. It comes once the log is read and whenever it changes.
   * @param {{ subs?: any[], jobs?: any[] }} s
   */
  state(s) {
    if (!this.isOpen) return;
    this.gotSubs(s.subs || []);
    this.jobs = s.jobs || [];
    this.hooks.changed();
  }

  /** @param {any[]} subs */
  gotSubs(subs) {
    const first = !this.seenSubs, main = this.main;
    const seen = this.seenSubs = this.seenSubs || new Map();
    const list = [];
    for (const s of subs) {
      const v = this.view(s.sessionId);
      if (v.over) continue;
      v.info = s;
      if (s.fork) v.fork = true;
      list.push(s);
      const was = seen.get(s.sessionId);
      seen.set(s.sessionId, s.state);
      if (first || v.fork) continue;
      if (!was) main.note(v.name + ' started: ' + s.task);
      if (was === 'running' && s.state !== 'running') main.note(v.name + ' ' + s.state + ' · ' + s.turns + ' turns · ' + money(s.costUSD || 0));
    }
    // A fork leaves the agent's list when it is joined or closed.
    for (const v of this.views.values()) {
      if (v.fork && !v.over && v.sid !== this.sid && !list.some((s) => s.sessionId === v.sid) && v.info && !seen.has(v.sid)) list.push(v.info);
    }
    this.subs = list;
    if (this.want.show) {
      if (this.want.show !== this.sid && list.some((s) => s.sessionId === this.want.show)) this.show(this.want.show);
      this.want.show = '';
    }
  }

  // ---- the client's own commands ---

  /**
   * Runs one of the client's own commands, or a "!" line; false for any
   * other text.
   * @param {string} text
   */
  command(text) {
    const v = this.cur, main = this.main;
    const away = !!v && v.sid !== this.sid; // a sub-agent or a fork is on screen
    if (text.startsWith('!')) {
      if (away) v.note(onMain);
      else this.shellLine(text.slice(1).trim());
      this.hooks.changed();
      return true;
    }
    const m = /^\/(\w+)(?:\s+([\s\S]*))?$/.exec(text);
    if (!m || !commands.some((c) => c.name === m[1])) return false;
    const rest = (m[2] || '').trim();
    // A fork is joined from its own view; a sub-agent's view has none of these.
    if (away && (mainOnly.includes(m[1]) || (m[1] === 'join' && !v.fork))) {
      v.note(onMain);
      this.hooks.changed();
      return true;
    }
    switch (m[1]) {
      case 'fork': this.fork(rest); break;
      case 'join': this.join(rest); break;
      case 'quit':
        if (!v || !v.fork) (v || main).note('/quit drops a fork; this is not one');
        else { this.notify('session/cancel', { sessionId: v.sid }); this.request('session/close', { sessionId: v.sid }); }
        break;
      case 'main': this.show(this.sid); break;
      case 'compact':
        if (!this.caps.compact) main.note('this agent cannot compact its context');
        else if (main.busy) main.note('the session is working; compact when the turn ends');
        else this.request('_studio-agent/compact', rest ? { sessionId: this.sid, note: rest } : { sessionId: this.sid });
        break;
      case 'context':
        if (!this.caps.context) main.note('this agent does not report its context');
        else this.hooks.context();
        break;
      case 'recap': this.recap(); break;
      case 'background': this.background(); break;
      case 'jobs':
        if (rest && rest !== 'all') (v || main).note('usage: /jobs [all]');
        else this.hooks.jobs?.(rest === 'all');
        break;
      case 'clear':
        if (main.busy) main.note('the session is working; /clear when the turn ends');
        else {
          const o = main.options, model = option(o, 'model'), effort = option(o, 'effort');
          /** @type {Record<string, string>} */
          const keep = {};
          if (model && model.currentValue) keep.model = String(model.currentValue);
          if (effort && effort.currentValue) keep.effort = String(effort.currentValue);
          this.want.settings = keep;
          this.startNew(this.cwd);
        }
        break;
      case 'model': case 'effort': this.setting(m[1], rest); break;
      case 'mcp': this.mcp(rest); break;
      case 'undo':
        if (!this.caps.undo) main.note('this agent cannot undo');
        else if (main.busy || main.phase) main.note('the session is working; undo when the turn ends');
        else this.request('_studio-agent/undo', { sessionId: this.sid });
        break;
    }
    this.hooks.changed();
    return true;
  }

  /** Why the model or the effort cannot be changed now; '' when it can. @param {string} kind */
  settingRefusal(kind) {
    const main = this.main, o = option(main.options, kind);
    if (!o || !(o.options || []).length) return 'this agent has no ' + kind + ' option';
    if (main.busy) return 'the session is working; change the ' + kind + ' when the turn ends';
    return '';
  }

  /**
   * /model and /effort: with a value, sets it; without one, says what it is.
   * A model is named by its value, its id or the end of its name; "keep" after
   * it keeps the context as it is.
   * @param {string} kind @param {string} rest
   */
  setting(kind, rest) {
    const main = this.main, why = this.settingRefusal(kind);
    if (why) { main.note(why); return; }
    const o = /** @type {Option} */ (option(main.options, kind)), vals = o.options || [];
    const have = vals.map((x) => x.value).join(', ');
    if (!rest) { main.note(kind + ': ' + (kind === 'model' ? modelId(vals, String(o.currentValue)) : o.currentValue) + ' (have ' + have + ')'); return; }
    let arg = rest, keep = false;
    if (kind === 'model' && / keep$/.test(rest)) { arg = rest.slice(0, -5).trim(); keep = true; }
    const val = vals.find((x) => x.value === arg) ||
      (kind === 'model' ? vals.find((x) => modelId(vals, x.value) === arg || x.name.endsWith(': ' + arg)) : undefined);
    if (!val) { main.note('no ' + kind + ' "' + arg + '" (have ' + have + ')'); return; }
    this.setOption(kind, val.value, keep);
  }

  // keepSettings gives a session started by /clear the model and effort of
  // the one before, keeping its (empty) context.
  keepSettings() {
    const keep = this.want.settings;
    this.want.settings = null;
    if (!keep) return;
    for (const [kind, value] of Object.entries(keep)) {
      const o = option(this.main.options, kind);
      if (o && o.currentValue !== value && (o.options || []).some((x) => x.value === value)) this.setOption(kind, value, true);
    }
  }

  /**
   * A command the person types after "!", run by the agent in the session's
   * directory with no model call. Its output shows as a command; the model
   * reads it with the next message.
   * @param {string} command
   */
  shellLine(command) {
    const main = this.main;
    if (!command) main.note('type a command after !, for example !ls');
    else if (main.busy || main.phase) main.note('the session is working; run the command when it is done');
    else this.request('_studio-agent/run', { sessionId: this.sid, command });
  }

  /** The session's MCP servers, or with a name the tools of that one. @param {string} server */
  async mcp(server) {
    const v = this.main;
    try {
      const r = await this.hooks.call('_studio-agent/mcp', server ? { sessionId: this.sid, server } : { sessionId: this.sid });
      v.note(mcpText(r.servers || []));
    } catch (err) {
      v.note(errText(err), true);
    }
    this.hooks.changed();
  }

  async recap() {
    const v = this.main;
    if (!this.caps.recap) { v.note('this agent does not give recaps'); return; }
    const wait = v.note('asking for a recap…');
    try {
      const r = await this.hooks.call('_studio-agent/recap', { sessionId: this.sid, force: true });
      if (r.text) v.renote(wait, 'recap: ' + r.text);
      else if (r.skipped === 'busy') v.renote(wait, 'no recap while the agent works; /recap again when the turn ends');
      else v.renote(wait, r.skipped ? 'no recap: ' + r.skipped : 'nothing to recap yet');
    } catch (err) {
      v.renote(wait, 'recap failed: ' + errText(err), true);
    }
    this.hooks.changed();
  }

  async background() {
    const v = this.main;
    try {
      const r = await this.hooks.call('_studio-agent/background', { sessionId: this.sid });
      v.note(r.count ? r.count + ' running command' + (r.count === 1 ? ' is now a job' : 's are now jobs') : 'no command is running in the foreground');
    } catch (err) {
      v.note(errText(err), true);
    }
    this.hooks.changed();
  }

  /** The commands and skills that match a /word being typed; null when none is. @param {string} text */
  suggest(text) {
    const m = /^\/([\w:-]*)$/.exec(text);
    if (!m) return null;
    const typed = m[1].toLowerCase();
    /** @type {{ name: string, hint?: string, description?: string }[]} */
    const skills = this.skills.map((c) => ({ name: c.name, description: c.description, hint: c.input && c.input.hint && '[' + c.input.hint + ']' }));
    /** @param {{ name: string }} c */
    const starts = (c) => Number(c.name.toLowerCase().startsWith(typed));
    return [...commands, ...skills].filter((c) => c.name.toLowerCase().includes(typed)).sort((a, b) => starts(b) - starts(a));
  }

  // ---- what stands around the conversation ---

  /** The main session's name. */
  get title() {
    const main = this.views.get(this.sid);
    return main ? main.title || baseName(this.cwd) : '';
  }

  /** What the input is for now. */
  get placeholder() {
    const v = this.cur;
    if (!this.isOpen) return 'Pick or start a session';
    if (v && v.over) return 'This fork has ended';
    if (v && v.busy) return 'Steer the agent';
    return v && v.sid !== this.sid ? 'Message ' + v.name : 'Message the agent';
  }

  /** The conversation on screen takes a message. */
  get takes() { return this.connected && this.isOpen && !!this.cur && !this.cur.over; }

  /** The status line: what goes on, the model, and the numbers. */
  get status() {
    const v = this.cur, main = this.views.get(this.sid);
    const none = { model: '', numbers: /** @type {string[]} */ ([]), working: false };
    if (!this.connected) return { ...none, now: ['connecting…'] };
    if (!this.live) return { ...none, now: ['loading…'] };
    if (!this.isOpen || !v) return { ...none, now: ['no session'], working: !!v && !v.waits && (v.busy || !!v.phase) };
    const now = v.sid !== this.sid ? [v.name] : [];
    now.push(v.waits ? 'waiting for you' : v.phase ? v.phase + '…' : v.busy ? 'working…' : v.over ? 'ended' : 'ready');
    const numbers = [], u = v.usage;
    if (u && u.size) numbers.push(kTokens(u.used) + '/' + kTokens(u.size));
    if (u && u.cost) numbers.push(money(u.cost.amount));
    return {
      now, numbers,
      model: modelLabel(v.options.length ? v.options : main ? main.options : []),
      working: !v.waits && (v.busy || !!v.phase),
    };
  }

  /** What can be switched to or opened: main and its agents, the active jobs. */
  get chips() {
    const chips = [];
    const subs = this.subs.filter((s) => !this.view(s.sessionId).over);
    if (subs.length) {
      for (const v of [this.main, ...subs.map((s) => this.view(s.sessionId))]) {
        chips.push({ label: v.sid === this.sid ? 'main' : v.name, session: v.sid, on: this.shown === v.sid, busy: v.busy });
      }
    }
    for (const j of this.jobs.filter(jobActive)) chips.push({ label: 'job ' + j.id, job: j.id, on: false, busy: true });
    return chips;
  }

  /** The main session's settings; undefined when it has none. */
  get settings() {
    const main = this.views.get(this.sid);
    if (!this.isOpen || !main || !main.options.length) return undefined;
    return { model: option(main.options, 'model'), effort: option(main.options, 'effort'), locked: main.busy };
  }

  /** The sessions to pick from, the running ones first; with cwd, only those of that directory. @param {string} [cwd] */
  async sessions(cwd) {
    const l = await this.hooks.call('session/list', cwd ? { cwd } : {});
    /** @type {any[]} */
    const all = l.sessions || [];
    /** @param {any} s */
    const runs = (s) => !!(s._meta && s._meta.agent);
    return { running: all.filter(runs), saved: all.filter((s) => !runs(s)) };
  }

  /** One job with its output; undefined when it is gone. @param {string | number} id */
  async job(id) {
    const r = await this.hooks.call('_studio-agent/jobs', { sessionId: this.sid, details: true, output: true });
    return (r.details || []).find((/** @type {any} */ x) => String(x.id) === String(id));
  }

  /** The agent numbers its jobs. @param {string | number} id */
  stopJob(id) { return this.hooks.call('_studio-agent/job_stop', { sessionId: this.sid, id: /^\d+$/.test(String(id)) ? Number(id) : id }); }

  /** Archived text snapshots, fetched for one terminal viewer only.
   * @param {string} sid
   * @returns {Promise<{snapshots?: ({text: string, kind?: "user" | "agent" | "thought" | "call" | "result" | "note", fold?: "thinking" | "output", command?: string} | string)[][] | null, incomplete?: boolean}>} */
  async copyArchive(sid) {
    return this.hooks.call('_studio-agent/copy_archive', { sessionId: sid });
  }

  /** What the context holds: lines of a name and a value, the parts with their share of what is used. */
  async contextReport() {
    const c = await this.hooks.call('_studio-agent/context', { sessionId: this.sid });
    /** @type {{ name: string, value: string, share?: number }[]} */
    const rows = [
      { name: 'used', value: kTokens(c.used) + ' of ' + kTokens(c.limit) + ' tokens' },
      { name: 'warns at', value: kTokens(c.warnAt) },
      { name: 'compacts at', value: kTokens(c.compactAt) },
      { name: 'messages', value: String(c.messages || 0) },
      { name: 'compactions', value: String(c.compactions || 0) },
    ];
    /** @type {[string, any][]} */
    const parts = Object.entries(c.parts || {});
    parts.sort((a, b) => (b[1].tokens || 0) - (a[1].tokens || 0));
    for (const [name, p] of parts) rows.push({ name, value: kTokens(p.tokens), share: (p.tokens || 0) / Math.max(1, c.used) });
    return rows;
  }
}

/** A model's id: its name after the tier, without "claude-". @param {{ value: string, name: string }[]} vals @param {string} value */
function modelId(vals, value) {
  const v = vals.find((x) => x.value === value);
  if (!v) return value;
  const at = v.name.indexOf(': ');
  return (at < 0 ? v.name : v.name.slice(at + 2)).replace(/^claude-/, '');
}

/**
 * The note for a setting changed: from what to what, and what became of the
 * context.
 * @param {any} p the request's params @param {string} from @param {Option[]} options @param {any} trim
 */
function settingText(p, from, options, trim) {
  if (p.configId !== 'model') return p.configId + ': ' + (from ? from + ' → ' : '') + p.value;
  const vals = (option(options, 'model') || {}).options || [];
  let text = 'model: ' + (from ? modelId(vals, from) + ' → ' : '') + modelId(vals, p.value);
  if (p._meta && p._meta.trim === false) text += ' · context kept';
  else if (trim && trim.error) text += ' · trim failed: ' + trim.error;
  else if (trim && trim.skipped) text += ' · context kept';
  else if (trim && trim.before) text += ' · context ' + kTokens(trim.before) + ' → ' + kTokens(trim.after) + ' · ' + money(trim.costUSD || 0);
  if (trim && trim.handoff) text += ' · ' + trim.handoff;
  return text;
}

/** @param {{ files?: string[], request?: string, committed?: boolean, left?: number }} r */
function undoText(r) {
  const files = r.files || [], n = files.length;
  let text = 'undid the changes of “' + oneLine(r.request || '') + '” to ' + n + ' file' + (n === 1 ? '' : 's') + ':';
  for (const f of files.slice(0, 20)) text += '\n  ' + oneLine(f);
  if (n > 20) text += '\n  … ' + (n - 20) + ' more';
  if (r.committed) text += '\nThe commits of that turn are still in the history: the files now differ from them.';
  if (r.left) text += '\n/undo again goes back one more turn (' + r.left + ' left).';
  return text;
}

/** @param {any[]} servers */
function mcpText(servers) {
  if (!servers.length) return "this session has no MCP servers (the config's mcp_servers, or -mcp, give them)";
  let pending = false;
  const lines = [];
  for (const s of servers) {
    let line = s.name + ' · ' + s.transport + ' · ';
    if (s.state === 'started') line += 'started · ' + (s.tools || 0) + ' tool' + (s.tools === 1 ? '' : 's') + (s.error ? ' (' + s.error + ')' : '');
    else if (s.state === 'failed') line += 'failed: ' + s.error;
    else { line += 'not started yet'; pending = true; }
    lines.push(line);
    for (const t of s.toolList || []) {
      const d = oneLine(t.description || '');
      lines.push('  ' + t.name + (d ? ': ' + d : ''));
    }
  }
  if (pending) lines.push("servers start with the session's first prompt");
  return lines.join('\n');
}

/** @param {string} s */
const oneLine = (s) => s.split('\n')[0].trim();
