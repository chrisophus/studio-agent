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
    if (row?.node instanceof TextBufferRenderable) {
      const glyph = rowCells(row, renderer).findLast((cell) => cell.col <= first.col)
      return { nodes: new Set<Renderable>(), text: glyph?.text ?? "" }
    }
    if (row?.node instanceof TextTableRenderable) {
      // A table's cells are private views, so ask the table itself for the cell
      // under the cursor and the one after it, and keep the first grapheme.
      const top = box.viewport.screenY - box.scrollTop
      const node = row.node
      node.onSelectionChanged(new Selection(node, { x: first.col, y: first.row + top }, { x: first.col + 1, y: first.row + top }))
      const text = node.getSelectedText()
      node.onSelectionChanged(null)
      return { nodes: new Set<Renderable>(), text: graphemes.segment(text)[Symbol.iterator]().next().value?.segment ?? "" }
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
  const within = (node: Renderable) => {
    for (let p: Renderable | null = node; p; p = p.parent as Renderable | null) if (p.id === id) return true
    return false
  }
  const candidates = rows.filter((row) => within(row.node))
  if (!query) return candidates[0]
  const pattern = literalCopyPattern(query)
  let firstHit: (Point & { end?: Point }) | undefined
  for (const node of new Set(candidates.map((row) => row.node))) {
    if (!(node instanceof TextBufferRenderable)) continue
    const text = node.plainText
    const point = (offset: number) => {
      const before = text.slice(0, offset).split("\n")
      const cell = measureEditText(before.at(-1)!, { widthMethod: renderer.widthMethod })
      const info = node.lineInfo
      const index = info.lineSources.findLastIndex((source, i) => source === before.length - 1 && info.lineStartCols[i]! <= cell)
      const first = candidates.find((r) => r.node === node)
      return first && index >= 0 ? { row: first.row + index, col: first.col + cell - info.lineStartCols[index]! } : undefined
    }
    for (const found of text.matchAll(pattern)) {
      const start = point(found.index)
      if (!start) continue
      const hit = { ...start, end: point(found.index + found[0].length - 1) }
      if (occurrence-- === 0) return hit
      firstHit ??= hit
    }
  }
  return firstHit ?? candidates[0]
}

const graphemes = new Intl.Segmenter(undefined, { granularity: "grapheme" })
export function rowCells(row: CopyRow, renderer: CliRenderer) {
  const { node } = row
  if (!(node instanceof TextBufferRenderable)) return Array.from({ length: row.width }, (_, i) => ({ col: row.col + i, word: i === 0, text: "" }))
  const info = node.lineInfo
  const line = node.plainText.split("\n")[info.lineSources[row.line]!] ?? ""
  const start = info.lineStartCols[row.line] ?? 0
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
