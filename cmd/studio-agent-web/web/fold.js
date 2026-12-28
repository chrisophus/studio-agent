// The work of older turns is folded into a line, as the TUI does, so prompts
// and replies stand out; the latest turn shows in full. A tap on the line
// shows what it stands for.
'use strict';

// foldKind says what a folded entry counts as: 'command', 'failed' (a command
// that failed), 'thought' or 'note' (an answered question about a command);
// '' for an entry that stays: a prompt, a reply, a note, an open question.
function foldKind(classes) {
  const has = (c) => classes.includes(c);
  if (has('call')) return has('failed') ? 'failed' : 'command';
  if (has('thought')) return 'thought';
  if (has('perm') && has('done')) return 'note';
  return '';
}

// foldRuns finds the runs of entries to fold, as [from, to) indexes.
function foldRuns(kinds) {
  const runs = [];
  for (let i = 0; i < kinds.length; i++) {
    if (!kinds[i]) continue;
    const from = i;
    while (i < kinds.length && kinds[i]) i++;
    runs.push([from, i]);
  }
  return runs;
}

// foldLine is the line that stands for the folded entries.
function foldLine(kinds) {
  const count = (k) => kinds.filter((x) => x === k).length;
  const some = (n, one) => n + ' ' + one + (n === 1 ? '' : 's');
  const failed = count('failed'), commands = count('command') + failed, thoughts = count('thought');
  const what = [];
  if (commands) what.push(some(commands, 'command') + (failed ? ' (' + failed + ' failed)' : ''));
  if (thoughts) what.push(some(thoughts, 'thought'));
  if (!what.length) what.push(some(kinds.length, 'note'));
  return what.join(', ');
}

if (typeof module !== 'undefined') module.exports = { foldKind, foldRuns, foldLine };
