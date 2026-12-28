// Run by TestFinishedWorkFolds (go test) with node, when there is one.
'use strict';
const test = require('node:test');
const assert = require('node:assert');
const { foldKind, foldRuns, foldLine } = require('../web/fold.js');

test('commands, reasoning and answered questions fold; the rest stays', () => {
  const kind = (c) => foldKind(c.split(' '));
  assert.strictEqual(kind('call completed'), 'command');
  assert.strictEqual(kind('call failed'), 'failed');
  assert.strictEqual(kind('thought'), 'thought');
  assert.strictEqual(kind('perm done'), 'note');
  assert.strictEqual(kind('fold'), 'fold');
  for (const c of ['perm', 'user', 'user queued', 'agent', 'note', 'note err']) assert.strictEqual(kind(c), '', c);
});

test('a reply or a prompt ends a run', () => {
  assert.deepStrictEqual(foldRuns(['', 'thought', 'command', '', 'command', '', '']), [[1, 3], [4, 5]]);
  assert.deepStrictEqual(foldRuns(['command', 'command']), [[0, 2]]);
  assert.deepStrictEqual(foldRuns(['', '']), []);
});

test('a line takes in what is beside it, and is left alone otherwise', () => {
  assert.deepStrictEqual(foldRuns(['fold', 'command', '']), [[0, 2]]);
  assert.deepStrictEqual(foldRuns(['command', 'fold']), [[0, 2]]);
  assert.deepStrictEqual(foldRuns(['fold', '', 'fold']), []);
});

test('the line counts what it stands for', () => {
  assert.strictEqual(foldLine(['command']), '1 command');
  assert.strictEqual(foldLine(['thought', 'command', 'failed', 'note', 'command']), '3 commands (1 failed), 1 thought');
  assert.strictEqual(foldLine(['thought', 'thought']), '2 thoughts');
  assert.strictEqual(foldLine(['note']), '1 note');
});
