// @ts-check
// A card's header shows a multi-line command as one line, as the TUI does:
// its first line, the first line of the body when the first line only starts
// a script (a heredoc, `python3 -`), and "(N lines)". A one-line command is
// itself. A tap on the card shows the command as it was run.

// scriptStart matches a first line that only starts a script: a heredoc, or
// an interpreter reading its program from stdin or an argument.
const scriptStart = /<<|\b(python3?|node|ruby|perl)\s+(-\S+\s+)*-(\s|$)|\b(ba|z)?sh\s+-[sc]\b/;

// bodyLine is the first line of a script that says what it does: not blank,
// a comment, an import or the heredoc's end. '' when there is none.
/** @param {string[]} lines */
function bodyLine(lines) {
  for (let l of lines) {
    l = l.trim();
    if (l === '' || l.startsWith('#') || l.startsWith('//')) continue;
    if (l.startsWith('import ') || (l.startsWith('from ') && l.includes(' import '))) continue;
    if (l.startsWith('set -') || l === 'E' || l === 'EOF') continue;
    return l;
  }
  return '';
}

// firstLine is the command's first line, cut to 120 characters with an
// ellipsis, as the agent cuts a call's title.
/** @param {string} command */
function firstLine(command) {
  const lines = command.split('\n');
  const runes = Array.from(lines[0]);
  let line = runes.slice(0, 120).join('');
  if (runes.length > 120 || lines.length > 1) line += ' …';
  return { line, lines };
}

/** @param {string} command */
export function collapsedCommand(command) {
  const { line, lines } = firstLine(command);
  if (lines.length < 2) return line;
  let out = line;
  if (!out.endsWith(' …')) out += ' …';
  if (scriptStart.test(lines[0])) {
    let b = bodyLine(lines.slice(1));
    if (b) {
      const runes = Array.from(b);
      if (runes.length > 60) b = runes.slice(0, 60).join('') + '…';
      out += ' ' + b;
    }
  }
  return out + ' (' + lines.length + ' lines)';
}

