#!/usr/bin/env -S node --experimental-ffi --disable-warning=ExperimentalWarning
import { existsSync, readFileSync, statSync, watch } from "node:fs"
import { dirname, join, resolve } from "node:path"
import { format } from "node:util"
import { createCliRenderer } from "@opentui/core"
import { createRoot } from "@opentui/react"
import { Component, createElement, type ComponentType, type ReactNode } from "react"
import { connect } from "./link.ts"
import { errText } from "./core.ts"
import { flagNotes, parseFlags, resumeFlags, sessionId, usage, type Flags } from "./flags.ts"
import { acpMCP, mcpFlags, mcpJSON, type MCPServer } from "./mcp.ts"
import { listSessions } from "./list.ts"
import { agentLog, exitLine } from "./agentlog.ts"
import { newReporter, watch as watchStatus } from "./status.ts"
import type { AppProps } from "./ui/App.tsx"

// A packed build (scripts/pack.sh) has the UI compiled in: it needs no loader,
// and cannot reload.
declare const PACKED: boolean | undefined
// The version is put in by the packer; from source it is package.json's.
declare const VERSION: string | undefined
const packed = typeof PACKED !== "undefined"
if (typeof PACKED === "undefined") await import("./loader.ts")
const appVersion = typeof VERSION !== "undefined" ? VERSION : (JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf8")).version as string)

const say = console.log.bind(console)
const sayError = console.error.bind(console)
const fail = (why: string): never => {
  sayError("studio-agent-tui: " + why)
  process.exit(1)
}

const argv = process.argv.slice(2)
// Before the flags, as in the Go client: `version [-json]`.
if (argv[0] === "version") {
  const use = "usage: studio-agent-tui version [-json]"
  let json = false
  for (const a of argv.slice(1)) {
    const name = a.replace(/^--?/, "")
    if (a === "--") continue
    if (name === "h" || name === "help") {
      say(use)
      process.exit(0)
    }
    if (name === "json" || name === "json=true") json = true
    else if (name === "json=false") json = false
    else fail(a.startsWith("-") ? `flag provided but not defined: -${name}\n${use}` : use)
  }
  const engine = process.versions.bun ? "bun " + process.versions.bun : "node " + process.version
  say(json ? JSON.stringify({ version: appVersion, runtime: "typescript", engine }) : `studio-agent-tui ${appVersion} (typescript)`)
  process.exit(0)
}
let flags: Flags
let servers: MCPServer[]
try {
  flags = parseFlags(argv)
  servers = mcpFlags(flags.mcp)
} catch (e) {
  sayError(errText(e) + "\n" + usage)
  process.exit(2)
}
if (flags.help) {
  say(usage)
  process.exit(0)
}

/** The agent: the one named, the one beside this program, or the one on PATH. */
function findAgent(): string {
  if (flags.agent) return flags.agent
  const beside = join(dirname(process.execPath), "studio-agent")
  if (packed && existsSync(beside) && statSync(beside).isFile()) return beside
  return "studio-agent"
}

const cwd = resolve(flags.cwd)
if (flags.list) {
  // Its own agent, whose stderr is not kept: the last run's log stays.
  const log = agentLog({ file: false })
  try {
    for (const line of await listSessions({ agent: findAgent(), args: flags.rest, cwd, spawn: log.spawn, detail: log.detail })) say(line)
  } catch (e) {
    fail(errText(e))
  }
  process.exit(0)
}

const log = agentLog({ file: true })
const link = connect({
  agent: findAgent(),
  args: flags.rest,
  cwd,
  resume: flags.resume ? sessionId(flags.resume) : undefined,
  newMeta: { ...(flags.tier ? { tier: flags.tier } : {}), confirm: flags.yolo ? "off" : "destructive", mode: "interactive" },
  mcpServers: acpMCP(servers),
  version: appVersion,
  spawn: log.spawn,
})
// What libraries print (React logs a component's error) would paint over the
// screen: it is kept, and shown when the program fails.
const logged: string[] = []
for (const k of ["log", "info", "warn", "error", "debug"] as const)
  console[k] = (...a: unknown[]) => {
    logged.push(format(...a))
    if (logged.length > 50) logged.shift()
  }

let renderer: Awaited<ReturnType<typeof createCliRenderer>> | undefined
let root: ReturnType<typeof createRoot> | undefined
let reporter: ReturnType<typeof newReporter> | undefined
let unwatch: (() => void) | undefined
let creating: ReturnType<typeof createCliRenderer> | undefined
let booted = false
let done = false
async function quit(stop: boolean, why?: string) {
  if (done) return
  done = true
  await creating?.catch(() => {})
  try { root?.unmount() } catch (e) { console.error(e) }
  try { renderer?.destroy() } catch (e) { console.error(e) }
  await renderer?.closed.catch(() => {}) // what is printed before it has left full-screen mode is lost
  // However it ended: else the terminal goes on showing the agent, idle, in what is a plain shell.
  unwatch?.()
  reporter?.leave()
  const sid = link.session()
  const died = !!link.over()
  const left = booted ? await link.leave(stop) : await link.abortStartup()
  const more = died || why ? await log.detail(died) : ""
  // On startup failure the PID may be a bridge, not the agent running sid.
  const line = !booted && sid ? `session: ${sid} (continue with -resume ${sid})` : exitLine(sid, left, { kept: !stop, died })
  if (line) sayError(line)
  if (more) sayError(more)
  log.close()
  if (why !== undefined) sayError([...logged, "studio-agent-tui: " + why, ...(log.path && link.pid() ? ["agent log: " + log.path] : [])].join("\n"))
  process.exit(why === undefined ? 0 : 1)
}
for (const s of ["SIGTERM", "SIGHUP", "SIGINT", "SIGQUIT"] as const) process.on(s, () => void quit(false))
// Writing to an agent that has gone must not end the program: its end is told on the screen.
process.on("SIGPIPE", () => {})

/** Keeps the program alive when a component throws, as it may after an edit. */
class Boundary extends Component<{ children: ReactNode }, { error?: unknown }> {
  override state: { error?: unknown } = {}
  static getDerivedStateFromError = (error: unknown) => ({ error })
  override render() {
    return this.state.error
      ? createElement("text", { fg: "#e06c75", content: "The UI failed: " + errText(this.state.error) + (flags.hot ? "\n\nFix it and save; the session goes on." : "\n\nPress ctrl+q to quit.") } as object)
      : this.props.children
  }
}
type AppModule = { App: ComponentType<AppProps> }
let version = 0
async function draw() {
  const v = ++version
  try {
    const { App } = (packed ? await import("./ui/App.tsx") : await import(`./ui/App.tsx?v=${v}`)) as AppModule
    if (v !== version || done) return
    root?.render(createElement(Boundary, { key: v, children: createElement(App, { link, quit: (stop: boolean) => void quit(stop) }) }))
  } catch (e) {
    if (v === 1) return await quit(true, "the UI did not load: " + errText(e))
    link.client.cur?.note("not reloaded: " + errText(e), true)
  }
}
async function startScreen() {
  // Before the agent answers: the session it opens first is noted too.
  flagNotes(link, flags, cwd)
  // Only take the screen for an agent that started.
  const failed = await link.started
  if (failed) return await quit(true, `studio-agent was not found: ${failed} (install it, or name it with -agent)`)
  // An agent that ends at once (a flag it does not know, a broken config) is
  // told here, with what it wrote, and not on a screen that then goes away.
  await new Promise<void>((resolve) => {
    const ready = () => link.client.connected || !!link.over()
    if (ready()) return resolve()
    const done = () => {
      clearTimeout(timer)
      stop()
      resolve()
    }
    const timer = setTimeout(done, 2000)
    const stop = link.subscribe(() => void (ready() && done()))
  })
  if (link.over()) return await quit(true, link.over())

  if (done) return
  creating = createCliRenderer({
    exitOnCtrlC: false,
    useKittyKeyboard: {},
    consoleMode: "disabled",
    // The renderer would leave the screen on these and let the program run on
    // unseen: leaving is this program's to do, below.
    exitSignals: [],
  }).then((r) => (renderer = r))
  await creating
  if (done || !renderer) return
  // The terminal is told what the agent does, and how to resume the session.
  // self is how this program is started again: the packed file, or the runtime
  // with its flags and this script.
  const self = packed ? [process.execPath] : [process.execPath, ...process.execArgv, resolve(process.argv[1] ?? "")]
  reporter = newReporter({ self, flags: resumeFlags(flags, cwd, servers.map(mcpJSON)), cwd })
  unwatch = reporter && watchStatus(link, reporter)
  // Light or dark, when the terminal says: the screen reads it as it starts
  // (ui/theme.ts). It is asked once and not waited on for long.
  await renderer.waitForThemeMode(250)
  if (done) return
  root = createRoot(renderer)
  renderer.keyInput.on("keypress", (k) => {
    if (k.ctrl && k.name === "q") void quit(false) // works when the UI does not
  })

  await draw()
  if (done) return
  booted = true
  if (flags.hot && !packed) {
    let timer: NodeJS.Timeout | undefined
    for (const dir of ["./ui", "."])
      watch(new URL(dir, import.meta.url), () => {
        clearTimeout(timer)
        timer = setTimeout(draw, 80)
      })
  }
}
try {
  await startScreen()
} catch (e) {
  await quit(true, errText(e))
}
