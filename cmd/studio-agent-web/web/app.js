// The page is an Agent Client Protocol client. The server it came from passes
// each JSON-RPC message between it and a studio-agent: the agent's messages
// arrive as server-sent events on /api/stream, the page's go to /api/send.
'use strict';

const $ = (id) => document.getElementById(id);
const log = $('log'), input = $('input'), sendBtn = $('send'), stopBtn = $('stop');

// ---- the connection --------------------------------------------------------

let es = null;          // the EventSource of the current connection
let gen = 0;            // counts connections; what an older one delivers is dropped
let token = '';         // the server's page token, from /api/info
let connId = '';        // names the connection in /api/send
let nextId = 1;
let pending = new Map(); // request id -> {resolve, reject}
let sendChain = Promise.resolve(); // messages are posted one at a time, in order
let retry = 0;          // reconnect attempts since the last good connection
let retryTimer = 0;
let wantOpen = true;    // false once the user or another client ended the connection
let pendingNew = '';    // the directory of a session to start once a new agent answers

const st = {
  sid: '',        // the session on screen
  cwd: '',
  title: '',
  busy: false,
  phase: '',      // what the agent says it is doing between model calls
  opts: [],       // the session's config options
  usage: null,
  defaultCwd: '',
  connected: false,
};

function connect(session) {
  clearTimeout(retryTimer);
  if (es) es.close();
  const my = ++gen;
  wantOpen = true;
  connId = '';
  failPending('the connection was replaced');
  sendChain = Promise.resolve();
  st.connected = false;
  st.busy = false;
  st.phase = '';
  setStatus();
  // The server's token (new at every server start) goes on both URLs; only
  // this origin can read it, so no other site's page can open the stream.
  fetch('/api/info', { cache: 'no-store' }).then((r) => r.json()).then((info) => {
    if (my !== gen) return;
    token = info.token || '';
    if (info.cwd) st.defaultCwd = info.cwd;
    openStream(session, my);
  }, () => {
    if (my === gen) lost('', true);
  });
}

function openStream(session, my) {
  es = new EventSource('/api/stream?token=' + encodeURIComponent(token) + (session ? '&session=' + encodeURIComponent(session) : ''));
  es.addEventListener('hello', (e) => {
    if (my !== gen) return;
    connId = JSON.parse(e.data).conn;
    start(session).catch((err) => {
      if (my !== gen) return;
      note(errText(err), true);
      st.connected = true; // the agent answers; only the session failed
      st.sid = '';
      pendingNew = '';
      try { localStorage.removeItem('studio-agent-session'); } catch { /* private mode */ }
      history.replaceState(null, '', location.pathname);
      setStatus();
      openSheet();
    });
  });
  es.addEventListener('closed', (e) => {
    if (my !== gen) return;
    const why = JSON.parse(e.data).error;
    lost(why ? 'The agent ended:\n' + why : 'The agent ended.', false);
  });
  es.onmessage = (e) => {
    if (my !== gen) return;
    let msg;
    try { msg = JSON.parse(e.data); } catch { return; }
    receive(msg);
  };
  es.addEventListener('ping', () => { if (my === gen) heard = Date.now(); });
  es.onerror = () => {
    if (my !== gen) return;
    if (es.readyState === EventSource.CLOSED) {
      // The browser gave up: the server answered with an HTTP error, whose
      // text EventSource does not show. Do not retry forever; offer the
      // sessions sheet so another session or a new one can be chosen.
      lost('The server refused the connection (is the session id in the address valid?).', false);
      st.sid = '';
      openSheet();
      return;
    }
    lost('', true);
  };
  heard = Date.now();
}

// The server writes a ping event every 15 seconds. A stream that has said
// nothing for far longer is dead (a phone that slept leaves sockets that never
// report it), so it is opened anew.
let heard = 0;
const quietLimit = 45000;
setInterval(() => {
  if (es && wantOpen && Date.now() - heard > quietLimit) { retry = 0; lost('', true); }
}, 5000);

// lost ends the connection. With again it is opened anew, after a wait that
// grows; without, a banner offers to.
function lost(why, again) {
  if (es) es.close();
  es = null;
  gen++;
  connId = '';
  st.connected = false;
  st.busy = false;
  failPending('the connection was lost');
  if (!wantOpen) again = false;
  setBusy(false);
  if (again) {
    const wait = Math.min(1000 * 2 ** retry, 15000);
    retry++;
    setStatus('reconnecting…');
    if (retry > 3) banner('The server does not answer. Still trying.');
    clearTimeout(retryTimer);
    retryTimer = setTimeout(() => connect(st.sid), retry === 1 ? 300 : wait);
  } else {
    setStatus('not connected');
    banner(why || 'Not connected.', 'Reconnect', () => connect(st.sid));
  }
}

function failPending(why) {
  for (const p of pending.values()) p.reject(new Error(why));
  pending = new Map();
}

function post(msg) {
  const c = connId, my = gen;
  sendChain = sendChain.then(async () => {
    if (my !== gen) return;
    const r = await fetch('/api/send?token=' + encodeURIComponent(token) + '&conn=' + c, { method: 'POST', body: JSON.stringify(msg) });
    if (!r.ok) throw new Error((await r.text()).trim() || 'HTTP ' + r.status);
  }).catch((err) => {
    if (my !== gen) return;
    if (msg.id !== undefined && pending.has(msg.id)) {
      pending.get(msg.id).reject(err);
      pending.delete(msg.id);
    }
    lost('', true);
  });
}

function request(method, params) {
  const id = nextId++;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    post({ jsonrpc: '2.0', id, method, params });
  });
}

function notify(method, params) { post({ jsonrpc: '2.0', method, params }); }

function errText(err) {
  if (!err) return 'unknown error';
  let t = err.message || String(err);
  if (err.data && typeof err.data === 'object' && err.data.detail) t += '\n' + err.data.detail;
  return t;
}

// start greets the agent, then opens the session or, with none, the list.
async function start(session) {
  await request('initialize', {
    protocolVersion: 1,
    clientInfo: { name: 'studio-agent-web', version: 'dev' },
    clientCapabilities: {},
  });
  st.connected = true;
  retry = 0;
  hideBanner();
  if (!session) {
    st.sid = '';
    clearLog();
    if (pendingNew) {
      const cwd = pendingNew;
      pendingNew = '';
      await newSession(cwd);
      return;
    }
    setStatus();
    openSheet();
    return;
  }
  await keepRunning();
  // The session keeps the directory it started in; ask which.
  let cwd = st.defaultCwd, title = '';
  try {
    const l = await request('session/list', {});
    for (const s of l.sessions || []) {
      if (s.sessionId === session) { cwd = s.cwd || cwd; title = s.title || ''; }
    }
  } catch { /* the load says what is wrong */ }
  clearLog();
  st.sid = session; // the conversation is replayed before the load answers
  st.cwd = cwd;
  st.title = title;
  const r = await request('session/load', { sessionId: session, cwd, mcpServers: [] });
  opened(session, r);
}

// keepRunning asks the agent to go on when this page leaves (a phone that
// sleeps, a closed tab): the turn continues, and opening the session again
// attaches to it. An agent without the method ends with the page instead.
async function keepRunning() {
  try { await request('_studio-agent/detach', {}); } catch { /* not kept */ }
}

async function newSession(cwd) {
  await keepRunning();
  const r = await request('session/new', {
    cwd, mcpServers: [],
    // Someone is typing: the agent may ask before a destructive command.
    _meta: { confirm: 'destructive', mode: 'interactive' },
  });
  clearLog();
  st.cwd = cwd;
  st.title = '';
  opened(r.sessionId, r);
}

function opened(sid, r) {
  st.sid = sid;
  st.opts = r.configOptions || [];
  remember(sid);
  endStream();
  if (!log.children.length) empty('Send a message to start.');
  setStatus();
  setBusy(st.busy);
  scrollDown(true);
}

function remember(sid) {
  history.replaceState(null, '', '#' + sid);
  try { localStorage.setItem('studio-agent-session', sid); } catch { /* private mode */ }
}

// ---- what the agent sends --------------------------------------------------

function receive(msg) {
  if (msg.method === undefined) {
    const p = pending.get(msg.id);
    if (!p) return;
    pending.delete(msg.id);
    if (msg.error) p.reject(Object.assign(new Error(msg.error.message), { data: msg.error.data, code: msg.error.code }));
    else p.resolve(msg.result || {});
    return;
  }
  const p = msg.params || {};
  if (msg.id !== undefined) {
    if (msg.method === 'session/request_permission') ask(msg.id, p);
    else post({ jsonrpc: '2.0', id: msg.id, error: { code: -32601, message: msg.method + ' is not supported by this client' } });
    return;
  }
  switch (msg.method) {
    case 'session/update':
      if (p.sessionId === st.sid) update(p.update || {});
      break;
    case '_studio-agent/woken_turn': // a turn the agent started, or one found running
      if (p.sessionId === st.sid) { if (!p.running) turnEnded(); setBusy(!!p.running); }
      break;
    case '_studio-agent/status':
      if (p.sessionId === st.sid) { st.phase = p.status || ''; setStatus(); }
      break;
    case '_studio-agent/steered':
      for (const id of p.steerIds || []) {
        const el = steers.get(id);
        if (el) { el.classList.remove('queued'); el.querySelector('.tag').textContent = 'read mid-turn'; steers.delete(id); }
      }
      break;
    case '_studio-agent/detached':
      wantOpen = false;
      lost('This session was opened somewhere else.', false);
      break;
  }
}

// The entry text is streaming into, and its kind.
let cur = null, curKind = '';
const calls = new Map();  // toolCallId -> its element
const steers = new Map(); // steerId -> its element

function endStream() { cur = null; curKind = ''; }

function update(u) {
  switch (u.sessionUpdate) {
    case 'user_message_chunk': {
      if (curKind !== 'user') { cur = userEntry(); curKind = 'user'; }
      addContent(cur, u.content);
      break;
    }
    case 'agent_message_chunk':
      if (u.content && u.content.type === 'text') stream('agent', u.content.text);
      break;
    case 'agent_thought_chunk':
      if (u.content && u.content.type === 'text') stream('thought', u.content.text);
      break;
    case 'tool_call':
      endStream();
      toolCall(u);
      break;
    case 'tool_call_update':
      toolUpdate(u);
      break;
    case 'usage_update':
      st.usage = u;
      setStatus();
      break;
    case 'config_option_update':
      st.opts = u.configOptions || st.opts;
      setStatus();
      break;
  }
}

function add(el) {
  const e = log.querySelector('.empty');
  if (e) e.remove();
  const stick = nearBottom();
  log.appendChild(el);
  if (stick) scrollDown();
  return el;
}

function h(tag, cls, text) {
  const el = document.createElement(tag);
  if (cls) el.className = cls;
  if (text !== undefined) el.textContent = text;
  return el;
}

function empty(text) { log.appendChild(h('div', 'empty', text)); }

function clearLog() {
  log.textContent = '';
  calls.clear();
  steers.clear();
  endStream();
  st.usage = null;
}

function note(text, isErr) {
  endStream();
  return add(h('div', 'note' + (isErr ? ' err' : ''), text));
}

function userEntry() { return add(h('div', 'user')); }

function addContent(el, c) {
  if (!c) return;
  if (c.type === 'text') el.appendChild(document.createTextNode(c.text));
  else if (c.type === 'image') {
    const img = h('img');
    img.src = 'data:' + c.mimeType + ';base64,' + c.data;
    img.alt = 'attached image';
    el.appendChild(img);
  }
}

// stream adds text to the reply or the reasoning being written.
function stream(kind, text) {
  if (curKind !== kind) {
    if (kind === 'agent') cur = add(h('div', 'agent'));
    else {
      cur = add(h('details', 'thought'));
      cur.appendChild(h('summary'));
      cur.appendChild(h('div', 'body'));
    }
    cur.raw = '';
    curKind = kind;
  }
  cur.raw += text;
  paint(cur, kind);
}

// paint draws a streaming entry once a frame, however many chunks came.
function paint(el, kind) {
  if (el.painting) return;
  el.painting = true;
  requestAnimationFrame(() => {
    el.painting = false;
    const stick = nearBottom();
    if (kind === 'agent') el.innerHTML = markdown(el.raw);
    else {
      const t = el.raw.trim();
      el.firstChild.textContent = t.split('\n')[0];
      el.lastChild.textContent = t;
    }
    if (stick) scrollDown();
  });
}

function toolCall(u) {
  const el = h('details', 'call');
  const sum = h('summary');
  sum.appendChild(h('span', 'dot'));
  const col = h('span', 'sum');
  const input = u.rawInput && u.rawInput.command;
  col.appendChild(h('span', 'cmd', input || u.title || 'command'));
  col.appendChild(h('span', 'tail'));
  sum.appendChild(col);
  el.appendChild(sum);
  el.appendChild(h('pre', 'out'));
  el.appendChild(h('div', 'diffs'));
  calls.set(u.toolCallId, el);
  add(el);
  toolUpdate(u);
}

function toolUpdate(u) {
  const el = calls.get(u.toolCallId);
  if (!el) return;
  const stick = nearBottom();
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
    const lines = text.trimEnd().split('\n');
    el.querySelector('.tail').textContent = lines.slice(-3).join('\n');
  }
  if (stick) scrollDown();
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

// ask puts a permission question to the user; the answer goes back under id.
function ask(id, p) {
  endStream();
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
      post({ jsonrpc: '2.0', id, result: { outcome: { outcome: 'selected', optionId: o.optionId } } });
      box.classList.add('done');
      opts.remove();
      box.appendChild(h('div', '', 'Answered: ' + o.name));
    };
    opts.appendChild(b);
  }
  box.appendChild(opts);
  add(box);
  scrollDown(true);
}

// turnEnded drops the questions nobody answered: the agent no longer waits.
function turnEnded() {
  for (const box of log.querySelectorAll('.perm:not(.done)')) {
    box.classList.add('done');
    const o = box.querySelector('.opts');
    if (o) o.remove();
    box.appendChild(h('div', '', 'Not answered.'));
  }
  st.phase = '';
  endStream();
}

// ---- markdown --------------------------------------------------------------

function esc(s) {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function inline(s) {
  const codes = [];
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

function setBusy(b) {
  st.busy = b;
  stopBtn.hidden = !b;
  input.placeholder = !st.sid ? 'Pick or start a session' : b ? 'Steer the agent' : 'Message the agent';
  refreshSend();
  setStatus();
}

function refreshSend() {
  sendBtn.disabled = !st.connected || !st.sid || (!input.value.trim() && !images.length);
}

function send() {
  const text = input.value.trim();
  if (sendBtn.disabled) return;
  const sid = st.sid, steer = st.busy;
  const prompt = [];
  if (text) prompt.push({ type: 'text', text });
  for (const im of images) prompt.push({ type: 'image', mimeType: im.mimeType, data: im.data });
  endStream();
  const el = userEntry();
  for (const c of prompt) addContent(el, c);
  const params = { sessionId: sid, prompt };
  if (steer) {
    const steerId = 'web-' + Date.now() + '-' + (++steerSeq);
    params._meta = { steer: true, steerId };
    el.classList.add('queued');
    el.appendChild(h('span', 'tag', 'queued until the agent reads it'));
    steers.set(steerId, el);
  }
  input.value = '';
  images = [];
  drawThumbs();
  grow();
  refreshSend();
  scrollDown(true);
  if (!st.title && text) { st.title = text.split('\n')[0].slice(0, 80); setStatus(); }
  if (!steer) setBusy(true);
  request('session/prompt', params).then((r) => {
    if (steer || sid !== st.sid) return; // a steer's turn is the one already running
    turnEnded();
    setBusy(false);
    if (r.stopReason && r.stopReason !== 'end_turn') note(r.stopReason === 'cancelled' ? 'stopped' : 'ended: ' + r.stopReason);
  }).catch((err) => {
    if (sid !== st.sid || !st.connected) return;
    if (steer) { el.classList.remove('queued'); el.querySelector('.tag').textContent = 'not sent'; }
    note(errText(err), true);
    if (!steer) { turnEnded(); setBusy(false); }
  });
}

sendBtn.onclick = send;
stopBtn.onclick = () => { if (st.sid) notify('session/cancel', { sessionId: st.sid }); };

const touch = matchMedia('(pointer: coarse)').matches;
input.addEventListener('keydown', (e) => {
  // On a phone the return key makes a new line and the button sends.
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && !touch) { e.preventDefault(); send(); }
});
input.addEventListener('input', () => { grow(); refreshSend(); });

function grow() {
  input.style.height = 'auto';
  input.style.height = Math.min(input.scrollHeight + 2, innerHeight * 0.4) + 'px';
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
    try { images.push(await loadImage(f)); } catch (err) { note(errText(err), true); }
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

function option(id) { return st.opts.find((o) => o.id === id); }

function modelLabel() {
  const m = option('model');
  if (!m) return '';
  const v = (m.options || []).find((o) => o.value === m.currentValue);
  let name = v ? v.name.replace(/^[^:]*: /, '').replace(/^claude-/, '') : m.currentValue;
  const e = option('effort');
  if (e && e.currentValue && e.currentValue !== 'default') name += ' ' + e.currentValue;
  return name;
}

const kTokens = (n) => Math.floor(n / 1000) + 'k';
const money = (c) => '$' + (c > 0 && c < 0.01 ? c.toFixed(4) : c.toFixed(2));

function setStatus(text) {
  const s = $('status');
  $('title').textContent = st.sid ? (st.title || st.cwd.split('/').filter(Boolean).pop() || 'session') : 'studio-agent';
  if (text === undefined) {
    if (!st.connected) text = 'connecting…';
    else if (!st.sid) text = 'no session';
    else {
      const parts = [st.busy ? (st.phase ? st.phase + '…' : 'working…') : 'ready'];
      const m = modelLabel();
      if (m) parts.push(m);
      const u = st.usage;
      if (u && u.size) parts.push(kTokens(u.used || 0) + '/' + kTokens(u.size));
      if (u && u.cost) parts.push(money(u.cost.amount));
      text = parts.join(' · ');
    }
  }
  s.textContent = text;
  s.classList.toggle('working', st.connected && st.busy);
}

function banner(text, action, fn) {
  const b = $('banner');
  b.textContent = '';
  b.appendChild(h('span', '', text));
  if (action) {
    const btn = h('button', '', action);
    btn.onclick = () => { hideBanner(); fn(); };
    b.appendChild(btn);
  }
  b.hidden = false;
}
function hideBanner() { $('banner').hidden = true; }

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

// A phone ends a sleeping page's connection; coming back opens it again.
document.addEventListener('visibilitychange', () => {
  if (document.hidden || !wantOpen) return;
  if (!es) { retry = 0; connect(st.sid); }
  else if (Date.now() - heard > quietLimit) { retry = 0; lost('', true); }
});

// ---- the sessions sheet ----------------------------------------------------

const sheet = $('sheet');

function ago(iso) {
  const s = (Date.now() - new Date(iso).getTime()) / 1000;
  if (!(s >= 0)) return '';
  if (s < 90) return 'just now';
  if (s < 5400) return Math.round(s / 60) + ' min ago';
  if (s < 129600) return Math.round(s / 3600) + ' h ago';
  return Math.round(s / 86400) + ' d ago';
}

function fillSelect(el, opt) {
  el.textContent = '';
  for (const o of (opt && opt.options) || []) {
    const e = h('option', '', o.name);
    e.value = o.value;
    el.appendChild(e);
  }
  if (opt) el.value = opt.currentValue;
  el.disabled = st.busy;
}

async function openSheet() {
  sheet.hidden = false;
  $('settings').hidden = !st.sid || !st.opts.length;
  fillSelect($('model'), option('model'));
  fillSelect($('effort'), option('effort'));
  if (!$('cwd').value) $('cwd').value = st.cwd || st.defaultCwd;
  const box = $('sessions');
  box.textContent = '';
  if (!st.connected) { box.appendChild(h('div', 'note', 'Not connected.')); return; }
  let l;
  try { l = await request('session/list', {}); } catch (err) { box.appendChild(h('div', 'note err', errText(err))); return; }
  box.textContent = '';
  if (!(l.sessions || []).length) box.appendChild(h('div', 'note', 'No sessions yet.'));
  for (const s of l.sessions || []) {
    const b = h('button', s.sessionId === st.sid ? 'current' : '');
    b.appendChild(h('span', 't', s.title || '(no messages)'));
    const sub = h('span', 's');
    if (s._meta && s._meta.agent) sub.appendChild(h('span', 'run', 'running · '));
    sub.appendChild(document.createTextNode([ago(s.updatedAt), s.cwd].filter(Boolean).join(' · ')));
    b.appendChild(sub);
    b.onclick = () => { closeSheet(); if (s.sessionId !== st.sid) connect(s.sessionId); };
    box.appendChild(b);
  }
}
function closeSheet() { sheet.hidden = true; }

$('menu').onclick = openSheet;
$('newbtn').onclick = () => { openSheet(); $('cwd').focus(); };
$('sheetclose').onclick = closeSheet;
sheet.addEventListener('click', (e) => { if (e.target === sheet) closeSheet(); });

$('newform').addEventListener('submit', async (e) => {
  e.preventDefault();
  const cwd = $('cwd').value.trim();
  if (!cwd || !st.connected) return;
  closeSheet();
  try {
    if (st.sid) {
      // Each session gets its own agent, so the one on screen keeps its own.
      pendingNew = cwd;
      st.sid = '';
      connect('');
    } else {
      await newSession(cwd);
    }
  } catch (err) {
    note(errText(err), true);
    openSheet();
  }
});

for (const kind of ['model', 'effort']) {
  $(kind).addEventListener('change', async (e) => {
    const value = e.target.value;
    e.target.disabled = true;
    try {
      const r = await request('session/set_config_option', { sessionId: st.sid, configId: kind, value });
      st.opts = r.configOptions || st.opts;
      note(kind + ': ' + (kind === 'model' ? modelLabel() : value));
    } catch (err) {
      note(errText(err), true);
    }
    fillSelect($('model'), option('model'));
    fillSelect($('effort'), option('effort'));
    setStatus();
  });
}

// ---- go --------------------------------------------------------------------

(async function main() {
  let sid = decodeURIComponent(location.hash.slice(1));
  if (!sid) { try { sid = localStorage.getItem('studio-agent-session') || ''; } catch { /* private mode */ } }
  setBusy(false);
  connect(sid);
})();
