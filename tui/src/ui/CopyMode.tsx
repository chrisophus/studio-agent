import { useLayoutEffect, useMemo, useRef, useState } from "react"
import type { Renderable, ScrollBoxRenderable, TextareaRenderable } from "@opentui/core"
import { useKeyboard, usePaste, useRenderer } from "@opentui/react"
import { findCopy, literalCopyPattern, type CopyBlock } from "../copy.ts"
import { copyRows, locateAllCopy, locateCopy, rowCells, selectRows, type CopyRow, type Point } from "./copy-view.ts"
import { color } from "./theme.ts"

type Direction = 1 | -1
export const entryKey = (id: number) => `entry-${id}`
export const archiveKey = (i: number) => `archive-${i}`
const compare = (a: Point, b: Point) => a.row - b.row || a.col - b.col

export function CopyMode({ scroll, blocks, close, reveal, fold, loading, incomplete }: {
  scroll: { current: ScrollBoxRenderable | null }; blocks: readonly CopyBlock[]; close: () => void
  reveal: (block: CopyBlock, i: number) => void
  fold: (node: Renderable | undefined, key: string) => string[] | undefined
  loading?: boolean; incomplete?: boolean
}) {
  const renderer = useRenderer()
  const mounted = useRef(false)
  const cursor = useRef<Point>(undefined)
  const query = useRef<TextareaRenderable>(null)
  const mark = useRef<{ point: Point; lines: boolean }>(undefined)
  const highlighted = useRef(new Set<Renderable>()).current
  const prefix = useRef<string>(undefined)
  const previous = useRef<{ text: string; direction: Direction; offset?: number }>(undefined)
  const [search, setSearch] = useState<Direction | 0>(0)
  const [notice, setNotice] = useState("")
  const [visual, setVisual] = useState(false)
  const index = useMemo(() => {
    let offset = 0
    const starts = blocks.map((b) => { const start = offset; offset += b.text.length + 2; return start })
    return { starts, text: blocks.map((b) => b.text).join("\n\n") }
  }, [blocks])

  useLayoutEffect(() => {
    const box = scroll.current
    if (!box) return
    mounted.current = true
    const oldCursor = renderer.getCursorState()
    const { selectionBg, selectionFg } = renderer
    // Inverting individual spans leaves gaps wherever two styles resolve to
    // different backgrounds. Use one contrast pair for the whole selection.
    renderer.setSelectionColors("#3068a6", "#ffffff")
    const paint = () => {
      const at = cursor.current
      if (!at || query.current?.focused) return
      const y = at.row - box.scrollTop
      renderer.setCursorPosition(at.col + 1, box.viewport.screenY + y + 1, y >= 0 && y < box.viewport.height)
    }
    const initialRows = copyRows(box)
    const row = initialRows.findLast((r) => r.row < box.scrollTop + box.viewport.height && r.row >= box.scrollTop)
    if (row) cursor.current = { row: row.row, col: row.col }
    renderer.setCursorStyle({ style: "block", blinking: false })
    renderer.addPostProcessFn(paint)
    return () => {
      mounted.current = false
      renderer.removePostProcessFn(paint)
      for (const node of highlighted) if (!node.isDestroyed) node.onSelectionChanged(null)
      renderer.setSelectionColors(selectionBg, selectionFg)
      renderer.setCursorStyle({ style: oldCursor.style, blinking: oldCursor.blinking })
      renderer.setCursorPosition(oldCursor.x, oldCursor.y, false)
    }
  }, [renderer, scroll, highlighted])

  function clear() {
    for (const node of highlighted) if (!node.isDestroyed) node.onSelectionChanged(null)
    highlighted.clear()
  }

  function select(box: ScrollBoxRenderable, rows: CopyRow[], start: Point, end: Point, lines: boolean) {
    clear()
    const picked = selectRows(box, rows, start, end, lines, renderer)
    for (const node of picked.nodes) highlighted.add(node)
    return picked.text
  }

  function place(box: ScrollBoxRenderable, point: Point) {
    cursor.current = point
    if (point.row < box.scrollTop) box.scrollTo(point.row)
    else if (point.row >= box.scrollTop + box.viewport.height) box.scrollTo(point.row - box.viewport.height + 1)
    renderer.requestRender()
  }

  // A point as an entry plus a position inside it: folds and archived blocks
  // inserted above change every numeric row, but not which line a point is on.
  const within = (r: CopyRow, id: string) => { for (let n: Renderable | null = r.node; n; n = n.parent as Renderable | null) if (n.id === id) return true; return false }
  function anchorAt(rows: CopyRow[], at: Point) {
    const node = rows.findLast((r) => compare(r, at) <= 0)?.node
    let id: string | undefined
    for (let n: Renderable | null = node ?? null; n && !id; n = n.parent as Renderable | null) if (/^(entry|fold|archive)-/.test(n.id)) id = n.id
    const inside = id ? rows.filter((r) => within(r, id!)) : []
    return { id, offset: Math.max(0, inside.findLastIndex((r) => compare(r, at) <= 0)), col: at.col }
  }
  function resolveAnchor(rows: CopyRow[], a: ReturnType<typeof anchorAt>): (Point & { width: number }) | undefined {
    const same = a.id ? rows.filter((r) => within(r, a.id!)) : []
    const landed = same[Math.min(a.offset, same.length - 1)]
    // Keep the column when the same entry is still there.
    return landed && { row: landed.row, col: Math.min(a.col, landed.col + landed.width - 1), width: landed.width }
  }

  function find(value: string, direction: Direction, repeat: boolean) {
    const box = scroll.current
    if (!box) return
    const rows = copyRows(box)
    const at = cursor.current
    let from = direction === 1 ? -1 : index.text.length
    if (repeat && previous.current?.offset !== undefined) from = previous.current.offset
    else if (at) {
      const row = rows.findLast((r) => compare(r, at) <= 0)
      for (let n: Renderable | null = row?.node ?? null; n; n = n.parent as Renderable | null) {
        const i = n.id.startsWith("archive-") ? Number(n.id.slice(8)) : blocks.findIndex((b) => b.entryId !== undefined && entryKey(b.entryId) === n!.id)
        if (i >= 0) {
          // Start at the cursor inside its block: a long reply holds many matches.
          const key = n.id
          const base = index.starts[i]!
          const found = [...blocks[i]!.text.matchAll(literalCopyPattern(value))]
          const all = locateAllCopy(rows, key, value, renderer)
          const placed = found.map((m, k) => ({ at: m.index, hit: all[k] ?? all[0] })).filter((m) => m.hit?.end)
          const after = placed.find((m) => compare(m.hit!, at) > 0)
          const before = placed.findLast((m) => compare(m.hit!, at) < 0)
          from = direction === 1 ? (after ? base + after.at - 1 : base + blocks[i]!.text.length) : before ? base + before.at + 1 : base
          break
        }
      }
    }
    const found = findCopy(index.text, value, from, direction)
    if (!found) {
      previous.current = { text: value, direction }
      return setNotice(loading ? "Still loading archived history · n to retry" : `Not found: ${value}`)
    }
    const i = index.starts.findLastIndex((start) => start <= found[0])
    const block = blocks[i]!
    previous.current = { text: value, direction: repeat ? previous.current!.direction : direction, offset: found[0] }
    setNotice(`${direction === 1 ? "/" : "?"}${value} · n/N next/previous`)
    let occurrence = 0
    for (const match of block.text.matchAll(literalCopyPattern(value))) {
      if (match.index >= found[0] - index.starts[i]!) break
      occurrence++
    }
    // reveal() shifts the rows above; keep the mark by entry and position.
    const markAnchor = mark.current && anchorAt(rows, mark.current.point)
    reveal(block, i)
    // A revealed fold or archived block may not be rendered yet on the first
    // layout: without a located match, wait for the next one (a few times).
    const settle = (tries: number) => box.afterLayout(() => {
      if (!mounted.current || box.isDestroyed) return
      const currentRows = copyRows(box)
      const hit = locateCopy(currentRows, block.entryId === undefined ? archiveKey(i) : entryKey(block.entryId), value, renderer, occurrence)
      if (!hit?.end && tries > 0) { settle(tries - 1); renderer.requestRender(); return }
      if (!hit) return
      place(box, hit)
      if (mark.current && markAnchor) {
        const landed = resolveAnchor(currentRows, markAnchor)
        if (landed) mark.current = { ...mark.current, point: { row: landed.row, col: landed.col } }
        else { mark.current = undefined; setVisual(false) }
      }
      if (mark.current) select(box, currentRows, mark.current.point, hit, mark.current.lines)
      else if (hit.end) select(box, currentRows, hit, hit.end, false)
      else clear()
    })
    settle(4)
  }

  usePaste((p) => { if (!search) p.preventDefault() })
  useKeyboard((k) => {
    if (k.defaultPrevented) return
    if (search) {
      if (k.name === "escape") { k.preventDefault(); setSearch(0) }
      return
    }
    k.preventDefault()
    if (k.meta || k.super) return
    const key = k.shift && /^[a-z]$/.test(k.name) ? k.name.toUpperCase() : k.name
    const pending = prefix.current
    prefix.current = undefined
    if (k.ctrl && !["u", "d", "b", "f"].includes(key)) return
    if (key === "escape" || key === "q" || key === "i") return close()
    if (key === "/" || key === "?") { setNotice(""); return setSearch(key === "/" ? 1 : -1) }
    if ((key === "n" || key === "N") && previous.current) {
      const p = previous.current
      return find(p.text, key === "n" ? p.direction : p.direction === 1 ? -1 : 1, true)
    }
    const box = scroll.current
    if (!box) return
    const rows = copyRows(box)
    const at = cursor.current ?? rows[0]
    if (!at || !rows.length) return
    const i = Math.max(0, rows.findLastIndex((row) => compare(row, at) <= 0))
    if (pending === "z" && !k.ctrl) {
      if (!["o", "c", "a", "R", "M"].includes(key)) return
      const node = rows[i]?.node
      clear()
      mark.current = undefined
      setVisual(false)
      // Remember the cursor as an entry plus a position inside it: folds above
      // it change every numeric row, but not which line the cursor is on.
      const anchor = anchorAt(rows, at)
      const targets = fold(node, key)
      box.afterLayout(() => {
        if (!mounted.current || box.isDestroyed) return
        const current = copyRows(box)
        const landed = resolveAnchor(current, anchor)
        const target = landed ?? targets?.map((id) => locateCopy(current, id, "", renderer)).find(Boolean)
        if (!target) return
        place(box, landed ? { row: landed.row, col: landed.col } : target)
      })
      setNotice("")
      return
    }
    const doubleG = pending === "g" && key === "g"
    if (!k.ctrl && (key === "z" || (key === "g" && !doubleG))) { prefix.current = key; return }
    if (key === "v" || key === "V" || key === "space") {
      if (mark.current?.lines === (key === "V")) {
        mark.current = undefined
        setVisual(false)
        clear()
      } else {
        mark.current = { point: mark.current?.point ?? at, lines: key === "V" }
        setVisual(true)
        select(box, rows, mark.current.point, at, mark.current.lines)
      }
      return
    }
    if (key === "y") {
      if (!mark.current) return setNotice("Mark with v or V before copying")
      const { point, lines } = mark.current
      const text = select(box, rows, point, at, lines)
      if (!text) return setNotice("Nothing selected")
      if (!renderer.copyToClipboardOSC52(text + (lines ? "\n" : ""))) return setNotice("Clipboard unavailable (terminal must support OSC 52)")
      mark.current = undefined
      setVisual(false)
      clear()
      return setNotice("Copied to clipboard")
    }
    let next: Point | undefined
    const row = rows[i]!
    const cells = () => rowCells(row, renderer)
    if (k.ctrl || key === "pageup" || key === "pagedown" || ["j", "down", "k", "up"].includes(key)) {
      const up = ["u", "b", "pageup", "k", "up"].includes(key)
      const step = k.ctrl || key.startsWith("page") ? Math.max(1, Math.floor(box.viewport.height * (["u", "d"].includes(key) ? 0.5 : 0.9))) : 1
      const y = row.row + (up ? -step : step)
      const dest = (up ? rows.findLast((r) => r.row <= y) : rows.find((r) => r.row >= y)) ?? (up ? rows[0] : rows.at(-1))!
      const cells = rowCells(dest, renderer)
      // Keep the column like Vim, clamped to where the row has text (a table's
      // border and padding are not cells the cursor can sit on).
      const col = cells.findLast((c) => c.col <= at.col)?.col ?? cells.find((c) => c.col > at.col)?.col ?? dest.col
      next = { row: dest.row, col }
    } else if (doubleG || key === "G") {
      next = doubleG ? rows[0] : rows.at(-1)
    } else if (["h", "left", "l", "right", "0", "home", "$", "end", "w", "b"].includes(key)) {
      const positions = cells()
      const before = ["h", "left", "b"].includes(key)
      const word = key === "w" || key === "b"
      const atWord = (c: typeof positions[number]) => !word || c.word
      const cell = ["0", "home"].includes(key) ? positions[0] : ["$", "end"].includes(key) ? positions.at(-1) : before
        ? positions.findLast((c) => c.col < at.col && atWord(c)) : positions.find((c) => c.col > at.col && atWord(c))
      if (cell) next = { row: row.row, col: cell.col }
      else if (word) next = rows[i + (before ? -1 : 1)]
    }
    if (!next) return
    place(box, next)
    if (mark.current) select(box, rows, mark.current.point, next, mark.current.lines)
    else clear()
    setNotice("")
  })

  return <>
    {!search && <text fg={color.accent} wrapMode="none" truncate style={bar}>{"COPY MODE" + (visual ? " · VISUAL" : "") + (notice ? " · " + notice : " · Esc exit · / ? search · za fold · v/V mark · y copy") + (incomplete ? " · Some archived history is unavailable" : "")}</text>}
    {!!search && <textarea ref={query} focused keyBindings={[{ name: "return", action: "submit" }]} placeholder={search === 1 ? "Search forward" : "Search backward"} textColor={color.text} focusedTextColor={color.text} placeholderColor={color.dim} wrapMode="none" style={bar} onSubmit={() => {
      const value = query.current?.plainText.trim() ?? ""
      setSearch(0)
      if (value) find(value, search, false)
    }} />}
  </>
}
const bar = { position: "absolute", top: 1, left: 1, right: 1, height: 1 } as const
