// Run by TestCommandCollapsed (go test) with node, when there is one.
'use strict';
const assert = require('node:assert');
const { test } = require('node:test');
const { collapsedCommand } = require('../web/command.js');

test('a one-line command is itself', () => {
  assert.strictEqual(collapsedCommand('ls -la'), 'ls -la');
});

test('a plain multi-line command counts its lines', () => {
  assert.strictEqual(collapsedCommand('cd /p && ls\npwd'), 'cd /p && ls … (2 lines)');
});

test('a heredoc names the first line of its body', () => {
  const cmd = "python3 -I - <<'E'\nimport os\n\n# note\nprint(os.listdir('.'))\nE";
  assert.strictEqual(collapsedCommand(cmd), "python3 -I - <<'E' … print(os.listdir('.')) (6 lines)");
});

test('a long first line is cut like the call title', () => {
  const title = 'x'.repeat(130);
  assert.strictEqual(collapsedCommand(title), 'x'.repeat(120) + ' …');
  assert.strictEqual(collapsedCommand(title + '\npwd'), 'x'.repeat(120) + ' … (2 lines)');
});

test('a long body line is cut to 60 characters', () => {
  const b = 'print(' + 'y'.repeat(80) + ')';
  assert.strictEqual(collapsedCommand('sh -c\n' + b), 'sh -c … print(' + 'y'.repeat(54) + '… (2 lines)');
});
