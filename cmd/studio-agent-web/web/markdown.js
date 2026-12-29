// The part of Markdown that replies use, as HTML. All text is escaped, and
// links go only to http and https.

function esc(s) {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function inline(s) {
  const codes = [];
  s = s.replace(/\u0000/g, ''); // NUL marks the code spans below
  s = s.replace(/`([^`\n]+)`/g, (m, c) => { codes.push(c); return '\u0000' + (codes.length - 1) + '\u0000'; });
  s = esc(s);
  s = s.replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
  s = s.replace(/\*\*([^*\n]+)\*\*/g, '<strong>$1</strong>');
  s = s.replace(/(^|[^*\w])\*([^*\s][^*\n]*)\*(?!\w)/g, '$1<em>$2</em>');
  return s.replace(/\u0000(\d+)\u0000/g, (m, i) => '<code>' + esc(codes[+i]) + '</code>');
}

const listItem = /^\s*([-*+]|\d+[.)])\s+(.*)$/;
const tableRow = (l) => l.trim().replace(/^\||\|$/g, '').split('|').map((c) => c.trim());

export function markdown(src) {
  const lines = src.replace(/\r\n/g, '\n').split('\n');
  const out = [];
  let para = [];
  const flush = () => { if (para.length) { out.push('<p>' + inline(para.join('\n')) + '</p>'); para = []; } };
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i];
    let m;
    if ((m = /^\s*(```+|~~~+)/.exec(l))) {
      flush();
      const body = [];
      for (i++; i < lines.length && !lines[i].trim().startsWith(m[1]); i++) body.push(lines[i]);
      out.push('<pre><code>' + esc(body.join('\n')) + '</code></pre>');
    } else if ((m = /^(#{1,4})\s+(.*)$/.exec(l))) {
      flush();
      out.push('<h' + m[1].length + '>' + inline(m[2]) + '</h' + m[1].length + '>');
    } else if (listItem.test(l)) {
      flush();
      const tag = /^\s*\d/.test(l) ? 'ol' : 'ul';
      const items = [];
      for (; i < lines.length; i++) {
        if ((m = listItem.exec(lines[i]))) items.push(m[2]);
        else if (lines[i].trim() && /^\s+/.test(lines[i]) && items.length) items[items.length - 1] += '\n' + lines[i].trim();
        else break;
      }
      i--;
      out.push('<' + tag + '>' + items.map((t) => '<li>' + inline(t) + '</li>').join('') + '</' + tag + '>');
    } else if (l.trim().startsWith('|') && i + 1 < lines.length && /^\s*\|?[\s:|-]*-[\s:|-]*$/.test(lines[i + 1])) {
      flush();
      let t = '<table><tr>' + tableRow(l).map((c) => '<th>' + inline(c) + '</th>').join('') + '</tr>';
      for (i += 2; i < lines.length && lines[i].trim().startsWith('|'); i++) {
        t += '<tr>' + tableRow(lines[i]).map((c) => '<td>' + inline(c) + '</td>').join('') + '</tr>';
      }
      i--;
      out.push(t + '</table>');
    } else if (/^>\s?/.test(l)) {
      flush();
      const q = [];
      for (; i < lines.length && /^>\s?/.test(lines[i]); i++) q.push(lines[i].replace(/^>\s?/, ''));
      i--;
      out.push('<blockquote>' + inline(q.join('\n')) + '</blockquote>');
    } else if (!l.trim()) {
      flush();
    } else {
      para.push(l);
    }
  }
  flush();
  return out.join('');
}
