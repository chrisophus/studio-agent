// The link to an agent: starts `studio-agent share`, reads its hub's log into
// the shared Client, and sends what the client sends. The hub does the steps
// no one client owns (the greeting, opening the session, sub-agents and
// jobs), so this only passes lines along.
import { spawn, type ChildProcess } from "node:child_process"
import { basename } from "node:path"
import { createInterface } from "node:readline"
import { Client } from "./core.ts"
import { hubLine, type Departure, type Rpc } from "./hub.ts"

export type Options = {
  /** The studio-agent binary. */
  agent: string
  /** Flags for the agent, as `studio-agent acp` takes them. */
  args: string[]
  cwd: string
  resume?: string
  /** What a session started here is given (session/new's _meta). */
  newMeta?: Record<string, unknown>
  mcpServers?: unknown[]
  version?: string
  /** Starts the agent; a test gives its own. */
  spawn?: typeof spawn
}

/** What the hub said became of the agent when this client left. */
export type Left = Partial<Departure> & { pid?: number }

type Listener = () => void

/** What the UI works with. It outlives a reload of the UI's code. */
export type Link = {
  client: Client
  /** For useSyncExternalStore: a number that changes when something shown has. */
  subscribe(fn: Listener): () => void
  version(): number
  /** jump: show the end of the conversation. restore and alert carry a text; context, settings and pick none. */
  on(event: "jump" | "restore" | "alert" | "context" | "settings" | "pick", fn: (text: string) => void): () => void
  /** What is typed and not sent, kept here so a reload does not lose it. */
  draft: string
  /** The session to name when the program ends. */
  session(): string
  /** Why the agent is of no use any more; "" while it is. */
  over(): string
  /** Resolves when the agent runs, with an error when it could not be started. */
  started: Promise<string | undefined>
  /** Leaves. With stop the agent is told this client does not need it kept: it ends if no other client is there. */
  leave(stop: boolean): Promise<Left | undefined>
  /** Release a failed startup, stopping only an agent we started, not one we joined. */
  abortStartup(): Promise<Left | undefined>
  /** The end of what the agent wrote to stderr. */
  stderr(): string
  pid(): number | undefined
}

export function connect(o: Options): Link {
  const listeners = new Set<Listener>()
  const events = new Map<string, Set<(text: string) => void>>()
  let version = 0
  let scheduled = false
  const changed = () => {
    version++
    if (scheduled) return
    scheduled = true
    // One draw for a burst of lines.
    setImmediate(() => {
      scheduled = false
      for (const fn of listeners) fn()
    })
  }
  // What is said before the screen listens (a session that could not be
  // opened) is kept for it.
  const unheard: [string, string][] = []
  const emit = (name: string, text = "") => {
    const to = events.get(name)
    if (!to?.size) {
      if (name === "alert" || name === "pick") unheard.push([name, text])
      return
    }
    for (const fn of to) fn(text)
  }

  let child: ChildProcess | undefined
  let gen = 0 // counts agents: lines of an earlier one are dropped
  let upto = -1
  let calls = 0
  let over = ""
  let stderr = ""
  let sid = ""
  let ownsAgent = false
  let leaving: ((l: Left | undefined) => void) | undefined
  const waiting = new Map<string, { resolve(v: unknown): void; reject(e: Error): void }>()
  const write = (line: unknown) => {
    if (child?.stdin?.writable) child.stdin.write(JSON.stringify(line) + "\n")
  }
  const end = (why: string) => {
    if (over) return
    over = why
    for (const c of waiting.values()) c.reject(new Error("the agent ended"))
    waiting.clear()
    changed()
  }

  const client: Client = new Client({ name: "studio-agent-tui", version: o.version ?? "dev" }, {
    send: (msg: unknown, key: string) => {
      asked(msg as Rpc)
      write(key ? { send: msg, key } : { send: msg })
    },
    call: (method: string, params: unknown) =>
      new Promise((resolve, reject) => {
        if (over) return reject(new Error("the agent ended"))
        const id = "c" + ++calls
        waiting.set(id, { resolve, reject })
        write({ call: id, method, params })
      }),
    changed,
    jump: () => emit("jump"),
    opened: (s: string) => {
      sid = s
      changed()
    },
    forget: () => {},
    // Each session has an agent of its own: another one is another program.
    connect: (session: string) => start(session),
    ended: end,
    alert: (text: string) => emit("alert", text),
    pick: () => emit("pick"),
    restore: (text: string) => emit("restore", text),
    settings: () => emit("settings"),
    context: () => emit("context"),
  })
  if (o.newMeta) client.newMeta = o.newMeta
  if (o.mcpServers) client.mcpServers = o.mcpServers
  client.defaultCwd = o.cwd

  let resolveStarted: (err: string | undefined) => void = () => {}
  const started = new Promise<string | undefined>((r) => (resolveStarted = r))

  function start(session: string) {
    const my = ++gen
    const old = child
    // What was asked of the agent before is not answered any more.
    for (const c of waiting.values()) c.reject(new Error("the session changed"))
    waiting.clear()
    ownTurns.clear()
    ownForks.clear()
    if (old) {
      // The agent of the session before is not kept for this client.
      old.stdin?.write(JSON.stringify({ bye: true }) + "\n")
      old.stdin?.end()
    }
    upto = -1
    ownsAgent = !session
    stderr = ""
    client.connected = false
    client.reset()
    client.want.session = session
    client.want.show = session
    const kid = (child = (o.spawn ?? spawn)(o.agent, ["share", ...(session ? [session] : []), ...o.args], { cwd: o.cwd, stdio: ["pipe", "pipe", "pipe"] }))
    kid.stdin!.on("error", () => {}) // writing to an agent that is gone fails; its end is told below
    kid.stderr!.on("data", (d: Buffer) => {
      if (my === gen) stderr = (stderr + d.toString()).slice(-8192)
    })
    kid.on("spawn", () => resolveStarted(undefined))
    kid.on("error", (e) => {
      resolveStarted(e.message)
      if (my === gen) end("could not start " + o.agent + ": " + e.message)
    })
    kid.on("close", () => {
      if (my !== gen) return
      leaving?.(undefined)
      end("the agent process ended")
    })
    createInterface({ input: kid.stdout! }).on("line", (line) => {
      if (my !== gen) return
      const m = hubLine(line)
      if (!m) return
      if (leaving) {
        if ("left" in m) leaving({ pid: kid.pid, ...m.left })
        return
      }
      if ("hello" in m) {
        // `share <session>` can be the agent or a bridge to a live one.
        // The Go hub names its socket for the PID of the agent that owns it.
        if (kid.pid && typeof m.hello.socket === "string") ownsAgent = basename(m.hello.socket) === `${kid.pid}.share.sock`
        upto = m.hello.upto
        client.oldHub = !m.hello.does
        client.connected = true
        if (upto < 0) client.caughtUp()
      } else if ("answer" in m) {
        const c = waiting.get(m.answer)
        waiting.delete(m.answer)
        if (!c) return
        if (m.error) c.reject(new Error(m.error))
        else if (m.msg?.error) c.reject(Object.assign(new Error(m.msg.error.message), { data: m.msg.error.data }))
        else c.resolve(m.msg?.result ?? {})
      } else if ("state" in m) {
        client.state(m.state)
      } else if ("closed" in m || "gone" in m) {
        end(client.detachedElsewhere ? "another client took this agent over; it goes on there" : "the agent ended")
      } else if ("seq" in m) {
        if (m.sent) client.sent(m.msg)
        else {
          answered(m.msg)
          client.received(m.msg)
        }
        if (my !== gen) return // what it said made the client start another agent
        if (m.seq >= upto) client.caughtUp()
      }
      changed()
    })
    write({ hub: "", after: -1, kept: true })
    changed()
  }

  // The turns this client started and the agent has not answered, by the
  // request's id: the session each runs in. Another client's turn is not here.
  const ownTurns = new Map<string, string>()
  const ownForks = new Set<string>()
  function asked(m: Rpc) {
    const sid = m.params?.sessionId
    if (m.id === undefined || !sid) return
    if (m.method === "session/prompt" || m.method === "_studio-agent/run") ownTurns.set(JSON.stringify(m.id), sid)
    // The hub sends a fork's first prompt for the client that asked for the fork.
    else if (m.method === "session/fork" && m.params?._meta?.then === "prompt") ownForks.add(JSON.stringify(m.id))
  }
  function answered(m: Rpc) {
    if (m.id === undefined || m.method) return
    const id = JSON.stringify(m.id)
    ownTurns.delete(id)
    if (ownForks.delete(id) && m.result?.sessionId) ownTurns.set(JSON.stringify("hub:task:" + m.result.sessionId), m.result.sessionId)
  }

  /** Cancels the turns this client started that still run, and waits a while for their answers. */
  function cancelTurns(wait = 3000): Promise<void> {
    const running = () => [...new Set(ownTurns.values())].map((sid) => client.views.get(sid)).filter((v) => v !== undefined && !v.over)
    const turns = running()
    if (!turns.length) return Promise.resolve()
    for (const v of turns) client.notify("session/cancel", { sessionId: v!.sid })
    return new Promise((resolve) => {
      const done = () => {
        clearTimeout(timer)
        listeners.delete(look)
        resolve()
      }
      const look = () => void (!running().length || over ? done() : 0)
      const timer = setTimeout(done, wait)
      listeners.add(look)
    })
  }

  async function leave(stop: boolean): Promise<Left | undefined> {
    // End only our own turns before asking the hub to stop. Another client's
    // turn is not ours to cancel.
    if (stop && !over && child?.exitCode === null) await cancelTurns()
    const kid = child
    if (!kid?.pid || kid.exitCode !== null || kid.signalCode) return undefined
    if (!stop) {
      // EOF without a bye leaves the agent running.
      kid.stdin?.end()
      return { pid: kid.pid, viewers: 0 }
    }
    return new Promise<Left | undefined>((resolve) => {
      const timer = setTimeout(() => done(undefined), 5000)
      const done = (l: Left | undefined) => {
        clearTimeout(timer)
        leaving = undefined
        kid.stdin?.end()
        resolve(l)
      }
      leaving = done
      kid.stdin?.write(JSON.stringify({ bye: true }) + "\n")
    })
  }

  client.want.newCwd = o.resume ? "" : o.cwd
  start(o.resume ?? "")

  return {
    client,
    draft: "",
    subscribe(fn) {
      listeners.add(fn)
      return () => listeners.delete(fn)
    },
    version: () => version,
    on(event, fn) {
      if (!events.has(event)) events.set(event, new Set())
      events.get(event)!.add(fn)
      for (let i = 0; i < unheard.length; ) {
        if (unheard[i]![0] !== event) i++
        else fn(unheard.splice(i, 1)[0]![1])
      }
      return () => void events.get(event)!.delete(fn)
    },
    session: () => client.sid || sid,
    over: () => over,
    started,
    stderr: () => stderr.trim(),
    pid: () => child?.pid,
    leave,
    abortStartup: () => leave(ownsAgent),
  }
}
