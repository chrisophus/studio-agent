// What the person types that the program acts on itself: /commands of its
// own and ! lines. Anything else goes to the agent as a message. The rules
// every client shares (what is sent, the notes that result) are the core's
// (client.command); what is here is about this terminal's screen: pickers,
// lists, panels, and starting another agent program.
import type { Link } from "./link.ts"
import { commands, type Client } from "./core.ts"
import type { OverlayState } from "./ui/Overlays.tsx"
import { jobActive } from "./ui/overlays/JobPanel.tsx"
import { quitStops } from "./ui/QuitBox.tsx"

/** What a command can reach. */
export type Ctx = {
  link: Link
  client: Client
  /** Leaves; with stop the agent is not kept for this client. */
  quit(stop: boolean): void
  /** Leaves, asking first when something still runs. */
  tryQuit(): void
  /** Puts a list, picker or panel in place of the input. */
  open(o: OverlayState): void
  /** A line above the input, for what is not part of a conversation. */
  flash(text: string): void
  /** Replaces what is typed. */
  setInput(text: string): void
}

export type Command = { name: string; hint?: string; description: string }

// The terminal's own, and its wording of the core's where it differs.
const terminal: Command[] = [
  { name: "help", description: "Show the keys and commands" },
  { name: "agents", hint: "[n|main]", description: "List the sub-agents and jobs and switch to one" },
  { name: "jobs", hint: "[all]", description: "List the background jobs (all: finished ones too)" },
  { name: "resume", hint: "[all|id]", description: "Go to another session of this directory (all: of every directory)" },
  { name: "quit", description: "Leave (in a fork: drop it and go back to main)" },
  { name: "exit", description: "Leave" },
]

// The order of the menu and of /help.
const order = ["help", "agents", "main", "jobs", "model", "effort", "context", "mcp", "compact", "recap", "undo", "background", "resume", "clear", "fork", "join", "quit", "exit"]

/** The program's own commands, for the menu and /help. */
export function ownCommands(_client: Client): Command[] {
  const all = new Map<string, Command>()
  for (const c of commands) all.set(c.name, c)
  for (const c of terminal) all.set(c.name, c)
  const rank = (n: string) => (order.includes(n) ? order.indexOf(n) : order.length)
  return [...all.values()].sort((a, b) => rank(a.name) - rank(b.name))
}

/** A note in the conversation on screen. */
export function say(ctx: Ctx, text: string, error = false) {
  const c = ctx.client
  ;(c.cur ?? c.main).note(text, error)
  c.hooks.changed()
  c.hooks.jump()
}

const onMain = "this applies to the main session; /main switches back"

// The input clears the line above it once a command is done: what is said
// there about a command comes after.
const flashAfter = (ctx: Ctx, text: string) => queueMicrotask(() => ctx.flash(text))

/**
 * Acts on text that is the program's to act on. Returns "done" when it did
 * (the input is cleared), "kept" when it refused and the input stays, and
 * "send" for a message to the agent.
 */
export function run(ctx: Ctx, text: string): "done" | "kept" | "send" {
  const c = ctx.client
  const v = c.cur
  const away = !!v && v.sid !== c.sid // a sub-agent or a fork is on screen
  const [, name = "", rest = ""] = /^\/(\w+)(?:\s+([\s\S]*))?$/.exec(text) ?? []
  const arg = rest.trim()

  if (text === "/quit" || text === "/exit") {
    // In a fork the core drops it; from a sub-agent's view it is not clear what is meant.
    if (v?.fork) c.command("/quit")
    else if (away) say(ctx, "/quit quits from main: /main goes back to it")
    else ctx.tryQuit()
    return "done"
  }
  if (text === "/help") {
    ctx.open({ kind: "help" })
    return "done"
  }
  if (text === "/jobs" || text === "/jobs all") {
    const all = text === "/jobs all"
    if (!c.jobs.length) say(ctx, "no jobs in this session")
    else if (!all && !c.jobs.some(jobActive)) say(ctx, "no active jobs")
    else ctx.open({ kind: "agents", all, at: 1 + c.subs.filter((s) => !c.view(s.sessionId).over).length })
    return "done"
  }
  if (text === "/main" || name === "agents") {
    agents(ctx, text === "/main" ? "main" : arg)
    return "done"
  }
  if (!c.isOpen) return "send" // the input says why it is not sent

  if (text.startsWith("!")) {
    // A command refused while the session works stays in the input, to run later.
    if (!away && text.slice(1).trim() && (c.main.busy || c.main.phase)) {
      say(ctx, "the session is working; run the command when it is done")
      return "kept"
    }
    return "send"
  }
  if (name === "resume") {
    if (away) say(ctx, onMain)
    else void resume(ctx, arg)
    return "done"
  }
  if ((name === "model" || name === "effort") && !arg) {
    if (away) return say(ctx, onMain), "done"
    const why = c.settingRefusal(name)
    if (why) say(ctx, why)
    else ctx.open({ kind: "pick", configId: name })
    return "done"
  }
  if (text === "/clear" && !away && !c.main.busy) {
    const stops = quitStops(c)
    if (stops.length) {
      say(ctx, "changing the session would stop what still runs; wait for it or stop it first:\n" + stops.map((s) => "  " + s).join("\n"))
      return "done"
    }
    const old = c.sid
    c.command(text)
    flashAfter(ctx, `a new session; the one before is kept (/resume ${old} returns to it)`)
    return "done"
  }
  return "send"
}

/** /agents [n|main] and /main. */
function agents(ctx: Ctx, arg: string) {
  const c = ctx.client
  const subs = c.subs.filter((s) => !c.view(s.sessionId).over)
  if (arg === "main") {
    if (c.sid) c.show(c.sid)
    return
  }
  if (!arg) {
    if (!subs.length && !c.jobs.some(jobActive)) return say(ctx, "no sub-agents in this session")
    const at = subs.findIndex((s) => s.sessionId === c.shown)
    ctx.open({ kind: "agents", all: false, at: at + 1 })
    return
  }
  const s = c.subs.find((x) => String(x.number ?? c.view(x.sessionId).info?.number) === arg)
  if (!s) {
    // A fork that ended is no longer listed, but its conversation is still here.
    const gone = [...c.views.values()].find((x) => x.fork && x.over && String(x.info?.number) === arg)
    return say(ctx, gone ? `agent ${arg} has ended (-resume ${gone.sid} continues it)` : `no agent ${arg} (/agents lists them)`)
  }
  if (c.view(s.sessionId).over) return say(ctx, `agent ${arg} has ended (-resume ${s.sessionId} continues it)`)
  c.show(s.sessionId)
}

/** How long ago, in a few letters. */
export function age(iso: string | undefined, now = Date.now()): string {
  const s = (now - Date.parse(iso ?? "")) / 1000
  if (!(s >= 0)) return "-"
  if (s < 60) return "just now"
  if (s < 3600) return Math.floor(s / 60) + "m ago"
  if (s < 48 * 3600) return Math.floor(s / 3600) + "h ago"
  return Math.floor(s / 86400) + "d ago"
}

export type SessionItem = { sessionId: string; cwd?: string; title?: string; updatedAt?: string; _meta?: { agent?: unknown } }

/** /resume, /resume all, /resume <id>: lists the sessions to go to, or goes to one. */
async function resume(ctx: Ctx, arg: string) {
  const c = ctx.client
  const stops = quitStops(c)
  if (stops.length) return say(ctx, "changing the session would stop what still runs; wait for it or stop it first:\n" + stops.map((s) => "  " + s).join("\n"))
  const all = arg !== ""
  flashAfter(ctx, "listing sessions…")
  let list: SessionItem[]
  try {
    const l = await c.sessions(all ? undefined : c.cwd)
    list = [...l.running, ...l.saved]
  } catch (e) {
    ctx.flash("")
    return say(ctx, "could not list the sessions: " + (e instanceof Error ? e.message : String(e)), true)
  }
  ctx.flash("")
  if (arg && arg !== "all") {
    const s = list.find((x) => x.sessionId === arg)
    if (!s) return say(ctx, `there is no session ${arg}`, true)
    return openSession(ctx, s.sessionId)
  }
  list = list.filter((s) => s.sessionId !== c.sid)
  if (!list.length) return say(ctx, all ? "there are no other sessions" : "there are no other sessions in this directory; /resume all lists those of every directory")
  ctx.open({ kind: "sessions", all, list })
}

/** Goes to another session: its own agent, which the hub starts or joins. The old agent is told bye. */
export function openSession(ctx: Ctx, sid: string) {
  const c = ctx.client
  const old = c.sid
  if (sid === old) return say(ctx, "that session is on screen")
  c.hooks.connect(sid)
  flashAfter(ctx, `session ${sid}; the one before is kept (/resume ${old} returns to it)`)
}
