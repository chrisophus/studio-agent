// A list to choose from, in a box where the input was: the pickers, the
// sessions to resume, the agents and jobs. Keys are the caller's; this draws.
import { color } from "../theme.ts"

export type Row = { text: string; mark?: string; dim?: boolean }

/** The rows around the chosen one, at most size of them. */
export function windowOf<T>(rows: T[], at: number, size: number): { from: number; shown: T[] } {
  const from = Math.max(0, Math.min(at - Math.floor(size / 2), rows.length - size))
  return { from, shown: rows.slice(from, from + size) }
}

export function ListBox({ title, rows, at, hint, size = 10 }: { title?: string; rows: Row[]; at: number; hint: string; size?: number }) {
  const { from, shown } = windowOf(rows, at, size)
  return (
    <box style={{ border: true, borderStyle: "rounded", borderColor: color.warn, paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
      {title && <text fg={color.warn}>{title}</text>}
      {from > 0 && <text fg={color.dim}>{`… ${from} more above`}</text>}
      {shown.map((r, i) =>
        from + i === at ? (
          <text key={from + i} wrapMode="none" truncate fg={color.accent}>
            <b>{"› " + (r.mark ?? "") + r.text}</b>
          </text>
        ) : (
          <text key={from + i} wrapMode="none" truncate fg={r.dim ? color.dim : color.text}>
            {"  " + (r.mark ?? "") + r.text}
          </text>
        ),
      )}
      {from + shown.length < rows.length && <text fg={color.dim}>{`… ${rows.length - from - shown.length} more below`}</text>}
      <text fg={color.dim} style={{ marginTop: 1 }}>{hint}</text>
    </box>
  )
}
