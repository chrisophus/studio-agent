import { literalCopyPattern } from "../copy.ts"
import { measureEditText, Selection, TextBufferRenderable, TextTableRenderable, type CliRenderer, type Renderable, type ScrollBoxRenderable } from "@opentui/core"

export type Point = { row: number; col: number }
export type CopyRow = { node: Renderable; row: number; col: number; width: number; line: number }

/** Coordinates in the scroll document, not in the terminal viewport. */
export function copyRows(box: ScrollBoxRenderable): CopyRow[] {
  const rows: CopyRow[] = []
  const top = box.viewport.screenY - box.scrollTop
  const visit = (node: Renderable) => {
    if (!node.visible) return
    if (node.selectable) {
      const widths = node instanceof TextBufferRenderable ? node.lineInfo.lineWidthCols : undefined
      for (let line = 0; line < node.height; line++) {
        const width = Math.min(node.width, widths?.[line] ?? node.width)
        if (width) rows.push({ node, row: node.y - top + line, col: node.x, width, line })
      }
    } else for (const child of node.getChildren()) visit(child)
  }
  for (const node of box.getChildren()) visit(node)
  return rows.sort((a, b) => a.row - b.row || a.col - b.col)
}

/** Use the same selection implementation as mouse selection: concealed Markdown
 * stays concealed, graphemes stay whole, and soft wraps don't enter the clipboard. */
export function selectRows(box: ScrollBoxRenderable, rows: CopyRow[], a: Point, b: Point, lines: boolean, renderer: CliRenderer) {
  const [first, last] = a.row < b.row || (a.row === b.row && a.col <= b.col) ? [a, b] : [b, a]
  if (!lines && first.row === last.row && first.col === last.col) {
    // The block cursor already marks a single cell. A native mouse click at
    // equal endpoints doesn't select text, so read that grapheme directly.
    const row = rows.find((r) => r.row === first.row && r.col <= first.col && first.col < r.col + r.width)
    if (row) {
      const glyph = rowCells(row, renderer).findLast((cell) => cell.col <= first.col && first.col < cell.col + measureEditText(cell.text, { widthMethod: renderer.widthMethod }))
      if (glyph) return { nodes: new Set<Renderable>(), text: glyph.text }
    }
  }
  const top = box.viewport.screenY - box.scrollTop
  const picked = new Set(rows.filter((r) => r.row >= first.row && r.row <= last.row).map((r) => r.node))
  const texts: string[] = []
  const nodes = new Set<Renderable>()
  for (const node of picked) {
    const low = lines || first.row < node.y - top ? node.x : first.col
    const high = lines || last.row >= node.y - top + node.height ? node.x + node.width : last.col
    const selection = new Selection(node, { x: low, y: first.row + top }, { x: high, y: last.row + top })
    const selected = node.onSelectionChanged(selection)
    nodes.add(node)
    if (selected) {
      const text = node.getSelectedText()
      if (text) texts.push(text)
    }
  }
  return { nodes, text: texts.join("\n") }
}

/** Find a literal in what a selectable actually renders; it need not coincide
 * with the Markdown source (e.g. a heading prefix or a link destination). */
export function locateCopy(rows: CopyRow[], id: string, query: string, renderer: CliRenderer, occurrence = 0): (Point & { end?: Point }) | undefined {
  if (!query) return rowsWithin(rows, id)[0]
  const hits = locateAllCopy(rows, id, query, renderer)
  return hits[occurrence] ?? hits[0] ?? rowsWithin(rows, id)[0]
}

function rowsWithin(rows: CopyRow[], id: string) {
  const within = (node: Renderable) => {
    for (let p: Renderable | null = node; p; p = p.parent as Renderable | null) if (p.id === id) return true
    return false
  }
  return rows.filter((row) => within(row.node))
}

/** Every match of a literal in what the entry `id` renders, in order, each as
 * its start and last character. Each node's text is split into lines once. */
export function locateAllCopy(rows: CopyRow[], id: string, query: string, renderer: CliRenderer): (Point & { end?: Point })[] {
  const candidates = rowsWithin(rows, id)
  const pattern = literalCopyPattern(query)
  const hits: (Point & { end?: Point })[] = []
  for (const node of new Set(candidates.map((row) => row.node))) {
    if (!(node instanceof TextBufferRenderable)) continue
    const text = node.plainText
    const found = [...text.matchAll(pattern)]
    if (!found.length) continue
    const lines = text.split("\n")
    const offsets: number[] = []
    for (let at = 0, n = 0; n < lines.length; at += lines[n]!.length + 1, n++) offsets.push(at)
    const info = node.lineInfo
    const first = candidates.find((r) => r.node === node)
    const point = (offset: number) => {
      let source = offsets.findLastIndex((o) => o <= offset)
      if (source < 0) source = 0
      const cell = measureEditText(text.slice(offsets[source]!, offset), { widthMethod: renderer.widthMethod })
      const base = lineStart(info, info.lineSources.indexOf(source))
      const index = info.lineSources.findLastIndex((s, i) => s === source && lineStart(info, i) - base <= cell)
      return first && index >= 0 ? { row: first.row + index, col: first.col + cell - (lineStart(info, index) - base) } : undefined
    }
    for (const m of found) {
      const start = point(m.index)
      if (start) hits.push({ ...start, end: point(m.index + m[0].length - 1) })
    }
  }
  return hits
}

/** Where visual line `i` starts. The native text layout counts this from the
 * start of the whole text for lines after the first, not of the logical line. */
const lineStart = (info: { lineStartCols: number[] }, i: number) => info.lineStartCols[i] ?? 0

const graphemes = new Intl.Segmenter(undefined, { granularity: "grapheme" })
export function rowCells(row: CopyRow, renderer: CliRenderer) {
  const { node } = row
  if (node instanceof TextTableRenderable) return tableRowCells(node, row, renderer)
  if (!(node instanceof TextBufferRenderable)) return Array.from({ length: row.width }, (_, i) => ({ col: row.col + i, word: i === 0, text: "" }))
  const info = node.lineInfo
  const line = node.plainText.split("\n")[info.lineSources[row.line]!] ?? ""
  const start = lineStart(info, row.line) - lineStart(info, info.lineSources.indexOf(info.lineSources[row.line]!))
  const cells: { col: number; word: boolean; text: string }[] = []
  let col = 0
  let kind = ""
  for (const { segment } of graphemes.segment(line)) {
    if (col >= start + row.width) break
    const next = /\s/u.test(segment) ? "space" : /[\p{L}\p{N}_]/u.test(segment) ? "word" : "punct"
    if (col >= start) cells.push({ col: row.col + col - start, word: next !== "space" && next !== kind, text: segment })
    kind = next
    col += measureEditText(segment, { widthMethod: renderer.widthMethod })
  }
  return cells.length ? cells : [{ col: row.col, word: true, text: "" }]
}

/** The graphemes of one screen row of a table, in screen columns. The table
 * selects its cells itself: a fresh press at [x, x+1) names the grapheme at
 * column x (a native drag by one column selects two characters, and equal
 * endpoints none). A cell's first column starts its offsets at zero; the last
 * column of a cell's box repeats the whole cell instead, which is told apart
 * by the next column not moving on to its second character. */
function tableRowCells(table: TextTableRenderable, row: CopyRow, renderer: CliRenderer) {
  const y = table.y + row.line
  const probe = (x: number) => {
    const selection = new Selection(table, { x, y }, { x: x + 1, y }, "cell")
    selection.isStart = true
    if (!table.onSelectionChanged(selection)) return undefined
    const range = table.getSelection()!
    return { start: range.start, end: range.end, text: [...graphemes.segment(table.getSelectedText())][0]?.segment ?? "" }
  }
  const probes = Array.from({ length: table.width }, (_, i) => probe(table.x + i))
  table.onSelectionChanged(null)
  const cells: { col: number; word: boolean; text: string }[] = []
  let kind = ""
  const push = (col: number, glyph: string) => {
    const next = /\s/u.test(glyph) ? "space" : /[\p{L}\p{N}_]/u.test(glyph) ? "word" : "punct"
    cells.push({ col, word: next !== "space" && next !== kind, text: glyph })
    kind = next
  }
  for (let col = table.x; col < table.x + table.width; col++) {
    const at = probes[col - table.x]
    const after = probes[col - table.x + 1]
    // A cell of one character is followed by its border at once; the whole-cell
    // repeat at the end of a wider cell is followed by another cell or by the
    // table's edge.
    const next = probes[col - table.x + 2]
    const single = at?.start === 0 && at.end === 1 && after?.start !== 0 && next?.start !== 0
    const edge = table.x + table.width - 2
    if (!at || at.start !== 0 || col >= edge || !(after && (after.start === 1 || after.end > at.end) || single)) continue
    // Walk the cell by the measured widths of its characters, as the table
    // draws them, until a column names the next cell's first character.
    for (let c = col; c < table.x + table.width; c++) {
      const here = probes[c - table.x]
      if (!here || (c > col && here.start === 0)) break
      if (here.text) push(c, here.text)
      if (!here.text || c + 1 >= table.x + table.width) break
      c += measureEditText(here.text, { widthMethod: renderer.widthMethod }) - 1
    }
  }
  return cells
}
