// Finished commands and reasoning are folded into a line that counts them, so
// prompts, replies and the work under way stand out. A tap on the line shows
// what it stands for.
'use strict';

// foldKind says what a folded entry counts as: 'command', 'failed' (a command
// that failed), 'thought' or 'note' (an answered question about a command);
// 'fold' is a line of folded entries, which takes in its neighbours; '' is an
// entry that stays: a prompt, a reply, a note, an open question.
function foldKind(classes) {
  const has = (c) => classes.includes(c);
  if (has('call')) return has('failed') ? 'failed' : 'command';
  if (has('thought')) return 'thought';
  if (has('perm') && has('done')) return 'note';
  if (has('fold')) return 'fold';
  return '';
}

// foldRuns finds the runs of entries to fold together, as [from, to) indexes.
// A line with nothing beside it to take in is left alone.
function foldRuns(kinds) {
  const runs = [];
  for (let i = 0; i < kinds.length; i++) {
    if (!kinds[i]) continue;
    const from = i;
    while (i < kinds.length && kinds[i]) i++;
    if (i - from > 1 || kinds[from] !== 'fold') runs.push([from, i]);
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
