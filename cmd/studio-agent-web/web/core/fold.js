// @ts-check
// Finished commands and reasoning are folded into a line that counts them, so
// prompts, replies and the work under way stand out. Opening the line shows
// what it stands for.
/** @import { Entry } from './conversation.js' */

/**
 * What a folded entry counts as; '' is an entry that stays: a prompt, a
 * reply, a note, an open question.
 * @param {Entry} e
 * @returns {'' | 'command' | 'failed' | 'thought' | 'note'}
 */
export function foldKind(e) {
  if (e.kind === 'call') return e.status === 'failed' ? 'failed' : 'command';
  if (e.kind === 'thought') return 'thought';
  if (e.kind === 'perm' && e.answer !== undefined) return 'note';
  return '';
}

/**
 * The entries as a client shows them: one by one, or a run of folded ones as
 * one line. Which are folded is the conversation's to say (Conversation.fold).
 * @param {readonly Entry[]} entries
 * @returns {({ entry: Entry, fold?: undefined } | { fold: Entry[], line: string, entry?: undefined })[]}
 */
export function foldRows(entries) {
  const rows = [];
  for (let i = 0; i < entries.length; i++) {
    if (!entries[i].folded) { rows.push({ entry: entries[i] }); continue; }
    const from = i;
    while (i + 1 < entries.length && entries[i + 1].folded) i++;
    const fold = entries.slice(from, i + 1);
    rows.push({ fold, line: foldLine(fold) });
  }
  return rows;
}

/**
 * The line that stands for the folded entries.
 * @param {readonly Entry[]} entries
 */
export function foldLine(entries) {
  const kinds = entries.map(foldKind);
  /** @param {string} k */
  const count = (k) => kinds.filter((x) => x === k).length;
  /** @param {number} n @param {string} one */
  const some = (n, one) => n + ' ' + one + (n === 1 ? '' : 's');
  const failed = count('failed'), commands = count('command') + failed, thoughts = count('thought');
  const what = [];
  if (commands) what.push(some(commands, 'command') + (failed ? ' (' + failed + ' failed)' : ''));
  if (thoughts) what.push(some(thoughts, 'thought'));
  if (!what.length) what.push(some(kinds.length, 'note'));
  return what.join(', ');
}
