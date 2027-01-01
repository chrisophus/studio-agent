import { useEffect, useRef, useState } from "react"
import { useTerminalDimensions } from "@opentui/react"
import { color } from "./theme.ts"

const separator = " · "
const frames = ["·", "✢", "✳", "✶", "✻", "✽", "✻", "✶", "✳", "✢"]

/** How long something took: 13s, 1m 05s. */
export function took(ms: number): string {
  const s = Math.floor(ms / 1000)
  return s < 60 ? s + "s" : Math.floor(s / 60) + "m " + String(s % 60).padStart(2, "0") + "s"
}

/** What the model has written this turn, about four characters to a token: "" for none. */
export function tokens(chars: number): string {
  const n = Math.floor(chars / 4)
  return n <= 0 ? "" : ` · ↓ ${n < 1000 ? n : (n / 1000).toFixed(1) + "k"} tokens`
}

/** Turn status and shortcuts. Only the keys wrap when the terminal is very narrow. */
export function Activity({ working, waits, label, name, canStop, canBackground, details, chars = 0 }: { working: boolean; waits: boolean; label: string; name: string; canStop: boolean; canBackground: boolean; details?: "show" | "hide"; chars?: number }) {
  const { width } = useTerminalDimensions()
  const [now, setNow] = useState(Date.now())
  const since = useRef(0)
  const last = useRef("")
  const from = useRef(0)
  if (working && !since.current) {
    since.current = Date.now()
    from.current = chars
  }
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
  let text = label === "ready" && last.current ? last.current : [name, label].filter(Boolean).join(" · ")
  let fg = color.dim
  let count = ""
  if (waits) {
    text = "? Waiting for your answer"
    fg = color.warn
  } else if (working) {
    const ran = Math.max(now - since.current, 0)
    const verb = label && label !== "working…" ? label[0]!.toUpperCase() + label.slice(1) : "Working…"
    text = [`${frames[Math.floor(ran / 1000) % frames.length]} ${name ? name + separator : ""}${verb}`, took(ran)].join(separator)
    count = tokens(chars - from.current)
    fg = color.work
  }
  const actions: [key: string, full: string, short: string][] = []
  if (working && canStop) actions.push(["Ctrl+C", "stop", "stop"])
  if (working && canBackground) actions.push(["Ctrl+B", "background", "bg"])
  if (details) actions.push(["Ctrl+O", `${details} details`, details])
  if (!actions.length) return <text fg={fg} wrapMode="none" truncate style={{ paddingLeft: 1, height: 1, flexShrink: 0 }}>{text + count}</text>

  const full = actions.map(([key, label]) => `${key} ${label}`).join(separator)
  const short = actions.map(([key, , label]) => `${key} ${label}`).join(separator)
  const keys = actions.map(([key]) => key).join(" ")
  const room = width - 1 // left padding
  const statusRoom = Math.min(text.length, 12) + separator.length // leave a readable status preview
  // Shortcut labels are ASCII apart from the single-cell separator. Reserve their
  // space, and let the renderer clip only the status (which may contain wide text).
  const hints = [full, short, keys].find((hint) => hint.length + statusRoom <= room)
  if (!hints) {
    const only = [full, short, keys].find((hint) => hint.length <= room) ?? keys
    return <text fg={fg} wrapMode="word" style={{ paddingLeft: 1, flexShrink: 0 }}>{only}</text>
  }
  const showCount = text.length + separator.length + hints.length + count.length <= room
  return (
    <box style={{ flexDirection: "row", paddingLeft: 1, height: 1, flexShrink: 0 }}>
      <text fg={fg} wrapMode="none" truncate style={{ minWidth: 0, flexShrink: 1 }}>{text}</text>
      <text fg={fg} wrapMode="none" style={{ flexShrink: 0 }}>{separator + hints}</text>
      {showCount && count && <text fg={fg} wrapMode="none" truncate style={{ minWidth: 0, flexShrink: 1 }}>{count}</text>}
    </box>
  )
}
