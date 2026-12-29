// Run by TestSessionPicker (go test) with node, when there is one.
import test from 'node:test';
import assert from 'node:assert/strict';
import { Client } from '../web/core/client.js';

class Element {
  children = [];
  open = false;
  set textContent(text) { this.text = text; this.children = []; }
  appendChild(child) { this.children.push(child); return child; }
}
globalThis.document = {
  createElement: (tag) => Object.assign(new Element(), { tag }),
  createTextNode: (text) => text,
};
const { sessionList } = await import('../web/draw.js');

async function picker(sessions, picked = () => {}) {
  const client = new Client({ name: 'test', version: '' }, { call: async () => ({ sessions }) });
  return sessionList(await client.sessions(), '', picked);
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

test('a tap picks the session', async () => {
  const picked = [];
  const [first] = await picker([running], (sid) => picked.push(sid));
  first.onclick();
  assert.deepEqual(picked, ['running']);
});
