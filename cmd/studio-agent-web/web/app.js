// The page: what is drawn around a conversation, and what the user does. The
// client it shows is core/client.js, which knows neither the page nor the
// connection; link.js connects the two, and draw.js draws the conversations.
import { Client } from './core/client.js';
import { errText, secs } from './core/format.js';
import { Suggester } from './core/suggest.js';
import { Drawing, h, sessionList } from './draw.js';
import { Link } from './link.js';

const $ = (id) => document.getElementById(id);
const log = $('log'), input = $('input'), sendBtn = $('send'), stopBtn = $('stop');

let linkState = ''; // what the connection is doing, when the client is not connected
let pushKey = '';
const sugg = new Suggester(); // the guess at the next message

const client = new Client({ name: 'studio-agent-web', version: 'dev' }, {
  send: (msg, key) => link.send(msg, key),
  call: (method, params) => link.call(method, params),
  connect: (session) => link.connect(session),
  ended: (why) => link.ended(why),
  alert: (text) => banner(text),
  pick: () => openSheet(),
  settings: () => fillSettings(),
  context: () => openContext(),
  changed() {
    // Every change, not once a frame: a turn's start and end must both be seen.
    sugg.update(client, () => !input.value, refresh);
    refresh();
  },
  jump() { jumping = true; refresh(); },
  opened(sid) {
    history.replaceState(null, '', '#' + sid);
    try { localStorage.setItem('studio-agent-session', sid); } catch { /* private mode */ }
  },
  forget() {
    try { localStorage.removeItem('studio-agent-session'); } catch { /* private mode */ }
    history.replaceState(null, '', location.pathname);
  },
  restore(text) { input.value = text + (input.value ? '\n' + input.value : ''); grow(); refreshSend(); drawGuess(); },
});

const link = new Link(client, {
  info(i) { pushKey = i.pushKey || ''; },
  state(text) { linkState = text || ''; refresh(); },
  lost: () => banner('The server does not answer. Still trying.', 'Retry now', () => link.resume(), 'conn'),
  back: hideBanner,
  // A banner offers to start again.
  ended(why) {
    const sid = client.sid;
    banner(why, 'Reconnect', () => { client.detachedElsewhere = false; link.connect(sid); });
  },
  refused: (text) => banner(text),
});

// ---- drawing ---------------------------------------------------------------

// refresh draws what changed, once a frame however many changes came.
let drawing = false;
let jumping = false; // the next draw shows the end of the conversation
function refresh() {
  if (drawing) return;
  drawing = true;
  requestAnimationFrame(() => { drawing = false; draw(); });
}

const drawings = new WeakMap(); // conversation -> Drawing

function draw() {
  const v = client.cur;
  const stick = jumping || (client.live && nearBottom());
  jumping = false;
  if (v) {
    let d = drawings.get(v);
    if (!d) {
      drawings.set(v, d = new Drawing(v, {
        answer: (key, optionId) => client.answer(key, optionId),
        unsteer: client.caps.unsteer && ((steerId) => client.unsteer(v.sid, steerId)),
      }));
    }
    d.draw();
    if (log.firstChild !== d.el) log.replaceChildren(d.el);
  } else log.replaceChildren();
  if (stick) scrollDown();
  stopBtn.hidden = !(v && v.busy);
  input.placeholder = client.placeholder;
  refreshSend();
  drawGuess();
  drawStatus();
  drawChips();
}

// The model name in the main session's status is a button: a tap opens the menu
// on the model choice. Its node is kept and only updated in place, so a redraw in the
// middle of a tap or with focus on it loses neither.
const modelBtn = h('button', 'modelbtn', '');
modelBtn.type = 'button';
modelBtn.onclick = async () => { await openSheet(); const sel = $('model'); if (!sel.hidden && !$('settings').hidden) sel.focus(); };
const statusParts = [document.createTextNode(''), modelBtn, document.createTextNode('')];

function drawStatus() {
  const el = $('status'), s = client.status;
  setText($('title'), client.title || (client.sid ? 'session' : 'studio-agent'));
  el.classList.toggle('working', s.working);
  const now = !client.connected && (linkState || (document.hidden && 'paused'));
  if (now || !s.model || client.shown !== client.sid) {
    setText(el, now || s.now.concat(s.model || [], s.numbers).join(' · '));
    return;
  }
  const [pre, btn, post] = statusParts;
  setText(pre, s.now.join(' · ') + ' · ');
  if (btn.textContent !== s.model) {
    btn.textContent = s.model;
    btn.setAttribute('aria-label', 'Change model and effort: ' + s.model);
  }
  setText(post, s.numbers.map((n) => ' · ' + n).join(''));
  if (btn.parentNode !== el) el.replaceChildren(...statusParts);
}

// setText leaves a node alone that shows the text already, unless a button is in it.
function setText(node, text) { if (node.textContent !== text || node.children?.length) node.textContent = text; }

// The chips under the header switch between main and its agents, and open
// the running jobs. They show only when there is something to switch to.
let chipsDrawn = '';
function drawChips() {
  const bar = $('chips'), chips = client.chips;
  if (chipsDrawn === JSON.stringify(chips)) return; // a tap on one is not cut short
  chipsDrawn = JSON.stringify(chips);
  bar.hidden = !chips.length;
  bar.replaceChildren(...chips.map((c) => {
    const b = h('button', 'chip' + (c.on ? ' on' : '') + (c.busy ? ' busy' : ''), c.label);
    b.onclick = () => { if (c.session) client.show(c.session); else if (c.job) openJob(c.job); else openJobs(); };
    return b;
  }));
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
function scrollDown() { log.scrollTop = log.scrollHeight; }

// The on-screen keyboard covers the bottom of the page on a phone: the app
// is sized to the part that stays visible.
const vv = window.visualViewport;
function fit() {
  if (!vv) return;
  const stick = nearBottom();
  document.documentElement.style.setProperty('--vh', vv.height + 'px');
  document.documentElement.style.setProperty('--top', vv.offsetTop + 'px');
  if (stick) scrollDown();
}
if (vv) { vv.addEventListener('resize', fit); vv.addEventListener('scroll', fit); fit(); }

// ---- sending ---------------------------------------------------------------

let images = []; // {mimeType, data} waiting to go with the next message

function refreshSend() { sendBtn.disabled = !client.takes || (!input.value.trim() && !images.length); }

function submit() {
  if (sendBtn.disabled) return;
  const text = input.value.trim(), im = images;
  input.value = '';
  images = [];
  sugg.drop(!text.startsWith('/'));
  client.submit(text, im);
  drawThumbs();
  grow();
  refreshSend();
  drawSuggest();
  drawGuess();
}

sendBtn.onclick = submit;
stopBtn.onclick = () => client.stop();

const touch = matchMedia('(pointer: coarse)').matches;
input.addEventListener('keydown', (e) => {
  const plain = !e.shiftKey && !e.ctrlKey && !e.altKey && !e.metaKey;
  if (plain && (e.key === 'Tab' || e.key === 'ArrowRight') && !input.value && !$('guess').hidden) { e.preventDefault(); takeGuess(); return; }
  // On a phone the return key makes a new line and the button sends.
  if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && !touch) { e.preventDefault(); submit(); }
});
input.addEventListener('input', () => { grow(); refreshSend(); drawSuggest(); drawGuess(); });

// The suggested next message is offered above the input while that is empty.
function drawGuess() {
  const text = !input.value && client.takes && client.shown === client.sid ? sugg.for(client.sid) : '';
  $('guess').hidden = !text;
  setText($('guess'), text);
}
function takeGuess() {
  input.value = sugg.accept();
  grow();
  refreshSend();
  drawGuess();
}
// It is put in the input to be read over and sent, not sent.
$('guess').onclick = () => { takeGuess(); if (!touch) input.focus(); };

function grow() {
  input.style.height = 'auto';
  input.style.height = Math.min(input.scrollHeight + 2, innerHeight * 0.4) + 'px';
}

// drawSuggest lists the commands and skills that match a /word being typed.
function drawSuggest() {
  const box = $('suggest'), hits = client.suggest(input.value) || [];
  box.textContent = '';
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
  const s = client.settings;
  $('settings').hidden = !s;
  $('settingscap').textContent = client.title ? 'Current session: ' + client.title : 'Current session';
  fillSelect($('model'), s && s.model, s && s.locked);
  fillSelect($('effort'), s && s.effort, s && s.locked);
  $('actions').hidden = !client.isOpen;
}

async function openSheet() {
  openPanel('Sessions', 'p-sessions');
  fillSettings();
  drawPush();
  if (!$('cwd').value) $('cwd').value = client.cwd || client.defaultCwd;
  const box = $('sessions');
  box.textContent = '';
  if (!client.connected) { box.appendChild(h('div', 'note', 'Not connected.')); return; }
  try {
    const all = await client.sessions();
    box.replaceChildren(...sessionList(all, client.sid, (sid) => { closeSheet(); if (sid !== client.sid) link.connect(sid); }));
  } catch (err) { box.replaceChildren(h('div', 'note err', errText(err))); }
}

$('menu').onclick = openSheet;
$('newbtn').onclick = () => { openSheet(); $('cwd').focus(); };
$('sheetclose').onclick = closeSheet;
sheet.addEventListener('click', (e) => { if (e.target === sheet) closeSheet(); });

$('newform').addEventListener('submit', (e) => {
  e.preventDefault();
  const cwd = $('cwd').value.trim();
  if (!cwd) return;
  closeSheet();
  client.startNew(cwd);
});

for (const kind of ['model', 'effort']) {
  $(kind).addEventListener('change', (e) => {
    e.target.disabled = true;
    client.setOption(kind, e.target.value);
  });
}

for (const b of $('actions').querySelectorAll('button')) {
  b.onclick = () => {
    closeSheet();
    if (b.dataset.cmd === 'fork') { input.value = '/fork '; input.focus(); drawSuggest(); refreshSend(); } else client.command('/' + b.dataset.cmd);
  };
}

const row = (k, v) => { const r = h('div', 'kv'); r.appendChild(h('span', 'k', k)); r.appendChild(h('span', 'v', v)); return r; };

function openJobs(all) {
  openPanel('Jobs', 'p-dyn');
  const box = $('p-dyn');
  box.textContent = '';
  const finished = client.jobs.filter((j) => j.done).length; // the agent has dealt with these
  for (const j of client.jobs.filter((x) => all === true || !x.done)) {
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
    try { j = await client.job(id); } catch (err) { box.textContent = errText(err); return; }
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
        try { await client.stopJob(id); } catch (err) { banner(errText(err)); }
        draw();
      };
      box.appendChild(stop);
    }
  };
  draw();
  sheetTimer = setInterval(draw, 1000);
}

async function openContext() {
  openPanel('Context', 'p-dyn');
  const box = $('p-dyn');
  box.textContent = 'reading…';
  let rows;
  try { rows = await client.contextReport(); } catch (err) { box.textContent = errText(err); return; }
  box.replaceChildren(...rows.map((x) => {
    const r = row(x.name, x.value);
    if (x.share !== undefined) {
      const bar = h('span', 'bar');
      bar.style.width = Math.max(1, Math.round(100 * x.share)) + '%';
      r.appendChild(bar);
    }
    return r;
  }));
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

const pushApi = (path, sub) => fetch('/api/push/' + path + '?token=' + encodeURIComponent(link.token), { method: 'POST', body: JSON.stringify(sub) });

async function drawPush() {
  const box = $('push');
  box.textContent = '';
  const say = (t) => box.appendChild(h('div', 'hint', t));
  const button = (label, fn) => {
    const b = h('button', '', label);
    b.onclick = async () => { b.disabled = true; try { await fn(); } catch (err) { say(errText(err)); } drawPush(); };
    box.appendChild(b);
  };
  if (!pushKey) { say('This server keeps no notification subscriptions.'); return; }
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
    const a = new Uint8Array(k), b = keyBytes(pushKey);
    return a.length === b.length && a.every((v, i) => v === b[i]);
  };
  const subscribe = async () => {
    sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(pushKey) });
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

let first = decodeURIComponent(location.hash.slice(1));
if (!first) { try { first = localStorage.getItem('studio-agent-session') || ''; } catch { /* private mode */ } }
link.connect(first);
link.watch();

// A notification that is tapped opens the page at its session.
addEventListener('hashchange', () => {
  const sid = decodeURIComponent(location.hash.slice(1));
  if (sid && sid !== client.sid) link.connect(sid);
});
