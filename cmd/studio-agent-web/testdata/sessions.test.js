'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const { makeOutbox } = require('../web/outbox.js');

class Element {
  children = [];
  open = false;
  set textContent(text) { this.text = text; this.children = []; }
  appendChild(child) { this.children.push(child); return child; }
  addEventListener() {}
  querySelectorAll() { return []; }
}

async function picker(sessions) {
  const elements = new Map();
  const document = {
    addEventListener() {},
    createElement: (tag) => Object.assign(new Element(), { tag }),
    createTextNode: (text) => text,
    getElementById(id) {
      if (!elements.has(id)) elements.set(id, new Element());
      return elements.get(id);
    },
  };
  const context = vm.createContext({ document, window: {}, navigator: {}, matchMedia: () => ({}), setInterval() {}, clearInterval() {}, makeOutbox, sessions });
  // Load the page code without starting its network connection.
  const app = fs.readFileSync(require.resolve('../web/app.js'), 'utf8').split('// ---- go ---')[0];
  await vm.runInContext(app + `
    st.connected = true;
    call = async (method) => { if (method === 'session/list') return { sessions }; };
    openSheet();
  `, context);
  return elements.get('sessions').children;
}

const saved = { sessionId: 'saved', title: 'Saved' };
const running = { sessionId: 'running', title: 'Running', _meta: { agent: { pid: 123 } } };

test('only running sessions are visible until saved sessions are expanded', async () => {
  const [first, second, details] = await picker([saved, running, { ...running, title: 'Older running' }]);
  assert.equal(first.children[0].text, 'Running');
  assert.equal(second.children[0].text, 'Older running');
  assert.equal(details.tag, 'details');
  assert.equal(details.open, false);
  assert.equal(details.children[0].tag, 'summary');
  assert.equal(details.children[1].children[0].text, 'Saved');
});

test('with only saved sessions the picker says none are running', async () => {
  const [note, details] = await picker([saved]);
  assert.equal(note.text, 'No running sessions.');
  assert.equal(details.tag, 'details');
});
