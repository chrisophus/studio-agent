// Draws a conversation (core/conversation.js) as elements. An entry keeps its
// element while it lives, so what the user opened, selected or scrolled stays.
import { diffLines } from './core/diff.js';
import { foldRows } from './core/fold.js';
import { ago } from './core/format.js';
import { markdown } from './markdown.js';

export function h(tag, cls, text) {
  const el = document.createElement(tag);
  if (cls) el.className = cls;
  if (text !== undefined) el.textContent = text;
  return el;
}

// Drawing keeps the elements of one conversation. actions are what its
// buttons do: answer(key, optionId), and unsteer(steerId) where the agent
// can give a steer back.
export class Drawing {
  constructor(conversation, actions) {
    this.conversation = conversation;
    this.actions = actions;
    this.el = h('div', 'view');
    this.els = new Map(); // entry id -> {el, entry}: the entry it was drawn from
    this.version = -1;
    this.empty = h('div', 'empty', 'Send a message to start.');
    conversation.held = (e) => { const d = this.els.get(e.id); return !!d && d.el.open; };
  }

  // draw brings the elements up to date with the conversation.
  draw() {
    const c = this.conversation;
    if (this.version === c.version && this.ready === c.ready) return;
    this.version = c.version;
    this.ready = c.ready;
    const gone = new Set(this.els.keys());
    const list = foldRows(c.entries).map((row) => {
      if (row.entry) { gone.delete(row.entry.id); return this.entry(row.entry); }
      const els = row.fold.map((e) => { gone.delete(e.id); return this.entry(e); });
      // The first line there is keeps its place, open or shut.
      let box = els.map((el) => el.parentNode).find((p) => p && p !== this.el && !this.used.has(p));
      if (!box) {
        box = h('details', 'fold');
        box.appendChild(h('summary'));
      }
      this.used.add(box);
      if (box.firstChild.textContent !== row.line) box.firstChild.textContent = row.line;
      place(box, [box.firstChild, ...els]);
      return box;
    });
    this.used.clear();
    for (const id of gone) this.els.delete(id);
    place(this.el, list.length || !c.ready ? list : [this.empty]);
  }
  used = new Set(); // the fold lines taken in this draw

  entry(e) {
    let d = this.els.get(e.id);
    if (!d) this.els.set(e.id, d = { el: make[e.kind](e, this.actions), entry: null });
    if (d.entry !== e) { fill[e.kind](d.el, e, d.entry || {}, this.actions); d.entry = e; }
    return d.el;
  }
}

// place makes list the children of box, moving as few as it can.
function place(box, list) {
  const wanted = new Set(list);
  for (const el of [...box.children]) if (!wanted.has(el)) el.remove();
  let at = box.firstChild;
  for (const el of list) {
    if (at && at !== el && at.nextSibling === el) { const moved = at; at = el; moved.remove(); }
    if (at === el) at = at.nextSibling;
    else box.insertBefore(el, at);
  }
}

// make builds an entry's element once; fill draws what changed since the
// entry was was.
const make = {
  user: () => h('div', 'user'),
  agent: () => h('div', 'agent'),
  note: () => h('div', 'note'),
  thought() {
    // Open until it folds; a tap shuts it to its first line.
    const el = h('details', 'thought');
    el.open = true;
    const sum = el.appendChild(h('summary'));
    sum.appendChild(h('span', 'label', 'reasoning'));
    sum.appendChild(h('span', 'first'));
    el.appendChild(h('div', 'body'));
    return el;
  },
  call(e) {
    const el = h('details', 'call');
    const sum = h('summary');
    sum.appendChild(h('span', 'dot'));
    const col = h('span', 'sum');
    // One line while the card is shut; a tap shows the command as it ran.
    col.appendChild(h('span', 'cmd', e.line));
    if (e.command) col.appendChild(h('span', 'cmd full', e.command));
    col.appendChild(h('span', 'tail'));
    sum.appendChild(col);
    el.appendChild(sum);
    el.appendChild(h('pre', 'out'));
    el.appendChild(h('div', 'diffs'));
    return el;
  },
  perm(e, actions) {
    const box = h('div', 'perm');
    box.appendChild(h('div', 'what', e.what));
    const opts = box.appendChild(h('div', 'opts'));
    for (const o of e.choices) {
      const b = h('button', o.kind && o.kind.startsWith('allow') ? 'allow' : 'reject', o.name);
      b.onclick = () => {
        for (const x of opts.children) x.disabled = true;
        actions.answer(e.key, o.optionId);
      };
      opts.appendChild(b);
    }
    return box;
  },
};

const steerTag = (e) => ({ queued: 'queued until the agent reads it', read: 'read mid-turn', next: 'runs next', failed: 'not sent: ' + e.error }[e.steer]);

const fill = {
  user(el, e, was, actions) {
    if (e.parts !== was.parts) {
      el.textContent = '';
      for (const p of e.parts) {
        if (p.type === 'text') { el.appendChild(document.createTextNode(p.text)); continue; }
        const img = h('img');
        img.src = 'data:' + p.mimeType + ';base64,' + p.data;
        img.alt = 'attached image';
        el.appendChild(img);
      }
    }
    if (!e.steer) return;
    el.classList.toggle('queued', e.steer === 'queued' || e.steer === 'next');
    for (const x of el.querySelectorAll('.tag, .back')) x.remove();
    el.appendChild(h('span', 'tag', steerTag(e)));
    if (e.steer === 'queued' && e.steerId && actions.unsteer) {
      const back = h('button', 'back', 'take back');
      back.onclick = () => { back.disabled = true; actions.unsteer(e.steerId); };
      el.appendChild(back);
    }
  },
  agent(el, e, was) { if (e.text !== was.text) el.innerHTML = markdown(e.text); },
  note(el, e) {
    el.textContent = e.text;
    el.classList.toggle('err', e.error);
  },
  thought(el, e, was) {
    if (e.text === was.text) return;
    const t = e.text.trim();
    el.querySelector('.first').textContent = t.split('\n')[0];
    el.lastChild.textContent = t;
  },
  call(el, e, was) {
    if (e.status !== was.status) {
      el.classList.remove('running', 'completed', 'failed');
      if (e.status) el.classList.add(e.status);
    }
    if (e.output !== was.output) {
      el.querySelector('.out').textContent = e.output;
      el.querySelector('.tail').textContent = e.output.trimEnd().split('\n').slice(-3).join('\n');
    }
    if (e.diffs !== was.diffs) el.querySelector('.diffs').replaceChildren(...e.diffs.map(diffView));
  },
  perm(el, e) {
    if (e.answer === undefined || el.classList.contains('done')) return;
    el.classList.add('done');
    el.querySelector('.opts').remove();
    el.appendChild(h('div', '', e.answer));
  },
};

const marks = { same: ['', '  '], del: ['d', '- '], add: ['a', '+ '], gap: ['gap', '  '] };

function diffView(d) {
  const box = h('div', 'diff');
  box.appendChild(h('div', 'path', d.path));
  const out = box.appendChild(h('pre'));
  for (const l of diffLines(d)) out.appendChild(h('span', marks[l.kind][0], marks[l.kind][1] + l.text));
  return box;
}

// sessionList draws the sessions to pick from: the running ones, and the
// saved ones folded away. current is the one that is open; pick takes a tap.
export function sessionList({ running, saved }, current, pick) {
  const button = (s, runs) => {
    const b = h('button', s.sessionId === current ? 'current' : '');
    b.appendChild(h('span', 't', s.title || '(no messages)'));
    const sub = h('span', 's');
    if (runs) sub.appendChild(h('span', 'run', 'running · '));
    sub.appendChild(document.createTextNode([ago(s.updatedAt), s.cwd].filter(Boolean).join(' · ')));
    b.appendChild(sub);
    b.onclick = () => pick(s.sessionId);
    return b;
  };
  const list = running.length ? running.map((s) => button(s, true)) : [h('div', 'note', 'No running sessions.')];
  if (saved.length) {
    const box = h('details');
    box.appendChild(h('summary', '', 'Saved sessions (' + saved.length + ')'));
    for (const s of saved) box.appendChild(button(s, false));
    list.push(box);
  }
  return list;
}
