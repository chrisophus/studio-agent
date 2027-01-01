// What takes the place of the input for a while: lists, pickers, panels.
// Each takes the keys while it is open; esc closes it.
import { useEffect, useRef, useState } from "react"
import type { ScrollBoxRenderable } from "@opentui/core"
import { useKeyboard, useTerminalDimensions } from "@opentui/react"
import { errText, jobActive, jobState, money, option, type Client } from "../core.ts"
import { age, openSession, ownCommands, type Ctx, type SessionItem } from "../commands.ts"
import { clean, shortDir } from "../text.ts"
import { ListBox, type Row } from "./overlays/List.tsx"
import { JobPanel, type Job } from "./overlays/JobPanel.tsx"
import { color } from "./theme.ts"

/** Which one is open, and what it shows. */
export type OverlayState =
  | { kind: "none" }
  | { kind: "help" }
  /** The model or effort to set. */
  | { kind: "pick"; configId: "model" | "effort" }
  /** The sessions /resume found; all: of every directory. */
  | { kind: "sessions"; all: boolean; list: SessionItem[] }
  /** main, the sub-agents and the jobs; all: finished jobs too. at is the row chosen. */
  | { kind: "agents"; all: boolean; at: number }
  /** One job; from the list when back is set. */
  | { kind: "job"; id: number | string; back?: { all: boolean; at: number } }
  | { kind: "context" }

export function Overlay({ ctx, state, close }: { ctx: Ctx; state: OverlayState; close: () => void }) {
  switch (state.kind) {
    case "none":
      return null
    case "help":
      return <Help client={ctx.client} close={close} />
    case "pick":
      return <Picker client={ctx.client} configId={state.configId} close={close} />
    case "sessions":
      return <Sessions ctx={ctx} all={state.all} list={state.list} close={close} />
    case "agents":
      return <Agents ctx={ctx} all={state.all} start={state.at} close={close} />
    case "job":
      return <JobPanel key={String(state.id)} client={ctx.client} id={state.id} close={close} back={state.back && (() => ctx.open({ kind: "agents", ...state.back! }))} />
    case "context":
      return <Context client={ctx.client} close={close} />
  }
}

/** Up and down move through n rows, wrapping. */
const step = (at: number, by: number, n: number) => (n ? (at + by + n) % n : 0)

// ---- /help ---

const keys: [string, string][] = [
  ["enter", "send the message"],
  ["shift+enter", "new line (Ghostty, kitty, WezTerm, iTerm2 and others; not through every multiplexer)"],
  ["alt+enter, ctrl+j", "new line in any terminal"],
  ["esc", "open or leave copy mode (the agent keeps working)"],
  ["ctrl+c", "stop the turn on screen; when idle, leave copy mode or quit"],
  ["copy: h/j/k/l, gg/G", "move around the conversation; gg/G jump to start/end"],
  ["copy: /, ?, n/N", "search the whole conversation forward/backward; repeat/reverse"],
  ["copy: v/V, y", "mark characters/lines; copy the selection to the clipboard"],
  ["copy: zo/zc/za", "open/close/toggle this fold; zR/zM open/close all folds"],
  ["ctrl+b", "move running commands to the background (idle: page up)"],
  ["ctrl+o", "show everything: finished commands and thoughts, all command output"],
  ["pgup/pgdn", "scroll a page"],
  ["!<command>", "run a shell command yourself, with no model call; the model sees its output next turn"],
  ["/help", "show this list"],
  ["/quit", "leave"],
]

function Help({ client, close }: { client: Client; close: () => void }) {
  const { height } = useTerminalDimensions()
  const scroll = useRef<ScrollBoxRenderable>(null)
  useKeyboard((k) => {
    if (k.name === "escape" || k.name === "return" || k.name === "q" || (k.ctrl && k.name === "c")) close()
    else if (k.name === "up") scroll.current?.scrollBy(-1)
    else if (k.name === "down") scroll.current?.scrollBy(1)
    else if (k.name === "pageup") scroll.current?.scrollBy(-0.9, "viewport")
    else if (k.name === "pagedown" || k.name === "space") scroll.current?.scrollBy(0.9, "viewport")
  })
  const cmds = ownCommands(client)
  const kw = Math.max(...keys.map(([k]) => k.length)) + 2
  const cw = Math.max(...cmds.map((c) => c.name.length + 1 + (c.hint ? c.hint.length + 1 : 0))) + 2
  const n = client.skills.length
  const lines = keys.length + cmds.length + (n ? 1 : 0) + 6
  return (
    <box style={{ border: true, borderStyle: "rounded", borderColor: color.warn, paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
      <scrollbox ref={scroll} style={{ height: Math.max(5, Math.min(lines, height - 8)) }}>
        <text fg={color.text}><b>Keys</b></text>
        {keys.map(([k, d]) => (
          <text fg={color.text} key={k}>
            <b>{k.padEnd(kw)}</b>
            {d}
          </text>
        ))}
        <text fg={color.text} style={{ marginTop: 1 }}><b>Commands</b></text>
        {cmds.map((c) => (
          <text fg={color.text} key={c.name}>
            <b>{("/" + c.name + (c.hint ? " " + c.hint : "")).padEnd(cw)}</b>
            {c.description}
          </text>
        ))}
        {n > 0 && <text fg={color.text}>{`${n} skill${n === 1 ? "" : "s"}: type / to list them, keep typing to filter`}</text>}
        <text fg={color.text} style={{ marginTop: 1 }}>A message sent while the agent works steers it.</text>
      </scrollbox>
      <text fg={color.dim}>up/down scroll · esc closes</text>
    </box>
  )
}

// ---- /model and /effort ---

function Picker({ client, configId, close }: { client: Client; configId: "model" | "effort"; close: () => void }) {
  const o = option(client.main.options, configId)
  const vals = o?.options ?? []
  const [at, setAt] = useState(() => Math.max(0, vals.findIndex((v) => v.value === o?.currentValue)))
  const set = (keep: boolean) => {
    const v = vals[at]
    close()
    if (!v) return
    // Asked again here: the turn may have started while the picker was open.
    const why = client.settingRefusal(configId)
    if (why) {
      client.main.note(why)
      client.hooks.changed()
    } else client.setOption(configId, v.value, keep)
  }
  useKeyboard((k) => {
    if (k.name === "escape" || (k.ctrl && k.name === "c")) close()
    else if (k.name === "up") setAt((a) => step(a, -1, vals.length))
    else if (k.name === "down") setAt((a) => step(a, 1, vals.length))
    else if (k.name === "return") set(false)
    else if (k.name === "k" && configId === "model") set(true)
  })
  const rows: Row[] = vals.map((v) => ({ mark: v.value === o?.currentValue ? "✓ " : "  ", text: v.name || v.value }))
  const hint = configId === "model" ? "up/down choose · enter set and trim · k set and keep context · esc close" : "up/down choose · enter set · esc close"
  return <ListBox title={configId} rows={rows} at={at} hint={hint} />
}

// ---- /resume ---

function Sessions({ ctx, all, list, close }: { ctx: Ctx; all: boolean; list: SessionItem[]; close: () => void }) {
  const [at, setAt] = useState(0)
  useKeyboard((k) => {
    if (k.name === "escape" || (k.ctrl && k.name === "c")) close()
    else if (k.name === "up") setAt((a) => step(a, -1, list.length))
    else if (k.name === "down") setAt((a) => step(a, 1, list.length))
    else if (k.name === "return") {
      const s = list[at]
      close()
      if (s) openSession(ctx, s.sessionId)
    }
  })
  const rows: Row[] = list.map((s) => ({
    text: age(s.updatedAt).padEnd(8) + " " + (all ? shortDir(s.cwd ?? "") + "  " : "") + (clean(s.title ?? "").split("\n")[0] || s.sessionId) + (s._meta?.agent ? " (running)" : ""),
  }))
  return <ListBox title={all ? "sessions" : "sessions of this directory"} rows={rows} at={at} hint={`${at + 1} of ${list.length} · up/down choose · enter open · esc close`} />
}

// ---- /agents and /jobs ---

type Target = { session: string } | { job: number | string }

/** The rows of the agents list, and what each opens. */
export function agentRows(client: Client, all: boolean): { rows: Row[]; targets: Target[] } {
  const rows: Row[] = [{ text: "main" + (client.views.get(client.sid)?.busy ? " · working" : "") }]
  const targets: Target[] = [{ session: client.sid }]
  for (const s of client.subs) {
    const v = client.view(s.sessionId)
    if (v.over) continue
    const task = clean(String(s.task ?? "")).split("\n")[0]
    const cost = money(Number(s.costUSD) || 0)
    const state = v.fork ? (v.busy ? "working" : "idle, /join brings it back, /quit drops it") : v.busy ? "working" : `${s.state ?? ""} · ${s.turns ?? 0} turn${s.turns === 1 ? "" : "s"}`
    rows.push({ text: [v.name, state, cost, task].join(" · ") })
    targets.push({ session: s.sessionId })
  }
  const jobs = client.jobs as Job[]
  const shown = all ? jobs : jobs.filter(jobActive)
  for (const j of shown) {
    rows.push({ text: [`job ${j.id}${j.name ? ` (${j.name})` : ""}`, jobState(j), j.seconds !== undefined ? Math.round(j.seconds) + "s" : "", clean(j.command ?? "").split("\n")[0]].filter(Boolean).join(" · ") })
    targets.push({ job: j.id })
  }
  return { rows, targets }
}

function Agents({ ctx, all, start, close }: { ctx: Ctx; all: boolean; start: number; close: () => void }) {
  const c = ctx.client
  const [at, setAt] = useState(start)
  const { rows, targets } = agentRows(c, all)
  const last = targets.length - 1
  const cur = Math.min(at, last)
  useKeyboard((k) => {
    if (k.name === "escape" || (k.ctrl && k.name === "c")) close()
    else if (k.name === "up") {
      if (cur === 0) close()
      else setAt(cur - 1)
    } else if (k.name === "down") setAt(Math.min(cur + 1, last))
    else if (k.name === "return" || k.name === "right") {
      const t = targets[cur]
      if (!t) return
      if ("job" in t) ctx.open({ kind: "job", id: t.job, back: { all, at: cur } })
      else {
        close()
        c.show(t.session)
      }
    }
  })
  return <ListBox rows={rows} at={cur} hint="up/down choose · enter or → opens · esc close" />
}

// ---- /context ---

type ContextRow = { name: string; value: string; share?: number }

function Context({ client, close }: { client: Client; close: () => void }) {
  const { width } = useTerminalDimensions()
  const [rows, setRows] = useState<ContextRow[] | undefined>()
  const [error, setError] = useState("")
  useEffect(() => {
    let on = true
    client.contextReport().then(
      (r) => on && setRows(r),
      (e) => on && setError(errText(e)),
    )
    return () => void (on = false)
  }, [client])
  useKeyboard((k) => {
    if (k.name === "escape" || k.name === "return" || k.name === "q" || (k.ctrl && k.name === "c")) close()
  })
  const nw = Math.max(12, ...(rows ?? []).map((r) => r.name.length)) + 2
  const vw = Math.max(0, ...(rows ?? []).map((r) => r.value.length)) + 2
  const bar = Math.max(width - nw - vw - 8, 10)
  return (
    <box style={{ border: true, borderStyle: "rounded", borderColor: color.warn, paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
      <text fg={color.warn}>context</text>
      {error ? (
        <text fg={color.bad}>{"error: " + error}</text>
      ) : !rows ? (
        <text fg={color.dim}>asking the agent…</text>
      ) : (
        rows.map((r) => (
          <text fg={color.text} key={r.name} wrapMode="none" truncate>
            <span fg={color.dim}>{r.name.padEnd(nw)}</span>
            {r.value.padEnd(vw)}
            {r.share !== undefined && <span fg={color.accent}>{"█".repeat(Math.max(r.share > 0 ? 1 : 0, Math.round(r.share * bar)))}</span>}
          </text>
        ))
      )}
      <text fg={color.dim} style={{ marginTop: 1 }}>esc closes</text>
    </box>
  )
}
