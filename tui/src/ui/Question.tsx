import { useEffect, useRef, useState } from "react"
import type { ScrollBoxRenderable } from "@opentui/core"
import { useKeyboard, useTerminalDimensions } from "@opentui/react"
import type { Entry } from "../core.ts"
import { clean } from "../text.ts"
import { color } from "./theme.ts"

// A question can come up while the person types: enter is not taken as an
// answer until it has been on screen this long, and any other key starts
// the wait again.
export const settle = 700

type Perm = Extract<Entry, { kind: "perm" }>

export function Question({ question, more, answer, stop }: { question: Perm; more: number; answer: (optionId: string) => void; stop: () => void }) {
  const shown = useRef(performance.now())
  const done = useRef(false)
  const scroll = useRef<ScrollBoxRenderable>(null)
  const [open, setOpen] = useState(false)
  const [overflow, setOverflow] = useState(false)
  const { width, height } = useTerminalDimensions()
  const what = clean(question.what)
  const preview = Math.max(1, Math.min(10, Math.floor(height / 3)))
  const room = open ? Math.max(preview, height - 10) : preview
  useEffect(() => {
    const box = scroll.current
    if (!box || open) return
    box.afterLayout(() => setOverflow(box.scrollHeight > box.viewport.height))
  }, [open, width, height, what])
  const options = question.choices
  const first = (kind: string) => options.find((o) => o.kind === kind)
  const allow = first("allow_once") ?? options[0]
  useKeyboard((k) => {
    if (done.current) return
    if (k.ctrl && k.name === "c") return stop()
    if (k.ctrl && k.name === "o" && (open || overflow)) {
      shown.current = performance.now()
      scroll.current?.scrollTo(0)
      setOpen(!open)
      return
    }
    if (k.ctrl || k.meta) return
    if (open && /^(up|down|pageup|pagedown|home|end)$/.test(k.name)) {
      k.preventDefault()
      shown.current = performance.now()
      const box = scroll.current
      if (k.name === "home" || k.name === "end") box?.scrollTo(k.name === "home" ? 0 : box.scrollHeight)
      else if (k.name === "pageup" || k.name === "pagedown") box?.scrollBy(k.name === "pageup" ? -0.9 : 0.9, "viewport")
      else box?.scrollBy(k.name === "up" ? -1 : 1)
      return
    }
    let chosen: Perm["choices"][number] | undefined
    if (k.name === "return") {
      if (performance.now() - shown.current >= settle) chosen = allow
    } else if (/^[1-9]$/.test(k.name)) chosen = options[Number(k.name) - 1]
    else if (k.name === "y") chosen = allow
    else if (k.name === "a") chosen = first("allow_always")
    else if (k.name === "n" || k.name === "escape") chosen = first("reject_once")
    if (!chosen) {
      shown.current = performance.now()
      return
    }
    done.current = true
    answer(chosen.optionId)
  })
  return (
    <box style={{ border: true, borderStyle: "rounded", borderColor: color.warn, paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
      <scrollbox id="permission-details" ref={scroll} style={{ maxHeight: room, flexShrink: 0 }}>
        <text fg={color.text} wrapMode="word">{what}</text>
      </scrollbox>
      {open || overflow ? <text fg={color.dim}>{open ? "Ctrl+O hide details · ↑/↓ or PgUp/PgDn scroll" : "Ctrl+O show details"}</text> : null}
      <text fg={color.text} style={{ marginTop: 1 }}>
        {options.map((o, i) => (
          <span key={o.optionId} fg={o === allow ? color.warn : undefined}>{`${i + 1}) ${o.name}${o === allow ? " (enter)" : ""}   `}</span>
        ))}
      </text>
      {more > 0 && <text fg={color.dim}><i>{`${more} more to answer after this one`}</i></text>}
    </box>
  )
}
