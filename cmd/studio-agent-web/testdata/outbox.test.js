// Run by TestOutbox (go test) with node, when there is one.
'use strict';
const assert = require('node:assert');
const { test } = require('node:test');
const { makeOutbox } = require('../web/outbox.js');

// rig is an outbox whose posts the test settles by hand.
function rig() {
  const posts = [], timers = [];
  const box = makeOutbox((m) => new Promise((resolve, reject) => posts.push({ m, resolve, reject })), (fn) => timers.push(fn));
  const tick = () => new Promise((r) => setImmediate(r));
  return { box, posts, timers, tick };
}

test('a message queued behind a slow post survives a lost connection, in order', async () => {
  const { box, posts, timers, tick } = rig();
  box.send('a', 'photo', 'k1');
  box.send('a', 'answer', 'k2');
  await tick();
  assert.deepStrictEqual(posts.map((p) => p.m.body), ['photo'], 'one post at a time');
  posts[0].reject(new Error('the phone slept'));
  await tick();
  assert.strictEqual(box.size(), 2, 'nothing is dropped');
  assert.strictEqual(timers.length, 1, 'a retry is set');
  timers.shift()();
  await tick();
  assert.strictEqual(posts[1].m.body, 'photo', 'the failed one goes again first');
  assert.strictEqual(posts[1].m.key, 'k1', 'under the same key');
  posts[1].resolve(true);
  await tick();
  assert.strictEqual(posts[2].m.body, 'answer');
  posts[2].resolve(true);
  await tick();
  assert.strictEqual(box.size(), 0);
  assert.strictEqual(timers.length, 0);
});

test('a post the server did not take is tried again; poke does it at once', async () => {
  const { box, posts, tick } = rig();
  box.send('a', 'one', 'k1');
  await tick();
  posts[0].resolve(false);
  await tick();
  box.poke();
  await tick();
  assert.strictEqual(posts.length, 2);
  posts[1].resolve(true);
  await tick();
  assert.strictEqual(box.size(), 0);
});

test('messages for another agent are dropped when the page moves', async () => {
  const { box, posts, tick } = rig();
  box.send('a', 'one', 'k1');
  box.send('a', 'two', 'k2');
  await tick();
  box.keep('b');
  box.send('b', 'three', 'k3');
  posts[0].reject(new Error('gone'));
  await tick();
  assert.deepStrictEqual(posts.map((p) => p.m.body), ['one', 'three']);
  posts[1].resolve(true);
  await tick();
  assert.strictEqual(box.size(), 0);
});
