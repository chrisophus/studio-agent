// @ts-check
// One session's conversation, the main session's, a sub-agent's or a fork's,
// as plain data. An entry that changes is replaced by a new object, so a
// client sees by identity what to draw again.
import { collapsedCommand } from './command.js';
import { foldKind } from './fold.js';

/** @import { Option } from './format.js' */
/** @typedef {{ type: 'text', text: string } | { type: 'image', mimeType: string, data: string }} Part */
/** @typedef {{ path: string, oldText?: string | null, newText?: string }} FileDiff */
/** @typedef {{ optionId: string, name: string, kind?: string }} Choice */
/**
 * steer says where a message sent during a turn is: 'queued' until the model
 * reads it, then 'read'; 'next' when the turn ended first, and 'failed'.
 * @typedef {{ id: number, folded?: boolean } & (
 *   | { kind: 'user', parts: Part[], steer?: 'queued' | 'read' | 'next' | 'failed', steerId?: string, error?: string }
 *   | { kind: 'agent', text: string }
 *   | { kind: 'thought', text: string }
 *   | { kind: 'call', callId: string, command: string, line: string, status?: 'running' | 'completed' | 'failed', output: string, diffs: FileDiff[] }
 *   | { kind: 'note', text: string, error: boolean }
 *   | { kind: 'perm', key: string, what: string, choices: Choice[], answer?: string }
 * )} Entry
 */

let seq = 0; // ids are unique among all conversations

/** The text of a message. @param {{ parts: Part[] }} e */
export const partsText = (e) => e.parts.map((p) => (p.type === 'text' ? p.text : '')).join('');

export class Conversation {
  /** @param {string} sid @param {() => boolean} isMain */
  constructor(sid, isMain) {
    this.sid = sid;
    this.isMain = isMain;
    this.title = '';
    /** Its load or new was answered. */
    this.ready = false;
    this.pending = 0; // prompts sent to it that the agent has not answered
    this.woken = false; // a turn the agent started itself is running
    this.phase = ''; // what the agent says it is doing between model calls
    /** @type {{ used: number, size: number, cost?: { amount: number } | null } | null} */
    this.usage = null;
    /** @type {Option[]} */
    this.options = [];
    /** What the agent says of it, when it is a sub-agent. @type {any} */
    this.info = null;
    this.fork = false;
    this.over = false;
    /** Says whether the user has this entry open: it is then not folded. @type {(e: Entry) => boolean} */
    this.held = () => false;
    /** Counts the changes to the entries. */
    this.version = 0;
    /** @type {Entry[]} */
    this.list = [];
    /** @type {{ version: number, entries: readonly Entry[] }} */
    this.shot = { version: 0, entries: [] };
    this.cur = 0; // the entry being streamed
    this.curKind = '';
    this.reply = 0; // the last reply with an id, and that id
    this.replyId = '';
  }

  /** The entries now; the same array until one changes. */
  get entries() {
    if (this.shot.version !== this.version) this.shot = { version: this.version, entries: this.list.slice() };
    return this.shot.entries;
  }

  get name() { return 'agent ' + ((this.info && this.info.number) || '?'); }
  get busy() { return this.pending > 0 || this.woken || (!!this.info && this.info.state === 'running' && !this.fork); }
  /** A question waits for the user. */
  get waits() { return this.list.some((e) => e.kind === 'perm' && e.answer === undefined); }

  /** Adds an entry and returns its id. @param {any} e an Entry without its id */
  add(e) {
    e.id = ++seq;
    this.list.push(e);
    this.version++;
    this.fold(e.id);
    return e.id;
  }

  /** @param {number} at @param {object} patch */
  patch(at, patch) {
    if (at < 0) return;
    this.list[at] = /** @type {Entry} */ ({ ...this.list[at], ...patch });
    this.version++;
  }

  /** @param {number} id */
  at(id) { return this.list.findLastIndex((e) => e.id === id); }

  endStream() { this.cur = 0; this.curKind = ''; }

  /**
   * Folds the finished commands and reasoning; what is folded stays so. What
   * stays out: the entry just added, a command that runs, the newest entry of
   * a turn at work, the user's own command, and one the user has open.
   * @param {number} [added]
   */
  fold(added) {
    // A sub-agent's conversation can fill before the agent says whether it works.
    const busy = this.busy || (!this.isMain() && !this.info);
    const newest = busy && this.list.findLast((e) => !(e.kind === 'user' && (e.steer === 'queued' || e.steer === 'next')));
    this.list.forEach((e, i) => {
      if (e.folded || !foldKind(e) || e.id === added || e.id === this.cur || e === newest) return;
      if (e.kind === 'call' && ((busy && e.status === 'running') || this.held(e))) return;
      // The user's own command (a ! line) is theirs to read: it stays, like a prompt.
      const before = this.list[i - 1];
      if (e.kind === 'call' && before && before.kind === 'user' && partsText(before).startsWith('!')) return;
      this.patch(i, { folded: true });
    });
  }

  /** @param {string} text @param {boolean} [error] */
  note(text, error = false) {
    this.endStream();
    return this.add({ kind: 'note', text, error });
  }

  /** Rewords a note. @param {number} id @param {string} text @param {boolean} [error] */
  renote(id, text, error = false) { this.patch(this.at(id), { text, error }); }

  // ---- what the agent says ---

  /** @param {any} u an ACP session update */
  update(u) {
    const text = u.content && u.content.type === 'text' ? u.content.text : undefined;
    switch (u.sessionUpdate) {
      case 'user_message_chunk': {
        if (this.curKind !== 'user') {
          this.endStream();
          this.cur = this.add({ kind: 'user', parts: [] });
          this.curKind = 'user';
        }
        const at = this.at(this.cur), e = this.list[at];
        if (e && e.kind === 'user') this.patch(at, { parts: e.parts.concat(known([u.content])) });
        break;
      }
      case 'agent_message_chunk':
        if (text !== undefined) this.stream('agent', text, u.messageId);
        break;
      case 'agent_thought_chunk':
        if (text !== undefined) this.stream('thought', text);
        break;
      case 'tool_call': {
        this.endStream();
        const command = (u.rawInput && u.rawInput.command) || '';
        this.add({
          kind: 'call', callId: u.toolCallId, command, line: command ? collapsedCommand(command) : u.title || 'command',
          output: '', diffs: [], ...progress(u),
        });
        break;
      }
      case 'tool_call_update':
        // An id may come again in a later turn: the newest is meant.
        this.called(this.list.findLastIndex((e) => e.kind === 'call' && e.callId === u.toolCallId), u);
        break;
      case 'usage_update':
        this.usage = u;
        break;
      case 'config_option_update':
        this.options = u.configOptions || this.options;
        break;
    }
  }

  /** @param {number} at @param {any} u */
  called(at, u) {
    if (at < 0) return;
    this.patch(at, progress(u));
    if (u.status) this.fold(); // one of several that ran at once may have ended
  }

  /**
   * Adds text to the reply or the reasoning being written. A reply with an id
   * is found by it, so a note added while it is written does not cut it in
   * two, and the next reply starts an entry of its own.
   * @param {'agent' | 'thought'} kind @param {string} text @param {string} [id]
   */
  stream(kind, text, id) {
    if (id && this.replyId === id) {
      this.cur = this.reply;
      this.curKind = kind;
    } else if (id) this.endStream();
    if (this.curKind !== kind) {
      this.endStream();
      this.cur = this.add({ kind, text: '' });
      this.curKind = kind;
      if (id) { this.reply = this.cur; this.replyId = id; }
    }
    const at = this.at(this.cur), e = this.list[at];
    if (e && (e.kind === 'agent' || e.kind === 'thought')) this.patch(at, { text: e.text + text });
  }

  // ---- prompts, steers, questions ---

  /**
   * A message a client sent: a prompt, or a steer of a running turn.
   * @param {any[]} content @param {{ steer?: boolean, steerId?: string }} [meta]
   */
  prompted(content, meta = {}) {
    this.endStream();
    const parts = known(content);
    const id = this.add({ kind: 'user', parts });
    if (meta.steer) this.patch(this.at(id), { steer: 'queued', steerId: meta.steerId });
    else this.pending++;
    const text = partsText({ parts });
    if (!this.title && text && this.isMain()) this.title = text.split('\n')[0].slice(0, 80);
  }

  /** The agent's answer to a prompt. @param {{ stopReason?: string }} r @param {string} [error] */
  promptDone(r, error) {
    this.pending = Math.max(0, this.pending - 1);
    this.turnEnded();
    if (error) this.note(error, true);
    else if (r.stopReason && r.stopReason !== 'end_turn') this.note(r.stopReason === 'cancelled' ? 'stopped' : 'ended: ' + r.stopReason);
  }

  /** A turn the agent starts itself, or one found running. @param {boolean} running */
  wokenTurn(running) {
    this.woken = running;
    if (!running) this.turnEnded();
  }

  // turnEnded drops the questions nobody answered: the agent no longer waits.
  turnEnded() {
    this.list.forEach((e, i) => {
      if (e.kind === 'perm' && e.answer === undefined) this.patch(i, { answer: 'Not answered.' });
      if (e.kind === 'user' && e.steer === 'queued' && e.steerId) this.patch(i, { steer: 'next' });
    });
    this.phase = '';
    this.endStream();
    this.fold();
  }

  /** Where a steer the model has not read yet is, or -1. @param {string | undefined} steerId */
  queued(steerId) { return this.list.findLastIndex((e) => !!steerId && e.kind === 'user' && e.steerId === steerId && e.steer === 'queued'); }

  /** The model reads the steer here, between what it wrote before and after. @param {string} steerId */
  steered(steerId) {
    const at = this.queued(steerId);
    if (at < 0) return;
    this.endStream();
    this.patch(at, { steer: 'read' });
    this.list.push(...this.list.splice(at, 1));
  }

  /** @param {string | undefined} steerId @param {string} error */
  steerFailed(steerId, error) { this.patch(this.queued(steerId), { steer: 'failed', error }); }

  /** Takes back a steer; its text, or undefined when the model has it. @param {string} steerId */
  unsteer(steerId) {
    const at = this.queued(steerId);
    if (at < 0) return undefined;
    const [e] = this.list.splice(at, 1);
    this.version++;
    return e.kind === 'user' ? partsText(e) : '';
  }

  /** A permission question. @param {string} key names it in settle @param {any} p the request's params */
  ask(key, p) {
    this.endStream();
    const call = p.toolCall || {};
    let what = call.title || 'Allow this?';
    for (const c of call.content || []) if (c.type === 'content' && c.content && c.content.type === 'text') what = c.content.text;
    this.add({ kind: 'perm', key, what, choices: p.options || [] });
  }

  /** A client's answer; false when the question is not open here. @param {string} key @param {string | undefined} optionId */
  settle(key, optionId) {
    const at = this.list.findLastIndex((e) => e.kind === 'perm' && e.key === key && e.answer === undefined), e = this.list[at];
    if (!e || e.kind !== 'perm') return false;
    const o = e.choices.find((x) => x.optionId === optionId);
    this.patch(at, { answer: 'Answered: ' + (o ? o.name : 'cancelled') });
    return true;
  }

  /**
   * Starts a fork with the conversation so far. What waits in main, a
   * question or a steer, is main's alone.
   * @param {Conversation} main
   */
  copy(main) {
    for (const e of main.list) {
      if (e.kind === 'perm' && e.answer === undefined || e.kind === 'user' && (e.steer === 'queued' || e.steer === 'next')) continue;
      const own = { ...e, id: ++seq };
      if (own.kind === 'call') own.callId = ''; // what comes for it is main's
      this.list.push(own);
    }
    this.version++;
  }
}

// known are the parts of a message that a client can show.
/** @param {any[]} content @returns {Part[]} */
const known = (content) => content.filter((c) => c && (c.type === 'text' || c.type === 'image'));

// progress is what an update says of a command; its content replaces what
// came before.
/** @param {any} u */
function progress(u) {
  /** @type {any} */
  const p = {};
  if (u.status) p.status = u.status === 'completed' || u.status === 'failed' ? u.status : 'running';
  if (u.content) {
    p.output = u.content.map((/** @type {any} */ c) => (c.type === 'content' && c.content && c.content.type === 'text' ? c.content.text : '')).join('');
    p.diffs = u.content.filter((/** @type {any} */ c) => c.type === 'diff');
  }
  return p;
}
