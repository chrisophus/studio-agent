import { useEffect, useRef, useState } from "react"
import { color } from "./theme.ts"

const frames = ["·", "✢", "✳", "✶", "✻", "✽", "✻", "✶", "✳", "✢"]

/** How long something took: 13s, 1m 05s. */
export function took(ms: number): string {
  const s = Math.floor(ms / 1000)
  return s < 60 ? s + "s" : Math.floor(s / 60) + "m " + String(s % 60).padStart(2, "0") + "s"
}

/** One line on what goes on now: the turn under way and how long it has run, or how long the last one took. */
export function Activity({ working, waits, label, name }: { working: boolean; waits: boolean; label: string; name: string }) {
  const [now, setNow] = useState(Date.now())
  const since = useRef(0)
  const last = useRef("")
  if (working && !since.current) since.current = Date.now()
  if (!working && since.current) {
    const at = new Date()
    last.current = `✻ Worked for ${took(Date.now() - since.current)} · done ${at.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}`
    since.current = 0
  }
  useEffect(() => {
    if (!working) return
    const t = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(t)
  }, [working])
  let text = last.current
  let fg = color.dim
  if (waits) {
    text = "? Waiting for your answer"
    fg = color.warn
  } else if (working) {
    const ran = Math.max(now - since.current, 0)
    const verb = label && label !== "working…" ? label[0]!.toUpperCase() + label.slice(1) : "Working…"
    text = `${frames[Math.floor(ran / 1000) % frames.length]} ${name ? name + " " : ""}${verb} (${took(ran)} · esc stops)`
    fg = color.work
  }
  return <text fg={fg} style={{ paddingLeft: 1, height: 1, flexShrink: 0 }}>{text}</text>
}
