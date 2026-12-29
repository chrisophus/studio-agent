import { useKeyboard } from "@opentui/react"
import type { Client } from "../core.ts"
import { color } from "./theme.ts"

/** What quitting would stop: the turn at work, forks not joined, sub-agents at work, running jobs. */
export function quitStops(client: Client): string[] {
  const out: string[] = []
  const main = client.views.get(client.sid)
  if (main && main.pending > 0) out.push("main's turn, at work now")
  for (const s of client.subs) {
    const v = client.view(s.sessionId)
    if (v.over) continue
    if (v.fork) out.push(`${v.name}, a fork, not joined${v.busy ? ", at work now" : ""} (-resume ${v.sid} continues it)`)
    else if (v.busy) out.push(`${v.name}, a sub-agent at work: ${String(s.task ?? "").split("\n")[0]}`)
  }
  for (const j of client.jobs) if (j.state === "running") out.push(`job ${j.id}: ${String(j.command ?? j.name ?? "").split("\n")[0]}`)
  return out
}

export function QuitBox({ client, quit, close }: { client: Client; quit: (stop: boolean) => void; close: () => void }) {
  useKeyboard((k) => {
    if (k.name === "y" || (k.ctrl && k.name === "c")) quit(true)
    else if (k.name === "k") quit(false)
    else if (k.name === "n" || k.name === "escape") close()
  })
  const stops = quitStops(client)
  return (
    <box style={{ border: true, borderStyle: "rounded", borderColor: color.warn, paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
      <text fg={color.warn}>quitting stops what still runs here:</text>
      <text fg={color.text}>{stops.slice(0, 6).map((s) => "  " + s).join("\n") + (stops.length > 6 ? `\n  … and ${stops.length - 6} more` : "")}</text>
      <text fg={color.text} style={{ marginTop: 1 }}>y) quit and stop it all   k) keep it running   n) stay</text>
    </box>
  )
}
