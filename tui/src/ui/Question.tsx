import { useRef, useState } from "react"
import { useKeyboard } from "@opentui/react"
import type { Entry } from "../core.ts"
import { clean } from "../text.ts"
import { color } from "./theme.ts"

// A question can come up while the person types: enter is not taken as an
// answer until it has been on screen this long, and any other key starts
// the wait again.
export const settle = 700

type Perm = Extract<Entry, { kind: "perm" }>

export function Question({ question, more, open, answer, stop }: { question: Perm; more: number; open: boolean; answer: (optionId: string) => void; stop: () => void }) {
  const shown = useRef(performance.now())
  const done = useRef(false)
  const [, redraw] = useState(0)
  const options = question.choices
  const first = (kind: string) => options.find((o) => o.kind === kind)
  const allow = first("allow_once") ?? options[0]
  useKeyboard((k) => {
    if (done.current) return
    if (k.ctrl && k.name === "c") return stop()
    if (k.ctrl || k.meta) return
    let chosen: Perm["choices"][number] | undefined
    if (k.name === "return") {
      if (performance.now() - shown.current >= settle) chosen = allow
    } else if (/^[1-9]$/.test(k.name)) chosen = options[Number(k.name) - 1]
    else if (k.name === "y") chosen = allow
    else if (k.name === "a") chosen = first("allow_always")
    else if (k.name === "n" || k.name === "escape") chosen = first("reject_once")
    if (!chosen) {
      shown.current = performance.now()
      redraw((n) => n + 1)
      return
    }
    done.current = true
    answer(chosen.optionId)
  })
  // "Allow: <command>" over a reason and the command: the reason is shown whole.
  const what = clean(question.what)
  const lines = what.split("\n")
  const limit = open ? 200 : 10
  const body = lines.length > limit ? lines.slice(0, limit).join("\n") + `\n… ${lines.length - limit} more lines${open ? "" : " (ctrl+o shows all)"}` : what
  return (
    <box style={{ border: true, borderStyle: "rounded", borderColor: color.warn, paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
      <text fg={color.text}>{body}</text>
      <text fg={color.text} style={{ marginTop: 1 }}>
        {options.map((o, i) => (
          <span key={o.optionId} fg={o === allow ? color.warn : undefined}>{`${i + 1}) ${o.name}${o === allow ? " (enter)" : ""}   `}</span>
        ))}
      </text>
      {more > 0 && <text fg={color.dim}><i>{`${more} more to answer after this one`}</i></text>}
    </box>
  )
}
