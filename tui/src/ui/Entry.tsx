import { memo } from "react"
import type { SyntaxStyle } from "@opentui/core"
import { collapsedCommand, diffLines, partsText, type Entry } from "../core.ts"
import { clean, splitCd } from "../text.ts"
import { color } from "./theme.ts"

const steer = { queued: "queued: the agent reads it at its next step (↑ takes it back)", read: "(steer)", next: "runs next", failed: "not sent" }

export function FoldLine({ line, id }: { line: string; id?: string }) {
  return <text id={id} fg={color.dim} style={{ marginTop: 1 }}>{"▸ " + line}</text>
}

/**
 * The directory each command's leading "cd <dir> && " names, by the entry's
 * id, for the commands whose directory is not where the command before ran.
 */
export function callDirs(entries: readonly Entry[]): Map<number, string> {
  const out = new Map<number, string>()
  let at = ""
  for (const e of entries) {
    if (e.kind !== "call") continue
    const { dir } = splitCd(e.command || e.line)
    if (dir && dir !== at) out.set(e.id, dir)
    at = dir
  }
  return out
}

/** Drawn again only when its own entry changed: entries are never mutated. */
export const EntryView = memo(function EntryView({ entry: e, id, open, closed, style, cwd, live, where = "" }: { entry: Entry; id?: string; open: boolean; closed?: boolean; style: SyntaxStyle; cwd: string; live?: boolean; where?: string }) {
  switch (e.kind) {
    case "user": {
      const images = e.parts.filter((p) => p.type === "image").length
      return (
        <box id={id} style={{ marginTop: 1, backgroundColor: color.userBg }}>
          <text fg={color.text}>
            <span fg={color.accent}>{"> "}</span>
            {clean(partsText(e)) + (images ? `  [${images} image${images === 1 ? "" : "s"}]` : "")}
          </text>
          {e.steer && <text fg={e.steer === "failed" ? color.bad : color.dim}>{"  " + steer[e.steer] + (e.error ? ": " + clean(e.error) : "")}</text>}
        </box>
      )
    }
    case "agent":
      return <markdown id={id} fg={color.text} content={clean(e.text)} streaming={!!live} syntaxStyle={style} conceal style={{ marginTop: 1 }} />
    case "thought":
      return <text id={id} fg={color.dim} style={{ marginTop: 1 }}><i>{clean(e.text.trim())}</i></text>
    case "note":
      return <text id={id} fg={e.error ? color.bad : color.dim} style={{ marginTop: 1 }}>{(e.error ? "error: " : "") + clean(e.text)}</text>
    case "perm":
      return e.answer === undefined ? null : <text id={id} fg={color.dim} style={{ marginTop: 1 }}>{clean(e.what.split("\n")[0] ?? "") + "\n  " + e.answer[0]!.toLowerCase() + e.answer.slice(1)}</text>
    case "call":
      return <Call id={id} call={e} open={open} closed={closed} cwd={cwd} where={where} />
  }
})

const dot = () => ({ running: color.warn, completed: color.ok, failed: color.bad })
const tail = 8
const diffLimit = 20

function Call({ id, call, open, closed, cwd, where }: { id?: string; call: Extract<Entry, { kind: "call" }>; open: boolean; closed?: boolean; cwd: string; where: string }) {
  // A leading "cd <dir> && " is left out, and the directory named when it changes; ctrl+o shows the command as run.
  const full = call.command || call.line
  const cd = splitCd(full)
  const summary = clean(cd.dir ? (call.command ? collapsedCommand(cd.rest) : cd.rest) : call.line)
  const chars = Array.from(summary.split("\n", 1)[0]!)
  const headline = chars.length > 72 ? chars.slice(0, 71).join("").trimEnd() + "…" : chars.join("")
  const line = open ? clean(full) : headline
  const lines = clean(call.output).trimEnd().split("\n")
  const has = lines.join("") !== ""
  const shown = open ? lines : lines.slice(-tail)
  let left = open ? Infinity : diffLimit
  return (
    <box id={id} style={{ marginTop: 1 }}>
      <text fg={color.text} wrapMode={open ? "word" : "none"} truncate={!open}>
        <span fg={dot()[call.status ?? "running"]}>● </span>
        <span fg={color.warn}>{"$ " + line}</span>
        {!open && where !== "" && <span fg={color.dim}>{"  in " + clean(where)}</span>}
      </text>
      {closed && (has || call.diffs.length > 0) && <text fg={color.dim} style={{ marginLeft: 2 }}>▸ Command output</text>}
      {!closed && has && <text fg={color.dim} style={{ marginLeft: 2 }}>{(shown.length < lines.length ? `… ${lines.length - shown.length} earlier lines\n` : "") + shown.join("\n")}</text>}
      {!closed && call.diffs.map((d) => {
        const all = diffLines(d)
        const take = all.slice(0, Math.max(left, 0))
        left -= take.length
        const adds = all.filter((l) => l.kind === "add").length
        const dels = all.filter((l) => l.kind === "del").length
        const path = d.path.startsWith(cwd + "/") ? d.path.slice(cwd.length + 1) : d.path
        return (
          <box key={d.path} style={{ marginLeft: 2 }}>
            <text fg={color.text}>
              <b>{clean(path)}</b>
              <span fg={color.ok}>{" +" + adds}</span>
              <span fg={color.bad}>{" -" + dels}</span>
              {d.oldText == null && <span fg={color.dim}> new file</span>}
            </text>
            {take.map((l, i) => (
              <text key={i} fg={diffColor()[l.kind]}>{sign[l.kind] + clean(l.text)}</text>
            ))}
            {take.length < all.length && <text fg={color.dim}>{`… ${all.length - take.length} more lines of this diff`}</text>}
          </box>
        )
      })}
    </box>
  )
}

const sign = { same: "  ", gap: "⋯ ", del: "- ", add: "+ " }
const diffColor = () => ({ same: color.dim, gap: color.dim, del: color.bad, add: color.ok })
