import { diffLines, partsText, type Entry } from "./core.ts"
import { clean } from "./text.ts"

export type CopyBlock = {
  text: string
  entryId?: number
  kind?: Entry["kind"] | "error" | "result"
  fold?: "thinking" | "output"
  command?: string
}

/** Full text for searching, including parts not currently rendered. */
export function copyBlocks(entries: readonly Entry[]): CopyBlock[] {
  return entries.map((e): CopyBlock => {
    switch (e.kind) {
      case "user": {
        const images = e.parts.filter((p) => p.type === "image").length
        return { kind: "user", text: "> " + partsText(e) + (images ? `  [${images} image${images === 1 ? "" : "s"}]` : "") }
      }
      case "agent": return { kind: "agent", text: e.text }
      case "thought": return { kind: "thought", text: e.text, fold: "thinking" }
      case "note": return { kind: e.error ? "error" : "note", text: (e.error ? "error: " : "") + e.text }
      case "perm": return { kind: "perm", text: e.what + (e.answer ? "\n  " + e.answer : "") }
      case "call": {
        const command = "$ " + (e.command || e.line)
        const detail = [e.output.trimEnd(), ...e.diffs.map((d) => [d.path, ...diffLines(d).map((l) => ({ same: "  ", gap: "⋯ ", del: "- ", add: "+ " })[l.kind] + l.text)].join("\n"))].filter(Boolean).join("\n")
        return detail ? { kind: "call", text: command + "\n" + detail, fold: "output", command } : { kind: "call", text: command }
      }
    }
  }).map((block, i) => cleanCopyBlock({ ...block, entryId: entries[i]!.id })).filter((b) => b.text)
}

export function cleanCopyBlock(b: CopyBlock): CopyBlock {
  return { ...b, text: clean(b.text), ...(b.command === undefined ? {} : { command: clean(b.command) }) }
}

/** Merge overlapping snapshots in order, matching repeated blocks by occurrence.
 * A changed block stays searchable in both versions. */
export function mergeCopy(earlier: readonly CopyBlock[], later: readonly CopyBlock[]): CopyBlock[] {
  const positions = new Map<string, number[]>()
  for (const [i, block] of earlier.entries()) {
    const at = positions.get(block.text)
    if (at) at.push(i)
    else positions.set(block.text, [i])
  }
  const merged: CopyBlock[] = []
  let from = 0
  let unmatched = 0
  for (const [i, block] of later.entries()) {
    const at = positions.get(block.text)
    if (!at) continue
    let lo = 0, hi = at.length
    while (lo < hi) {
      const mid = (lo + hi) >>> 1
      if (at[mid]! < from) lo = mid + 1
      else hi = mid
    }
    const seen = at[lo]
    if (seen === undefined) continue
    for (; from < seen; from++) merged.push(earlier[from]!)
    for (; unmatched < i; unmatched++) merged.push(later[unmatched]!)
    merged.push(block.entryId !== undefined || block.fold || !earlier[seen]!.fold ? block : earlier[seen]!)
    from = seen + 1
    unmatched = i + 1
  }
  for (; from < earlier.length; from++) merged.push(earlier[from]!)
  for (; unmatched < later.length; unmatched++) merged.push(later[unmatched]!)
  return merged
}

export const literalCopyPattern = (query: string) => new RegExp(query.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), "giu")

/** Literal, wrapping search, returning UTF-16 indices into the original text. */
export function findCopy(text: string, query: string, from: number, direction: 1 | -1): [number, number] | undefined {
  // Use regexp's case folding without lowercasing the buffer: that can change
  // its length (e.g. U+0130), invalidating every subsequent cursor offset.
  if (!query) return undefined
  const pattern = literalCopyPattern(query)
  let first: [number, number] | undefined
  let last: [number, number] | undefined
  let previous: [number, number] | undefined
  for (const m of text.matchAll(pattern)) {
    const match: [number, number] = [m.index, m.index + m[0].length]
    if (direction === 1 && m.index > from) return match
    first ??= match
    last = match
    if (m.index < from) previous = match
  }
  return direction === 1 ? first : previous ?? last
}
