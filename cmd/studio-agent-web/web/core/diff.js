// @ts-check

/**
 * A file's change: the lines that differ, with three lines around them. The
 * lines before and after the change are found by matching from both ends,
 * which is enough for the edits a command makes.
 * @param {{ oldText?: string | null, newText?: string }} d
 * @returns {{ kind: 'same' | 'del' | 'add' | 'gap', text: string }[]}
 */
export function diffLines(d) {
  const a = d.oldText ? d.oldText.split('\n') : [], b = (d.newText || '').split('\n');
  let pre = 0;
  while (pre < a.length && pre < b.length && a[pre] === b[pre]) pre++;
  let suf = 0;
  while (suf < a.length - pre && suf < b.length - pre && a[a.length - 1 - suf] === b[b.length - 1 - suf]) suf++;
  /** @type {{ kind: 'same' | 'del' | 'add' | 'gap', text: string }[]} */
  const out = [];
  const max = 300;
  let n = 0;
  if (pre > 3) out.push({ kind: 'gap', text: '…' });
  for (let i = Math.max(0, pre - 3); i < pre; i++) out.push({ kind: 'same', text: a[i] });
  for (let i = pre; i < a.length - suf && n < max; i++, n++) out.push({ kind: 'del', text: a[i] });
  for (let i = pre; i < b.length - suf && n < max; i++, n++) out.push({ kind: 'add', text: b[i] });
  if (n >= max) out.push({ kind: 'gap', text: '… (cut)' });
  for (let i = b.length - suf; i < Math.min(b.length, b.length - suf + 3); i++) out.push({ kind: 'same', text: b[i] });
  if (suf > 3) out.push({ kind: 'gap', text: '…' });
  return out;
}
