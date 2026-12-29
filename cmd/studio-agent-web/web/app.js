// The page is an Agent Client Protocol client. The server it came from keeps
// a hub for each agent: a log of every JSON-RPC message between the agent and
// its pages. The page reads that log as server-sent events (/api/stream) and
// adds to it with /api/send. What is on screen is a function of the log, so a
// page that reads it later (a reload, a second device) shows the same, and
// one that was away reads on from where it stopped.
'use strict';

const $ = (id) => document.getElementById(id);
const log = $('log'), input = $('input'), sendBtn = $('send'), stopBtn = $('stop');

function h(tag, cls, text) {
  const el = document.createElement(tag);
  if (cls) el.className = cls;
  if (text !== undefined) el.textContent = text;
  return el;
}

// ---- the connection --------------------------------------------------------

// me marks this page's own requests in the log: their ids start with it.
const me = Math.random().toString(36).slice(2, 8);
let idSeq = 0;
const newId = () => me + '-' + (++idSeq);
const mine = (id) => typeof id === 'string' && id.startsWith(me + '-');
const key = (id) => JSON.stringify(id);

let es = null;          // the EventSource of the current stream
let gen = 0;            // counts streams; what an older one delivers is dropped
let connId = '';        // names the hub in /api/send
let token = '';         // the server's page token, from /api/info
let lastSeq = -1;       // the last log entry read
let upto = -1;          // the last entry the log held when the stream opened
let live = false;       // the log has been read up to there
let resuming = false;   // the stream continues an earlier one
let retry = 0;          // reconnect attempts since the last good stream
let retryTimer = 0;
let wantOpen = true;    // false once the agent ended or another client took it
let heard = 0;          // when the stream last said anything

// want is what this page is after once the agent answers: a session to
// open, or a directory to start one in.
const want = { session: '', newCwd: '' };

const st = {
  connected: false,
  inited: false,  // the agent answered initialize
  caps: {},       // what it says it can do
  canFork: false,
  sid: '',        // the main session
  opened: false,  // its load or new was answered
  cwd: '',
  defaultCwd: '',
  pushKey: '',
  subs: [],       // the session's sub-agents and forks, from the agent
  jobs: [],       // its background jobs
  commands: [],   // its skills
};

// reqs are the requests in the log the agent has not answered yet.
let reqs = new Map();

function resetState() {
  reqs = new Map();
  views.clear();
  steers.clear();
  perms.clear();
  due.clear();
  Object.assign(st, { connected: false, inited: false, caps: {}, canFork: false, sid: '', opened: false, subs: [], jobs: [], commands: [] });
  shown = '';
  seenSubs = null;
  log.replaceChildren();
  drawChips();
}

// connect opens a new stream from the start of a hub's log: the one that
// holds the session, or a new one.
function connect(session) {
  want.session = session || '';
  // The session may turn out to be a fork or sub-agent of the one its
  // agent's hub has open: that one is opened, and this one shown (poll).
  want.show = session || '';
  wantOpen = true;
  lastSeq = -1;
  connId = '';
  resetState();
  openStream(false);
}

// resume continues the hub's log after the last entry read.
function resume() {
  if (!connId) { connect(st.sid || want.session); return; }
  openStream(true);
}

function closeStream() {
  if (es) es.close();
  es = null;
  gen++;
}

function openStream(again) {
  clearTimeout(retryTimer);
  closeStream();
  const my = gen;
  resuming = again;
  live = false;
  setStatus();
  // The server's token (new at every server start) goes on every request;
  // only this origin can read it, so no other site's page can use it.
  fetch('/api/info', { cache: 'no-store' }).then((r) => r.json()).then((info) => {
    if (my !== gen) return;
    token = info.token || '';
    st.pushKey = info.pushKey || '';
    if (info.cwd) st.defaultCwd = info.cwd;
    let url = '/api/stream?token=' + encodeURIComponent(token);
    // The session is named too: a server that restarted finds the agent,
    // which has the log, by it.
    const sid = st.sid || want.session;
    if (again) url += '&conn=' + connId + '&after=' + lastSeq + (sid ? '&session=' + encodeURIComponent(sid) : '');
    else if (want.session) url += '&session=' + encodeURIComponent(want.session);
    stream(url, my, again);
  }, () => {
    if (my === gen) dropped();
  });
}

function stream(url, my, again) {
  es = new EventSource(url);
  heard = Date.now();
  es.addEventListener('hello', (e) => {
    if (my !== gen) return;
    const d = JSON.parse(e.data);
    connId = d.conn;
    outbox.keep(connId); // what was for another agent is not for this one
    outbox.poke();
    upto = d.upto;
    st.connected = true;
    retry = 0;
    hideBanner();
    checkLive();
  });
  const entry = (fn) => (e) => {
    if (my !== gen) return;
    heard = Date.now();
    lastSeq = +e.lastEventId;
    let msg;
    try { msg = JSON.parse(e.data); } catch { return; }
    try { fn(msg); } catch (err) { console.error(err); }
    checkLive();
  };
  es.onmessage = entry(received);
  es.addEventListener('sent', entry(sent));
  es.addEventListener('ping', () => { if (my === gen) heard = Date.now(); });
  es.addEventListener('gap', () => { if (my === gen) connect(st.sid || want.session); });
  es.addEventListener('closed', (e) => {
    if (my !== gen) return;
    const why = JSON.parse(e.data).error;
    ended(detachedElsewhere ? 'This session was opened in another client.' : why ? 'The agent ended:\n' + why : 'The agent ended.');
  });
  es.onerror = () => {
    if (my !== gen) return;
    if (es.readyState === EventSource.CLOSED) {
      // The server answered with an HTTP error, whose text EventSource
      // does not show.
      if (again) { connect(st.sid || want.session); return; } // the hub has gone: start over
      ended('The server refused the connection (is the session id in the address valid?).');
      st.sid = '';
      want.session = '';
      forget();
      return;
    }
    dropped();
  };
}

function checkLive() {
  if (live || lastSeq < upto) return;
  live = true;
  for (const [key, f] of due) request(f.method, f.params, key);
  refresh();
  scrollDown(true);
  ensure();
}

// dropped is a stream that broke: it is continued, after a wait that grows.
function dropped() {
  closeStream();
  st.connected = false;
  if (!wantOpen || document.hidden) { refresh(); return; }
  const wait = retry === 0 ? 300 : Math.min(1000 * 2 ** retry, 15000);
  retry++;
  refresh();
  setStatus('reconnecting…');
  if (retry > 3) banner('The server does not answer. Still trying.', 'Retry now', resume, 'conn');
  retryTimer = setTimeout(resume, wait);
}

// ended is an agent that is gone for good; a banner offers to start again.
let detachedElsewhere = false;
function ended(why) {
  closeStream();
  wantOpen = false;
  st.connected = false;
  connId = '';
  outbox.keep(''); // nothing more goes to that agent
  refresh();
  setStatus('not connected');
  const sid = st.sid;
  banner(why, 'Reconnect', () => { detachedElsewhere = false; connect(sid); });
}

// The server writes a ping every 15 seconds. A stream that has said nothing
// for far longer is dead (a phone that slept leaves sockets that never
// report it), so it is opened anew.
const quietLimit = 45000;
setInterval(() => {
  if (es && wantOpen && Date.now() - heard > quietLimit) { retry = 0; dropped(); }
}, 5000);

// A page nobody looks at closes its stream, so the server knows to notify
// instead; coming back reads on from where it stopped.
document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    clearTimeout(retryTimer);
    if (es) { closeStream(); st.connected = false; }
    return;
  }
  if (!wantOpen || es) return;
  retry = 0;
  resume();
});

function api(path, body) {
  return fetch(path + '?token=' + encodeURIComponent(token) + '&conn=' + connId, { method: 'POST', body: JSON.stringify(body) });
}

// The outbox (outbox.js) posts the page's messages in order and keeps the
// ones that did not arrive: the stream may close and open again meanwhile
// (a phone that locks), and the agent behind it is still the same one. The
// key lets the server tell a message posted twice from two messages.
const outbox = makeOutbox(async (m) => {
  let r;
  try {
    r = await fetch('/api/send?token=' + encodeURIComponent(token) + '&conn=' + m.conn + '&key=' + encodeURIComponent(m.key), { method: 'POST', body: m.body });
  } catch { return false; }
  // 403 is a server that restarted with a new token, and 410 one that does
  // not know the agent yet: the stream reads the token and finds the agent
  // again, and then the message goes. If the agent has gone the stream
  // says so, which empties the outbox.
  if (r.status === 403 || r.status === 410) return false;
  if (!r.ok) banner('A message was not sent: ' + ((await r.text()).trim() || 'HTTP ' + r.status));
  return true;
}, (fn) => setTimeout(fn, 2000));
let sendSeq = 0;

// send adds a message to the log, and so to the agent. Pages that may each
// send the same message give it the same key, and the server takes one.
function send(msg, key) {
  outbox.send(connId, JSON.stringify(msg), key || me + '-m' + (++sendSeq));
}

// due are the follow-ups to an answer in the log that no page has sent yet:
// whichever page sees one sends it, under a key all of them use.
const due = new Map();
function follow(key, method, params) {
  due.set(key, { method, params });
  if (live) request(method, params, key);
}

function request(method, params, key) {
  const id = newId();
  send({ jsonrpc: '2.0', id, method, params }, key);
  return id;
}

function notify(method, params) { send({ jsonrpc: '2.0', method, params }); }

// call asks the agent something for this page alone: the answer comes back
// here and is not in the log.
async function call(method, params) {
  const r = await api('/api/call', { method, params: params || {} });
  if (!r.ok) throw new Error((await r.text()).trim() || 'HTTP ' + r.status);
  const m = await r.json();
  if (m.error) throw Object.assign(new Error(m.error.message), { data: m.error.data });
  return m.result || {};
}

function errText(err) {
  if (!err) return 'unknown error';
  let t = err.message || String(err);
  if (err.data && typeof err.data === 'object' && err.data.detail) t += '\n' + err.data.detail;
  return t;
}

// ---- opening a session -----------------------------------------------------

let opening = false;

// ensure does the next step toward what the page is after, if the log shows
// nobody has done it: greet the agent, then open or start the session.
function ensure() {
  if (!live || opening) return;
  const waiting = (m) => [...reqs.values()].some((r) => r.method === m);
  if (!st.inited) {
    if (!waiting('initialize')) {
      request('initialize', {
        protocolVersion: 1,
        clientInfo: { name: 'studio-agent-web', version: 'dev' },
        clientCapabilities: { _meta: { subSessions: true } },
      }, 'initialize'); // two pages that open at once greet it once
    }
    return;
  }
  if (st.opened || waiting('session/load') || waiting('session/new')) return;
  if (want.session) openSession(want.session);
  else if (want.newCwd) newSession(want.newCwd);
  else { refresh(); openSheet(); }
}

// keepRunning asks the agent to go on when its pages have left: the turn
// continues, and opening the session again attaches to it.
async function keepRunning() {
  try { await call('_studio-agent/detach', {}); } catch { /* an agent without it ends with its pages */ }
}

async function openSession(sid) {
  opening = true;
  try {
    await keepRunning();
    // The session keeps the directory it started in; ask which.
    let cwd = st.defaultCwd;
    try {
      const l = await call('session/list', {});
      for (const s of l.sessions || []) {
        if (s.sessionId === sid) { cwd = s.cwd || cwd; view(sid).title = s.title || ''; }
      }
    } catch { /* the load says what is wrong */ }
    request('session/load', { sessionId: sid, cwd, mcpServers: [] }, 'load:' + sid);
  } finally {
    opening = false;
  }
}

async function newSession(cwd) {
  opening = true;
  want.newCwd = '';
  try {
    await keepRunning();
    request('session/new', {
      cwd, mcpServers: [],
      // Someone is typing: the agent may ask before a destructive command.
      _meta: { confirm: 'destructive', mode: 'interactive' },
    });
  } finally {
    opening = false;
  }
}

function opened(sid, r) {
  st.sid = sid;
  st.opened = true;
  want.session = sid;
  const v = view(sid);
  v.opts = r.configOptions || [];
  const u = r._meta && r._meta.usage;
  if (u && !v.usage) v.usage = { used: u.used, size: u.size, cost: u.costUnknown ? null : { amount: u.costUSD } };
  endStream(v);
  if (!v.el.children.length) v.el.appendChild(h('div', 'empty', 'Send a message to start.'));
  history.replaceState(null, '', '#' + sid);
  try { localStorage.setItem('studio-agent-session', sid); } catch { /* private mode */ }
  show(sid);
}

function forget() {
  try { localStorage.removeItem('studio-agent-session'); } catch { /* private mode */ }
  history.replaceState(null, '', location.pathname);
}

// ---- the log ---------------------------------------------------------------

// sent is a message a page (this one or another) sent the agent.
function sent(msg) {
  if (msg.method === undefined) { answered(msg); return; }
  if (msg.id === undefined) return;
  reqs.set(key(msg.id), msg);
  const p = msg.params || {};
  switch (msg.method) {
    case 'session/load': {
      // The conversation is replayed before the load is answered.
      st.sid = p.sessionId;
      st.opened = false;
      st.cwd = p.cwd || '';
      const title = views.has(p.sessionId) ? views.get(p.sessionId).title : '';
      views.delete(p.sessionId);
      view(p.sessionId).title = title;
      show(p.sessionId);
      break;
    }
    case 'session/prompt':
      due.delete('task:' + p.sessionId);
      prompted(msg);
      break;
    case 'session/close':
      due.delete('close:' + p.sessionId);
      break;
    case '_studio-agent/compact':
      view(p.sessionId).phase = 'compacting context';
      refresh();
      break;
    case '_studio-agent/join':
      view(p.sessionId).phase = 'writing a note for main';
      refresh();
      break;
  }
}

// received is a message from the agent.
function received(msg) {
  const p = msg.params || {};
  if (msg.method === undefined) {
    const req = reqs.get(key(msg.id));
    if (!req) return;
    reqs.delete(key(msg.id));
    const err = msg.error ? Object.assign(new Error(msg.error.message), { data: msg.error.data }) : null;
    reply(req, msg.result || {}, err);
    return;
  }
  if (msg.id !== undefined) {
    if (msg.method === 'session/request_permission') ask(msg.id, p);
    else if (live) send({ jsonrpc: '2.0', id: msg.id, error: { code: -32601, message: msg.method + ' is not supported by this client' } });
    return;
  }
  switch (msg.method) {
    case 'session/update':
      update(view(p.sessionId), p.update || {});
      break;
    case '_studio-agent/woken_turn': { // a turn the agent started, or one found running
      const v = view(p.sessionId);
      v.woken = !!p.running;
      if (!p.running) turnEnded(v);
      refresh();
      break;
    }
    case '_studio-agent/status':
      view(p.sessionId).phase = p.status || '';
      refresh();
      break;
    case '_studio-agent/steered':
      for (const id of p.steerIds || []) {
        const s = steers.get(id);
        if (!s) continue;
        steers.delete(id);
        s.el.classList.remove('queued');
        s.el.querySelector('.tag').textContent = 'read mid-turn';
        const b = s.el.querySelector('.back');
        if (b) b.remove();
        // The model reads it here, between what it wrote before and after.
        const v = view(s.sid);
        endStream(v);
        v.el.appendChild(s.el);
      }
      break;
    case '_studio-agent/detached':
      detachedElsewhere = true;
      break;
  }
}

// reply is the agent's answer to a request in the log.
function reply(req, r, err) {
  const p = req.params || {}, own = mine(req.id);
  switch (req.method) {
    case 'initialize':
      if (err) { ended('The agent refused the connection:\n' + errText(err)); return; }
      st.inited = true;
      st.caps = Object.assign({}, (r.agentCapabilities || {})._meta, r._meta);
      st.canFork = !!((r.agentCapabilities || {}).sessionCapabilities || {}).fork;
      ensure();
      break;
    case 'session/load':
      if (err) {
        // This hub's agent has no session; start over with the list.
        forget();
        connect('');
        banner('Could not open the session:\n' + errText(err));
        return;
      }
      opened(p.sessionId, r);
      break;
    case 'session/new':
      if (err) { banner('Could not start a session:\n' + errText(err)); openSheet(); return; }
      st.cwd = p.cwd || '';
      opened(r.sessionId, r);
      break;
    case 'session/prompt':
      promptDone(req, r, err);
      break;
    case 'session/set_config_option': {
      const v = view(p.sessionId);
      if (err) { note(v, errText(err), true); break; }
      v.opts = r.configOptions || v.opts;
      let text = p.configId + ': ' + (p.configId === 'model' ? modelLabel(v) : p.value);
      const t = r._meta && r._meta.trim;
      if (t && t.before) text += ' · context ' + kTokens(t.before) + ' → ' + kTokens(t.after);
      note(v, text);
      fillSettings();
      refresh();
      break;
    }
    case '_studio-agent/compact': {
      const v = view(p.sessionId);
      v.phase = '';
      if (err) note(v, errText(err), true);
      else if (r.skipped) note(v, 'not compacted: ' + r.skipped);
      else {
        note(v, 'compacted: context ' + kTokens(r.before) + ' → ' + kTokens(r.after) + ' · ' + money(r.costUSD || 0));
        if (v.usage) v.usage.used = r.after;
      }
      refresh();
      break;
    }
    case '_studio-agent/unsteer': {
      const s = steers.get(p.steerId);
      if (err || !r.removed) {
        if (own) note(view(p.sessionId), 'too late to take that back: the agent has read it');
        break;
      }
      if (!s) break;
      steers.delete(p.steerId);
      s.el.remove();
      if (own) { input.value = s.text + (input.value ? '\n' + input.value : ''); grow(); refreshSend(); }
      break;
    }
    case 'session/fork':
      forked(req, r, err);
      break;
    case '_studio-agent/join':
      joined(req, r, err);
      break;
    case 'session/close': {
      const v = views.get(p.sessionId);
      if (!v || p.sessionId === st.sid) break;
      if (err) { note(v, errText(err), true); break; }
      v.over = true;
      st.subs = st.subs.filter((s) => s.sessionId !== p.sessionId);
      if (shown === p.sessionId) show(st.sid);
      drawChips();
      break;
    }
  }
}

// ---- views -----------------------------------------------------------------

// A view is one session's conversation: the main session's, a sub-agent's
// or a fork's. One is on screen at a time.
const views = new Map();
let shown = '';

function view(sid) {
  let v = views.get(sid);
  if (!v) {
    v = {
      sid, el: h('div', 'view'), cur: null, curKind: '', calls: new Map(),
      pending: 0,     // prompts sent to it that the agent has not answered
      woken: false,   // a turn the agent started itself is running
      phase: '',      // what the agent says it is doing between model calls
      usage: null, opts: [], title: '',
      info: null,     // what the agent says of it, when it is a sub-agent
      fork: false, over: false,
    };
    views.set(sid, v);
  }
  return v;
}

const cur = () => views.get(shown);
const isBusy = (v) => !!v && (v.pending > 0 || v.woken || (v.info && v.info.state === 'running' && !v.fork));

function show(sid) {
  shown = sid;
  log.replaceChildren(view(sid).el);
  refresh();
  scrollDown(true);
}

function add(v, el) {
  const e = v.el.querySelector('.empty');
  if (e) e.remove();
  const stick = v.sid === shown && nearBottom();
  v.el.appendChild(el);
  foldDone(v, el);
  if (stick && live) scrollDown();
  return el;
}

function endStream(v) { v.cur = null; v.curKind = ''; }

// foldDone folds the finished commands and reasoning. What stays: the entry
// just added, a command that runs, the newest entry of a turn at work, and a
// card the user has open.
function foldDone(v, added) {
  // A sub-agent's view can fill before the agent says whether it works.
  const busy = isBusy(v) || (v.sid !== st.sid && !v.info);
  const els = [...v.el.children];
  const newest = busy && els.findLast((e) => !e.classList.contains('queued'));
  const kinds = els.map((e) => {
    if (e === added || e === v.cur || e === newest) return '';
    if (e.classList.contains('call') && (e.open || (busy && e.classList.contains('running')))) return '';
    return foldKind([...e.classList]);
  });
  for (const [from, to] of foldRuns(kinds)) {
    const run = els.slice(from, to);
    // The first line there is keeps its place, open or shut.
    let box = run.find((e) => e.classList.contains('fold'));
    const entries = run.flatMap((e) => e.classList.contains('fold') ? [...e.children].slice(1) : [e]);
    if (!box) {
      box = h('details', 'fold');
      box.appendChild(h('summary'));
      run[0].before(box);
    }
    box.append(...entries);
    for (const e of run) if (e !== box && e.classList.contains('fold')) e.remove();
    box.firstChild.textContent = foldLine(entries.map((e) => foldKind([...e.classList])));
  }
}

function note(v, text, isErr) {
  endStream(v);
  return add(v, h('div', 'note' + (isErr ? ' err' : ''), text));
}

function addContent(el, c) {
  if (!c) return;
  if (c.type === 'text') el.insertBefore(document.createTextNode(c.text), el.querySelector('.tag'));
  else if (c.type === 'image') {
    const img = h('img');
    img.src = 'data:' + c.mimeType + ';base64,' + c.data;
    img.alt = 'attached image';
    el.insertBefore(img, el.querySelector('.tag'));
  }
}

function update(v, u) {
  switch (u.sessionUpdate) {
    case 'user_message_chunk':
      if (v.curKind !== 'user') { endStream(v); v.cur = add(v, h('div', 'user')); v.curKind = 'user'; }
      addContent(v.cur, u.content);
      break;
    case 'agent_message_chunk':
      if (u.content && u.content.type === 'text') streamText(v, 'agent', u.content.text, u.messageId);
      break;
    case 'agent_thought_chunk':
      if (u.content && u.content.type === 'text') streamText(v, 'thought', u.content.text);
      break;
    case 'tool_call':
      endStream(v);
      toolCall(v, u);
      break;
    case 'tool_call_update':
      toolUpdate(v, u);
      break;
    case 'usage_update':
      v.usage = u;
      if (v.sid === shown) setStatus();
      break;
    case 'config_option_update':
      v.opts = u.configOptions || v.opts;
      if (v.sid === shown) setStatus();
      break;
    case 'available_commands_update':
      if (v.sid === st.sid) st.commands = u.availableCommands || [];
      break;
  }
}

// streamText adds text to the reply or the reasoning being written. A reply
// with an id is found by it, so a note added while it is written does not cut
// it in two, and the next reply starts an entry of its own.
function streamText(v, kind, text, id) {
  if (id && v.replyId === id) {
    v.cur = v.reply;
    v.curKind = kind;
  } else if (id) endStream(v);
  if (v.curKind !== kind) {
    endStream(v);
    if (kind === 'agent') v.cur = add(v, h('div', 'agent'));
    else {
      // Open until it folds; a tap shuts it to its first line.
      v.cur = add(v, h('details', 'thought'));
      v.cur.open = true;
      const sum = v.cur.appendChild(h('summary'));
      sum.appendChild(h('span', 'label', 'reasoning'));
      sum.appendChild(h('span', 'first'));
      v.cur.appendChild(h('div', 'body'));
    }
    v.cur.raw = '';
    v.curKind = kind;
    if (id) { v.reply = v.cur; v.replyId = id; }
  }
  v.cur.raw += text;
  paint(v, v.cur, kind);
}

// paint draws a streaming entry once a frame, however many chunks came.
function paint(v, el, kind) {
  if (el.painting) return;
  el.painting = true;
  requestAnimationFrame(() => {
    el.painting = false;
    const stick = v.sid === shown && nearBottom();
    if (kind === 'agent') el.innerHTML = markdown(el.raw);
    else {
      const t = el.raw.trim();
      el.querySelector('.first').textContent = t.split('\n')[0];
      el.lastChild.textContent = t;
    }
    if (stick && live) scrollDown();
  });
}

function toolCall(v, u) {
  const el = h('details', 'call');
  const sum = h('summary');
  sum.appendChild(h('span', 'dot'));
  const col = h('span', 'sum');
  const command = u.rawInput && u.rawInput.command;
  if (command) {
    // One line while the card is shut; a tap shows the command as it ran.
    col.appendChild(h('span', 'cmd', collapsedCommand(command)));
    col.appendChild(h('span', 'cmd full', command));
  } else {
    col.appendChild(h('span', 'cmd', u.title || 'command'));
  }
  col.appendChild(h('span', 'tail'));
  sum.appendChild(col);
  el.appendChild(sum);
  el.appendChild(h('pre', 'out'));
  el.appendChild(h('div', 'diffs'));
  v.calls.set(u.toolCallId, el);
  toolUpdate(v, u);
  add(v, el);
}

function toolUpdate(v, u) {
  const el = v.calls.get(u.toolCallId);
  if (!el) return;
  const stick = v.sid === shown && nearBottom();
  if (u.status) {
    el.classList.remove('running', 'completed', 'failed');
    el.classList.add(u.status === 'completed' || u.status === 'failed' ? u.status : 'running');
  }
  if (u.content) { // an update's content replaces what came before
    let text = '';
    const diffs = el.querySelector('.diffs');
    diffs.textContent = '';
    for (const c of u.content) {
      if (c.type === 'content' && c.content && c.content.type === 'text') text += c.content.text;
      else if (c.type === 'diff') diffs.appendChild(diffView(c));
    }
    el.querySelector('.out').textContent = text;
    el.querySelector('.tail').textContent = text.trimEnd().split('\n').slice(-3).join('\n');
  }
  if (u.status) foldDone(v); // one of several that ran at once may have ended
  if (stick && live) scrollDown();
}

// diffView shows a file's change: the lines that differ, with three lines
// around them. The lines before and after the change are found by matching
// from both ends, which is enough for the edits a command makes.
function diffView(d) {
  const box = h('div', 'diff');
  box.appendChild(h('div', 'path', d.path));
  const a = d.oldText ? d.oldText.split('\n') : [], b = (d.newText || '').split('\n');
  let pre = 0;
  while (pre < a.length && pre < b.length && a[pre] === b[pre]) pre++;
  let suf = 0;
  while (suf < a.length - pre && suf < b.length - pre && a[a.length - 1 - suf] === b[b.length - 1 - suf]) suf++;
  const out = h('pre');
  const line = (cls, text) => out.appendChild(h('span', cls, text));
  const max = 300;
  let n = 0;
  if (pre > 3) line('gap', '  …');
  for (let i = Math.max(0, pre - 3); i < pre; i++) line('', '  ' + a[i]);
  for (let i = pre; i < a.length - suf && n < max; i++, n++) line('d', '- ' + a[i]);
  for (let i = pre; i < b.length - suf && n < max; i++, n++) line('a', '+ ' + b[i]);
  if (n >= max) line('gap', '  … (cut)');
  for (let i = b.length - suf; i < Math.min(b.length, b.length - suf + 3); i++) line('', '  ' + b[i]);
  if (suf > 3) line('gap', '  …');
  box.appendChild(out);
  return box;
}

// ---- prompts, steers, questions --------------------------------------------

const steers = new Map(); // steerId -> {el, sid, text}: sent, not yet read by the model
const perms = new Map();  // request id -> {box, options}: questions not yet answered

// prompted shows a message a page sent: a prompt, or a steer of a running turn.
function prompted(msg) {
  const p = msg.params || {}, v = view(p.sessionId);
  const meta = p._meta || {};
  endStream(v);
  const el = add(v, h('div', 'user'));
  let text = '';
  for (const c of p.prompt || []) {
    addContent(el, c);
    if (c.type === 'text') text += c.text;
  }
  if (meta.steer) {
    el.classList.add('queued');
    const tag = h('span', 'tag', 'queued until the agent reads it');
    el.appendChild(tag);
    if (meta.steerId) {
      steers.set(meta.steerId, { el, sid: p.sessionId, text });
      if (st.caps.unsteer) {
        const back = h('button', 'back', 'take back');
        back.onclick = () => { back.disabled = true; request('_studio-agent/unsteer', { sessionId: p.sessionId, steerId: meta.steerId }); };
        el.appendChild(back);
      }
    }
  } else {
    v.pending++;
  }
  if (!v.title && text && v.sid === st.sid) v.title = text.split('\n')[0].slice(0, 80);
  refresh();
  if (mine(msg.id)) scrollDown(true);
}

function promptDone(req, r, err) {
  const p = req.params || {}, v = view(p.sessionId);
  if (p._meta && p._meta.steer) { // a steer's turn is the one already running
    const s = p._meta.steerId && steers.get(p._meta.steerId);
    if (err && s) {
      steers.delete(p._meta.steerId);
      s.el.classList.remove('queued');
      s.el.querySelector('.tag').textContent = 'not sent: ' + errText(err);
      const b = s.el.querySelector('.back');
      if (b) b.remove();
    }
    return;
  }
  v.pending = Math.max(0, v.pending - 1);
  turnEnded(v);
  if (err) note(v, errText(err), true);
  else if (r.stopReason && r.stopReason !== 'end_turn') note(v, r.stopReason === 'cancelled' ? 'stopped' : 'ended: ' + r.stopReason);
  refresh();
}

// turnEnded drops the questions nobody answered: the agent no longer waits.
function turnEnded(v) {
  for (const [id, q] of perms) {
    if (q.sid !== v.sid) continue;
    perms.delete(id);
    settle(q.box, 'Not answered.');
  }
  for (const [id, s] of steers) {
    if (s.sid !== v.sid) continue;
    const b = s.el.querySelector('.back');
    if (b) b.remove();
    s.el.querySelector('.tag').textContent = 'runs next';
    steers.delete(id);
  }
  v.phase = '';
  endStream(v);
  const stick = v.sid === shown && nearBottom();
  foldDone(v);
  if (stick && live) scrollDown();
}

function settle(box, text) {
  box.classList.add('done');
  const o = box.querySelector('.opts');
  if (o) o.remove();
  box.appendChild(h('div', '', text));
}

// ask puts a permission question to the user; the answer goes back under id.
function ask(id, p) {
  const v = view(p.sessionId);
  endStream(v);
  const box = h('div', 'perm');
  let what = (p.toolCall && p.toolCall.title) || 'Allow this?';
  for (const c of (p.toolCall && p.toolCall.content) || []) {
    if (c.type === 'content' && c.content && c.content.type === 'text') what = c.content.text;
  }
  box.appendChild(h('div', 'what', what));
  const opts = h('div', 'opts');
  for (const o of p.options || []) {
    const b = h('button', o.kind && o.kind.startsWith('allow') ? 'allow' : 'reject', o.name);
    b.onclick = () => {
      for (const x of opts.children) x.disabled = true;
      send({ jsonrpc: '2.0', id, result: { outcome: { outcome: 'selected', optionId: o.optionId } } });
    };
    opts.appendChild(b);
  }
  box.appendChild(opts);
  perms.set(key(id), { box, options: p.options || [], sid: p.sessionId });
  add(v, box);
  if (live && p.sessionId !== shown) show(p.sessionId); // it waits for an answer
  refresh();
  if (live) scrollDown(true);
}

// answered is a page's answer to a question, read from the log.
function answered(msg) {
  const q = perms.get(key(msg.id));
  if (!q) return;
  perms.delete(key(msg.id));
  const chosen = msg.result && msg.result.outcome && msg.result.outcome.optionId;
  const o = q.options.find((x) => x.optionId === chosen);
  settle(q.box, 'Answered: ' + (o ? o.name : 'cancelled'));
  refresh();
}

// ---- forks, sub-agents, jobs -----------------------------------------------

const agentName = (v) => 'agent ' + ((v.info && v.info.number) || '?');

function fork(message) {
  const main = view(st.sid);
  if (!st.canFork) { note(main, 'this agent cannot fork a session'); return; }
  request('session/fork', {
    sessionId: st.sid, cwd: st.cwd, mcpServers: [],
    _meta: { sideThread: true, asSub: !!st.caps.subs, task: message },
  });
}

function forked(req, r, err) {
  const p = req.params || {}, main = view(p.sessionId);
  if (err) { note(main, 'could not fork: ' + errText(err), true); return; }
  const task = (p._meta && p._meta.task) || '';
  const v = view(r.sessionId);
  v.fork = true;
  v.opts = r.configOptions || [];
  v.usage = main.usage;
  v.info = { sessionId: r.sessionId, number: r._meta && r._meta.agentNumber, task: 'fork: ' + task, state: 'done' };
  // The fork starts with the conversation so far.
  for (const c of main.el.children) v.el.appendChild(c.cloneNode(true));
  let text = agentName(v) + ' started: forked from this conversation';
  if (r._meta && r._meta.forkedWhileBusy) text += ' (from its last completed step)';
  note(main, text);
  note(v, 'forked here; /join brings a note back to main, /quit drops this fork');
  if (!st.subs.some((s) => s.sessionId === r.sessionId)) st.subs.push(v.info);
  // The fork's first prompt and, after a join, its close are sent by
  // whichever page reads the answer, so a reload in between loses neither.
  if (task) follow('task:' + r.sessionId, 'session/prompt', { sessionId: r.sessionId, prompt: [{ type: 'text', text: task }] });
  if (mine(req.id)) show(r.sessionId);
  drawChips();
}

// join brings the fork on screen (or the only open one) back into main.
function join(keep) {
  let v = cur();
  if (!v || !v.fork) {
    const open = [...views.values()].filter((x) => x.fork && !x.over);
    if (open.length !== 1) { note(v || view(st.sid), open.length ? open.length + ' forks are open: switch to one and /join there' : 'there is no fork to join'); return; }
    v = open[0];
  }
  if (isBusy(v)) { note(v, 'this fork is working: /join when its turn ends'); return; }
  const params = { sessionId: v.sid, parentSessionId: st.sid };
  if (keep) params.note = keep;
  request('_studio-agent/join', params);
}

function joined(req, r, err) {
  const p = req.params || {}, v = view(p.sessionId), main = view(st.sid);
  v.phase = '';
  if (err) { note(v, 'could not join: ' + errText(err), true); refresh(); return; }
  if (r.skipped) note(main, agentName(v) + ' added nothing; it has ended');
  else note(main, agentName(v) + ' joined (' + money(r.costUSD || 0) + '):\n' + (r.summary || ''));
  follow('close:' + p.sessionId, 'session/close', { sessionId: p.sessionId });
  if (shown === p.sessionId) show(st.sid);
}

// seenSubs is the state each sub-agent was last seen in, to say in main
// when one starts or ends; null until the first answer, which says nothing.
let seenSubs = null;

async function poll() {
  if (!live || !st.opened || !st.connected || document.hidden) return;
  const sid = st.sid, my = gen;
  try {
    if (st.caps.subs) {
      const r = await call('_studio-agent/subs', { sessionId: sid });
      if (my !== gen || sid !== st.sid) return;
      const first = !seenSubs, main = view(sid);
      seenSubs = seenSubs || new Map();
      const list = [];
      for (const s of r.subs || []) {
        const v = view(s.sessionId);
        if (v.over) continue;
        v.info = s;
        if (s.fork) v.fork = true;
        list.push(s);
        const was = seenSubs.get(s.sessionId);
        seenSubs.set(s.sessionId, s.state);
        if (first || v.fork) continue;
        if (!was) note(main, agentName(v) + ' started: ' + s.task);
        if (was === 'running' && s.state !== 'running') note(main, agentName(v) + ' ' + s.state + ' · ' + s.turns + ' turns · ' + money(s.costUSD || 0));
      }
      // A fork leaves the agent's list when it is joined or closed.
      for (const v of views.values()) {
        if (v.fork && !v.over && v.sid !== sid && !list.some((s) => s.sessionId === v.sid) && v.info && !seenSubs.has(v.sid)) list.push(v.info);
      }
      st.subs = list;
      if (want.show) {
        if (want.show !== sid && list.some((s) => s.sessionId === want.show)) show(want.show);
        want.show = '';
      }
    }
    const j = await call('_studio-agent/jobs', { sessionId: sid, details: true });
    if (my !== gen || sid !== st.sid) return;
    st.jobs = j.details || [];
    drawChips();
    refresh();
  } catch { /* the next one may do better */ }
}
setInterval(poll, 2000);

// The chips under the header switch between main and its agents, and open
// the running jobs. They show only when there is something to switch to.
function drawChips() {
  const bar = $('chips');
  bar.textContent = '';
  const running = st.jobs.filter((j) => j.state === 'running');
  const subs = st.subs.filter((s) => !view(s.sessionId).over);
  bar.hidden = !subs.length && !st.jobs.length; // a done job is behind the jobs chip
  if (bar.hidden) return;
  const chip = (label, on, busy, fn) => {
    const b = h('button', 'chip' + (on ? ' on' : '') + (busy ? ' busy' : ''), label);
    b.onclick = fn;
    bar.appendChild(b);
  };
  if (subs.length) {
    chip('main', shown === st.sid, isBusy(views.get(st.sid)), () => show(st.sid));
    for (const s of subs) {
      const v = view(s.sessionId);
      chip(agentName(v), shown === s.sessionId, isBusy(v), () => show(s.sessionId));
    }
  }
  for (const j of running) chip('job ' + j.id, false, true, () => openJob(j.id));
  if (st.jobs.length > running.length) chip('jobs', false, false, openJobs);
}

// ---- markdown --------------------------------------------------------------

function esc(s) {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function inline(s) {
  const codes = [];
  s = s.replace(/\u0000/g, ''); // NUL marks the code spans below
  s = s.replace(/`([^`\n]+)`/g, (m, c) => { codes.push(c); return '\u0000' + (codes.length - 1) + '\u0000'; });
  s = esc(s);
  s = s.replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
  s = s.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/(^|[^*\w])\*([^*\s][^*\n]*)\*(?!\w)/g, '$1<em>$2</em>');
  return s.replace(/\u0000(\d+)\u0000/g, (m, i) => '<code>' + esc(codes[+i]) + '</code>');
}

const listItem = /^\s*([-*+]|\d+[.)])\s+(.*)$/;
const tableRow = (l) => l.trim().replace(/^\||\|$/g, '').split('|').map((c) => c.trim());

function markdown(src) {
  const lines = src.replace(/\r\n/g, '\n').split('\n');
  const out = [];
  let para = [];
  const flush = () => { if (para.length) { out.push('<p>' + inline(para.join('\n')) + '</p>'); para = []; } };
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i];
    let m;
    if ((m = /^\s*(```+|~~~+)/.exec(l))) {
      flush();
      const body = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith(m[1]); i++) body.push(lines[i]);
      out.push('<pre><code>' + esc(body.join('\n')) + '</code></pre>');
    } else if ((m = /^(#{1,4})\s+(.*)$/.exec(l))) {
      flush();
      out.push('<h' + m[1].length + '>' + inline(m[2]) + '</h' + m[1].length + '>');
    } else if (listItem.test(l)) {
      flush();
      const tag = /^\s*\d/.test(l) ? 'ol' : 'ul';
      const items = [];
      for (; i < lines.length; i++) {
        if ((m = listItem.exec(lines[i]))) items.push(m[2]);
        else if (lines[i].trim() && /^\s+/.test(lines[i]) && items.length) items[items.length - 1] += '\n' + lines[i].trim();
        else break;
      }
      i--;
      out.push('<' + tag + '>' + items.map((t) => '<li>' + inline(t) + '</li>').join('') + '</' + tag + '>');
    } else if (l.trim().startsWith('|') && i + 1 < lines.length && /^\s*\|?[\s:|-]*-[\s:|-]*$/.test(lines[i + 1])) {
      flush();
      let t = '<table><tr>' + tableRow(l).map((c) => '<th>' + inline(c) + '</th>').join('') + '</tr>';
      for (i += 2; i < lines.length && lines[i].trim().startsWith('|'); i++) {
        t += '<tr>' + tableRow(lines[i]).map((c) => '<td>' + inline(c) + '</td>').join('') + '</tr>';
      }
      i--;
      out.push(t + '</table>');
    } else if (/^>\s?/.test(l)) {
      flush();
      const q = [];
      for (; i < lines.length && /^>\s?/.test(lines[i]); i++) q.push(lines[i].replace(/^>\s?/, ''));
      i--;
      out.push('<blockquote>' + inline(q.join('\n')) + '</blockquote>');
    } else if (!l.trim()) {
      flush();
    } else {
      para.push(l);
    }
  }
  flush();
  return out.join('');
}


// ---- sending ---------------------------------------------------------------

let images = []; // {mimeType, data} waiting to go with the next message
let steerSeq = 0;

function refreshSend() {
  const v = cur();
  sendBtn.disabled = !st.connected || !st.opened || !v || v.over || (!input.value.trim() && !images.length);
}

// The page's own commands. Any other /word goes to the agent as typed, which
// loads the skill of that name.
const commands = [
  { name: 'fork', hint: '[message]', description: 'Follow a side thought in a copy of this session' },
  { name: 'join', hint: '[what to bring]', description: 'Bring a fork back into main as a note' },
  { name: 'quit', description: 'In a fork: drop it and go back to main' },
  { name: 'main', description: 'Show the main session' },
  { name: 'compact', hint: '[note]', description: 'Compact the context now' },
  { name: 'context', description: 'What the context holds' },
  { name: 'recap', description: 'A sentence or two on what the session is doing' },
  { name: 'background', description: 'Move the running commands to background jobs' },
  { name: 'clear', description: 'A new session in the same directory' },
];

// command runs one of the page's own commands; false for any other text.
function command(text) {
  const m = /^\/(\w+)(?:\s+([\s\S]*))?$/.exec(text);
  if (!m || !commands.some((c) => c.name === m[1])) return false;
  const rest = (m[2] || '').trim(), v = cur(), main = view(st.sid);
  switch (m[1]) {
    case 'fork': fork(rest); break;
    case 'join': join(rest); break;
    case 'quit':
      if (!v.fork) note(v, '/quit drops a fork; this is not one');
      else { notify('session/cancel', { sessionId: v.sid }); request('session/close', { sessionId: v.sid }); }
      break;
    case 'main': show(st.sid); break;
    case 'compact':
      if (!st.caps.compact) note(main, 'this agent cannot compact its context');
      else if (isBusy(main)) note(main, 'the session is working; compact when the turn ends');
      else request('_studio-agent/compact', rest ? { sessionId: st.sid, note: rest } : { sessionId: st.sid });
      break;
    case 'context': openContext(); break;
    case 'recap': recap(); break;
    case 'background': background(); break;
    case 'clear':
      if (isBusy(main)) note(main, 'the session is working; /clear when the turn ends');
      else startNew(st.cwd);
      break;
  }
  return true;
}

async function recap() {
  const v = view(st.sid);
  if (!st.caps.recap) { note(v, 'this agent does not give recaps'); return; }
  const wait = note(v, 'asking for a recap…');
  try {
    const r = await call('_studio-agent/recap', { sessionId: st.sid, force: true });
    wait.textContent = r.text ? 'recap: ' + r.text : 'no recap' + (r.skipped ? ' (' + r.skipped + ')' : '');
  } catch (err) {
    wait.textContent = errText(err);
    wait.classList.add('err');
  }
}

async function background() {
  const v = view(st.sid);
  try {
    const r = await call('_studio-agent/background', { sessionId: st.sid });
    note(v, r.count ? r.count + ' running command' + (r.count === 1 ? ' is now a job' : 's are now jobs') : 'no command is running in the foreground');
    poll();
  } catch (err) {
    note(v, errText(err), true);
  }
}

function submit() {
  const text = input.value.trim(), v = cur();
  if (sendBtn.disabled) return;
  if (!images.length && command(text)) {
    input.value = '';
    grow();
    refreshSend();
    drawSuggest();
    return;
  }
  const prompt = [];
  if (text) prompt.push({ type: 'text', text });
  for (const im of images) prompt.push({ type: 'image', mimeType: im.mimeType, data: im.data });
  const params = { sessionId: v.sid, prompt };
  if (isBusy(v)) params._meta = { steer: true, steerId: me + '-s' + (++steerSeq) };
  request('session/prompt', params);
  input.value = '';
  images = [];
  drawThumbs();
  grow();
  refreshSend();
  drawSuggest();
}

sendBtn.onclick = submit;
stopBtn.onclick = () => { if (shown) notify('session/cancel', { sessionId: shown }); };

const touch = matchMedia('(pointer: coarse)').matches;
input.addEventListener('keydown', (e) => {
  // On a phone the return key makes a new line and the button sends.
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && !touch) { e.preventDefault(); submit(); }
});
input.addEventListener('input', () => { grow(); refreshSend(); drawSuggest(); });

function grow() {
  input.style.height = 'auto';
  input.style.height = Math.min(input.scrollHeight + 2, innerHeight * 0.4) + 'px';
}

// drawSuggest lists the commands and skills that match a /word being typed.
function drawSuggest() {
  const box = $('suggest');
  box.textContent = '';
  const m = /^\/([\w:-]*)$/.exec(input.value);
  box.hidden = !m;
  if (!m) return;
  const typed = m[1].toLowerCase();
  const all = commands.concat(st.commands.map((c) => ({ name: c.name, description: c.description, hint: c.input && c.input.hint && '[' + c.input.hint + ']' })));
  const hits = all.filter((c) => c.name.toLowerCase().includes(typed))
    .sort((a, b) => b.name.toLowerCase().startsWith(typed) - a.name.toLowerCase().startsWith(typed));
  for (const c of hits.slice(0, 8)) {
    const b = h('button');
    b.appendChild(h('span', 'n', '/' + c.name + (c.hint ? ' ' + c.hint : '')));
    b.appendChild(h('span', 'd', c.description || ''));
    b.onclick = () => { input.value = '/' + c.name + ' '; input.focus(); drawSuggest(); refreshSend(); };
    box.appendChild(b);
  }
  if (hits.length > 8) box.appendChild(h('div', 'note', '… ' + (hits.length - 8) + ' more'));
  box.hidden = !hits.length;
}

// A photo from a phone is several megabytes; the model reads at most about
// 1568 pixels a side, so larger ones are scaled down before they are sent.
function loadImage(file) {
  return new Promise((resolve, reject) => {
    const url = URL.createObjectURL(file);
    const img = new Image();
    img.onload = () => {
      const k = Math.min(1, 1568 / Math.max(img.width, img.height));
      const c = document.createElement('canvas');
      c.width = Math.round(img.width * k);
      c.height = Math.round(img.height * k);
      c.getContext('2d').drawImage(img, 0, 0, c.width, c.height);
      URL.revokeObjectURL(url);
      const png = file.type === 'image/png' && k === 1;
      const data = c.toDataURL(png ? 'image/png' : 'image/jpeg', 0.85);
      resolve({ mimeType: png ? 'image/png' : 'image/jpeg', data: data.slice(data.indexOf(',') + 1) });
    };
    img.onerror = () => { URL.revokeObjectURL(url); reject(new Error('could not read ' + file.name)); };
    img.src = url;
  });
}

$('file').addEventListener('change', async (e) => {
  for (const f of e.target.files) {
    try { images.push(await loadImage(f)); } catch (err) { banner(errText(err), 'OK', () => {}, 'err'); }
  }
  e.target.value = '';
  drawThumbs();
  refreshSend();
});

function drawThumbs() {
  const box = $('thumbs');
  box.textContent = '';
  box.hidden = !images.length;
  images.forEach((im, i) => {
    const t = h('div', 'thumb');
    const img = h('img');
    img.src = 'data:' + im.mimeType + ';base64,' + im.data;
    img.alt = 'image to send';
    const x = h('button', '', '×');
    x.setAttribute('aria-label', 'Remove the image');
    x.onclick = () => { images.splice(i, 1); drawThumbs(); refreshSend(); };
    t.appendChild(img);
    t.appendChild(x);
    box.appendChild(t);
  });
}

// ---- the header, the banner, scrolling -------------------------------------

const option = (v, id) => ((v && v.opts) || []).find((o) => o.id === id);

function modelLabel(v) {
  const m = option(v, 'model');
  if (!m) return '';
  const val = (m.options || []).find((o) => o.value === m.currentValue);
  let name = val ? val.name.replace(/^[^:]*: /, '').replace(/^claude-/, '') : m.currentValue;
  const e = option(v, 'effort');
  if (e && e.currentValue && e.currentValue !== 'default') name += ' ' + e.currentValue;
  return name;
}

const kTokens = (n) => Math.floor((n || 0) / 1000) + 'k';
const money = (c) => '$' + (c > 0 && c < 0.01 ? c.toFixed(4) : c.toFixed(2));

// refresh redraws what depends on the state: the status, the buttons, the chips.
function refresh() {
  const v = cur(), b = isBusy(v);
  stopBtn.hidden = !b;
  input.placeholder = !st.opened ? 'Pick or start a session' : v && v.over ? 'This fork has ended' : b ? 'Steer the agent' : v && v.sid !== st.sid ? 'Message ' + agentName(v) : 'Message the agent';
  refreshSend();
  setStatus();
  drawChips();
}

let statusParts = null;
function setStatus(text) {
  const s = $('status'), v = cur(), main = views.get(st.sid);
  const waits = [...perms.values()].some((q) => q.sid === shown);
  $('title').textContent = main ? (main.title || st.cwd.split('/').filter(Boolean).pop() || 'session') : 'studio-agent';
  if (text === undefined) {
    if (!st.connected) text = document.hidden ? 'paused' : 'connecting…';
    else if (!live) text = 'loading…';
    else if (!st.opened || !v) text = 'no session';
    else {
      const parts = [];
      if (v.sid !== st.sid) parts.push(agentName(v));
      parts.push(waits ? 'waiting for you' : isBusy(v) ? (v.phase ? v.phase + '…' : 'working…') : v.phase ? v.phase + '…' : v.over ? 'ended' : 'ready');
      const m = modelLabel(v.opts.length ? v : main);
      const after = [];
      const u = v.usage;
      if (u && u.size) after.push(kTokens(u.used) + '/' + kTokens(u.size));
      if (u && u.cost) after.push(money(u.cost.amount));
      // Only in the main session: the settings sheet is the main session's.
      if (m && main && main.opts.length && v.sid === st.sid) {
        // The model name is a button: a tap opens the menu on the model choice.
        // The button node is kept between calls and only updated in place, so a
        // status refresh in the middle of a tap or with focus on it loses neither.
        if (!statusParts) {
          const mb = h('button', 'modelbtn', '');
          mb.type = 'button';
          mb.onclick = async () => { await openSheet(); const sel = $('model'); if (!sel.hidden && !$('settings').hidden) sel.focus(); };
          statusParts = { pre: document.createTextNode(''), btn: mb, post: document.createTextNode('') };
        }
        const sp = statusParts;
        const pre = parts.length ? parts.join(' · ') + ' · ' : '';
        if (sp.pre.data !== pre) sp.pre.data = pre;
        if (sp.btn.textContent !== m) {
          sp.btn.textContent = m;
          sp.btn.setAttribute('aria-label', 'Change model and effort: ' + m);
        }
        const post = after.length ? ' · ' + after.join(' · ') : '';
        if (sp.post.data !== post) sp.post.data = post;
        if (sp.btn.parentNode !== s) s.replaceChildren(sp.pre, sp.btn, sp.post);
        s.classList.toggle('working', st.connected && live && (isBusy(v) || !!(v && v.phase)) && !waits);
        return;
      }
      if (m) parts.push(m);
      text = parts.concat(after).join(' · ');
    }
  }
  s.textContent = text;
  s.classList.toggle('working', st.connected && live && (isBusy(v) || !!(v && v.phase)) && !waits);
}

// A banner of kind 'conn' is about the connection and goes when it is back;
// any other stays until it is dismissed.
let bannerKind = '';
function banner(text, action, fn, kind) {
  const b = $('banner');
  bannerKind = kind || (action ? 'conn' : 'err');
  b.textContent = '';
  b.appendChild(h('span', '', text));
  const btn = h('button', '', action || 'OK');
  btn.onclick = () => { b.hidden = true; if (fn) fn(); };
  b.appendChild(btn);
  b.hidden = false;
}
function hideBanner() { if (bannerKind === 'conn') $('banner').hidden = true; }

function nearBottom() { return log.scrollHeight - log.scrollTop - log.clientHeight < 80; }
function scrollDown(now) {
  if (now) log.scrollTop = log.scrollHeight;
  else requestAnimationFrame(() => { log.scrollTop = log.scrollHeight; });
}

// The on-screen keyboard covers the bottom of the page on a phone: the app
// is sized to the part that stays visible.
const vv = window.visualViewport;
function fit() {
  if (!vv) return;
  const stick = nearBottom();
  document.documentElement.style.setProperty('--vh', vv.height + 'px');
  document.documentElement.style.setProperty('--top', vv.offsetTop + 'px');
  if (stick) scrollDown(true);
}
if (vv) { vv.addEventListener('resize', fit); vv.addEventListener('scroll', fit); fit(); }

// ---- the sheets ------------------------------------------------------------

const sheet = $('sheet');
let sheetTimer = 0;

// openPanel shows the sheet with a title and one of its panels.
function openPanel(title, id) {
  clearInterval(sheetTimer);
  $('sheettitle').textContent = title;
  for (const p of sheet.querySelectorAll('.panel')) p.hidden = p.id !== id;
  sheet.hidden = false;
}
function closeSheet() { sheet.hidden = true; clearInterval(sheetTimer); }

function ago(iso) {
  const s = (Date.now() - new Date(iso).getTime()) / 1000;
  if (!(s >= 0)) return '';
  if (s < 90) return 'just now';
  if (s < 5400) return Math.round(s / 60) + ' min ago';
  if (s < 129600) return Math.round(s / 3600) + ' h ago';
  return Math.round(s / 86400) + ' d ago';
}

function fillSelect(el, opt, off) {
  el.textContent = '';
  for (const o of (opt && opt.options) || []) {
    const e = h('option', '', o.name);
    e.value = o.value;
    el.appendChild(e);
  }
  if (opt) el.value = opt.currentValue;
  el.disabled = off;
}

function fillSettings() {
  const main = views.get(st.sid);
  $('settings').hidden = !st.opened || !main || !main.opts.length;
  const name = main && (main.title || st.cwd.split('/').filter(Boolean).pop());
  $('settingscap').textContent = name ? 'Current session: ' + name : 'Current session';
  fillSelect($('model'), option(main, 'model'), isBusy(main));
  fillSelect($('effort'), option(main, 'effort'), isBusy(main));
  $('actions').hidden = !st.opened;
}

async function openSheet() {
  openPanel('Sessions', 'p-sessions');
  fillSettings();
  drawPush();
  if (!$('cwd').value) $('cwd').value = st.cwd || st.defaultCwd;
  const box = $('sessions');
  box.textContent = '';
  if (!st.connected) { box.appendChild(h('div', 'note', 'Not connected.')); return; }
  let l;
  try { l = await call('session/list', {}); } catch (err) { box.appendChild(h('div', 'note err', errText(err))); return; }
  box.textContent = '';
  const saved = h('details');
  const summary = saved.appendChild(h('summary'));
  let runningCount = 0, savedCount = 0;
  for (const s of l.sessions || []) {
    const running = s._meta && s._meta.agent;
    const b = h('button', s.sessionId === st.sid ? 'current' : '');
    b.appendChild(h('span', 't', s.title || '(no messages)'));
    const sub = h('span', 's');
    if (running) sub.appendChild(h('span', 'run', 'running · '));
    sub.appendChild(document.createTextNode([ago(s.updatedAt), s.cwd].filter(Boolean).join(' · ')));
    b.appendChild(sub);
    b.onclick = () => { closeSheet(); if (s.sessionId !== st.sid) connect(s.sessionId); };
    if (running) { box.appendChild(b); runningCount++; }
    else { saved.appendChild(b); savedCount++; }
  }
  if (!runningCount) box.appendChild(h('div', 'note', 'No running sessions.'));
  if (savedCount) {
    summary.textContent = 'Saved sessions (' + savedCount + ')';
    box.appendChild(saved);
  }
}

$('menu').onclick = openSheet;
$('newbtn').onclick = () => { openSheet(); $('cwd').focus(); };
$('sheetclose').onclick = closeSheet;
sheet.addEventListener('click', (e) => { if (e.target === sheet) closeSheet(); });

// startNew starts a session in cwd. Each session has an agent of its own, so
// with one on screen a new hub is opened for it.
function startNew(cwd) {
  want.newCwd = cwd;
  if (st.opened || !st.connected) connect('');
  else ensure();
}

$('newform').addEventListener('submit', (e) => {
  e.preventDefault();
  const cwd = $('cwd').value.trim();
  if (!cwd) return;
  closeSheet();
  startNew(cwd);
});

for (const kind of ['model', 'effort']) {
  $(kind).addEventListener('change', (e) => {
    e.target.disabled = true;
    request('session/set_config_option', { sessionId: st.sid, configId: kind, value: e.target.value });
  });
}

for (const b of $('actions').querySelectorAll('button')) {
  b.onclick = () => {
    closeSheet();
    if (b.dataset.cmd === 'fork') { input.value = '/fork '; input.focus(); drawSuggest(); refreshSend(); } else command('/' + b.dataset.cmd);
  };
}

const row = (k, v) => { const r = h('div', 'kv'); r.appendChild(h('span', 'k', k)); r.appendChild(h('span', 'v', v)); return r; };
const secs = (s) => (s < 90 ? Math.round(s) + 's' : s < 5400 ? Math.round(s / 60) + 'm' : (s / 3600).toFixed(1) + 'h');

function openJobs(all) {
  openPanel('Jobs', 'p-dyn');
  const box = $('p-dyn');
  box.textContent = '';
  const finished = st.jobs.filter((j) => j.done).length; // the agent has dealt with these
  for (const j of st.jobs.filter((x) => all === true || !x.done)) {
    const b = h('button', 'item');
    b.appendChild(h('span', 't', 'job ' + j.id + ' · ' + j.state + ' · ' + secs(j.seconds || 0)));
    b.appendChild(h('span', 's', j.command || j.name || ''));
    b.onclick = () => openJob(j.id);
    box.appendChild(b);
  }
  if (finished && all !== true) {
    const b = h('button', 'item', '… ' + finished + ' finished job' + (finished === 1 ? '' : 's'));
    b.onclick = () => openJobs(true);
    box.appendChild(b);
  }
}

// openJob shows one job, read again every second while it is open.
function openJob(id) {
  openPanel('Job ' + id, 'p-dyn');
  const box = $('p-dyn');
  box.textContent = 'reading…';
  const draw = async () => {
    let j;
    try {
      const r = await call('_studio-agent/jobs', { sessionId: st.sid, details: true, output: true });
      j = (r.details || []).find((x) => x.id === id);
    } catch (err) { box.textContent = errText(err); return; }
    if (!j) { box.textContent = 'This job is gone.'; return; }
    const out = box.querySelector('pre'), top = out ? out.scrollTop : -1;
    box.textContent = '';
    box.appendChild(row('state', j.state + (j.state === 'exited' ? ' (' + j.exit + ')' : '') + ' · ' + secs(j.seconds || 0)));
    box.appendChild(row('command', j.command || ''));
    if (j.watch) box.appendChild(row('watch', j.watch));
    if (j.log) box.appendChild(row('log', j.log));
    const pre = h('pre', 'out', j.output || '(no output yet)');
    box.appendChild(pre);
    pre.scrollTop = top < 0 ? pre.scrollHeight : top;
    if (j.state === 'running') {
      const stop = h('button', 'danger', 'Stop this job');
      stop.onclick = async () => {
        stop.disabled = true;
        try { await call('_studio-agent/job_stop', { sessionId: st.sid, id }); } catch (err) { banner(errText(err)); }
        draw();
        poll();
      };
      box.appendChild(stop);
    }
  };
  draw();
  sheetTimer = setInterval(draw, 1000);
}

async function openContext() {
  if (!st.caps.context) { note(view(st.sid), 'this agent does not report its context'); return; }
  openPanel('Context', 'p-dyn');
  const box = $('p-dyn');
  box.textContent = 'reading…';
  let c;
  try { c = await call('_studio-agent/context', { sessionId: st.sid }); } catch (err) { box.textContent = errText(err); return; }
  box.textContent = '';
  box.appendChild(row('used', kTokens(c.used) + ' of ' + kTokens(c.limit) + ' tokens'));
  box.appendChild(row('warns at', kTokens(c.warnAt)));
  box.appendChild(row('compacts at', kTokens(c.compactAt)));
  box.appendChild(row('messages', String(c.messages || 0)));
  box.appendChild(row('compactions', String(c.compactions || 0)));
  const parts = Object.entries(c.parts || {}).sort((a, b) => (b[1].tokens || 0) - (a[1].tokens || 0));
  for (const [name, p] of parts) {
    const r = row(name, kTokens(p.tokens));
    const bar = h('span', 'bar');
    bar.style.width = Math.max(1, Math.round(100 * (p.tokens || 0) / Math.max(1, c.used))) + '%';
    r.appendChild(bar);
    box.appendChild(r);
  }
}

// ---- notifications ---------------------------------------------------------

// The server pushes a notice (a turn ended, a command waits for an answer)
// when no page has its stream open. That needs a service worker, which a
// browser gives only to a page served over HTTPS, and on an iPhone only to
// one added to the Home Screen.
const pushOK = 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window;
let swReg = null;
if (pushOK) navigator.serviceWorker.register('sw.js').then((r) => { swReg = r; }, () => {});

function keyBytes(b64url) {
  const s = atob(b64url.replace(/-/g, '+').replace(/_/g, '/'));
  return Uint8Array.from(s, (c) => c.charCodeAt(0));
}

const pushApi = (path, sub) => fetch('/api/push/' + path + '?token=' + encodeURIComponent(token), { method: 'POST', body: JSON.stringify(sub) });

async function drawPush() {
  const box = $('push');
  box.textContent = '';
  const say = (t) => box.appendChild(h('div', 'hint', t));
  const button = (label, fn) => {
    const b = h('button', '', label);
    b.onclick = async () => { b.disabled = true; try { await fn(); } catch (err) { say(errText(err)); } drawPush(); };
    box.appendChild(b);
  };
  if (!st.pushKey) { say('This server keeps no notification subscriptions.'); return; }
  if (!pushOK) {
    say(window.isSecureContext
      ? 'This browser has no push notifications here. On an iPhone, add the page to the Home Screen (Share, Add to Home Screen) and open it from there.'
      : 'Notifications need HTTPS: put `tailscale serve` in front of the server and open its https://…ts.net address.');
    return;
  }
  const reg = swReg || await navigator.serviceWorker.ready;
  let sub = await reg.pushManager.getSubscription();
  // A server with a new key cannot use a subscription made for the old one.
  const sameKey = (x) => {
    const k = x.options && x.options.applicationServerKey;
    if (!k) return true;
    const a = new Uint8Array(k), b = keyBytes(st.pushKey);
    return a.length === b.length && a.every((v, i) => v === b[i]);
  };
  const subscribe = async () => {
    sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(st.pushKey) });
    const r = await pushApi('subscribe', sub.toJSON());
    if (!r.ok) throw new Error((await r.text()).trim());
  };
  if (sub && Notification.permission === 'granted' && !sameKey(sub)) {
    try { await sub.unsubscribe(); await subscribe(); } catch (err) { sub = null; say('The server has a new key and subscribing again failed: ' + errText(err)); }
  }
  if (sub && Notification.permission === 'granted') {
    // The server may have a new key, or have lost this browser: tell it again.
    await pushApi('subscribe', sub.toJSON());
    say('Notifications are on: this device hears when a turn ends or a command waits for you while the page is closed.');
    button('Send a test', async () => {
      const r = await (await pushApi('test', sub.toJSON())).json();
      const a = (r || [])[0];
      if (!a) { banner('The server does not know this browser. Turn notifications off and on again.'); return; }
      banner(a.status >= 200 && a.status < 300 ? 'Sent; it should show in a moment.' : 'The push service (' + (a.host || '?') + ') answered ' + (a.status || 'nothing') + ': ' + (a.detail || ''));
    });
    button('Turn off', async () => { await pushApi('unsubscribe', sub.toJSON()); await sub.unsubscribe(); });
    return;
  }
  if (Notification.permission === 'denied') { say('Notifications are blocked for this page in the browser settings.'); return; }
  button('Notify this device', async () => {
    if (await Notification.requestPermission() !== 'granted') return;
    if (sub) await sub.unsubscribe();
    await subscribe();
  });
}

// ---- go --------------------------------------------------------------------

(function main() {
  let sid = decodeURIComponent(location.hash.slice(1));
  if (!sid) { try { sid = localStorage.getItem('studio-agent-session') || ''; } catch { /* private mode */ } }
  refresh();
  connect(sid);
})();

// A notification that is tapped opens the page at its session.
addEventListener('hashchange', () => {
  const sid = decodeURIComponent(location.hash.slice(1));
  if (sid && sid !== st.sid) connect(sid);
});
