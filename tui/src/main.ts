#!/usr/bin/env -S node --experimental-ffi --disable-warning=ExperimentalWarning
import { existsSync, statSync, watch } from "node:fs"
import { dirname, join, resolve } from "node:path"
import { format } from "node:util"
import { createCliRenderer } from "@opentui/core"
import { createRoot } from "@opentui/react"
import { Component, createElement, type ComponentType, type ReactNode } from "react"
import { connect } from "./link.ts"
import { errText } from "./core.ts"
import { parseFlags, sessionId, usage, type Flags } from "./flags.ts"
import type { AppProps } from "./ui/App.tsx"

// A packed build (scripts/pack.sh) has the UI compiled in: it needs no loader,
// and cannot reload.
declare const PACKED: boolean | undefined
const packed = typeof PACKED !== "undefined"
if (typeof PACKED === "undefined") await import("./loader.ts")

const say = console.log.bind(console)
const sayError = console.error.bind(console)
const fail = (why: string): never => {
  sayError("studio-agent-tui: " + why)
  process.exit(1)
}

const argv = process.argv.slice(2)
if (argv[0] === "version") {
  say("studio-agent-tui (typescript) dev")
  process.exit(0)
}
let flags: Flags
try {
  flags = parseFlags(argv)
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
const link = connect({
  agent: findAgent(),
  args: flags.rest,
  cwd,
  resume: flags.resume ? sessionId(flags.resume) : undefined,
  newMeta: { ...(flags.tier ? { tier: flags.tier } : {}), confirm: flags.yolo ? "off" : "destructive", mode: "interactive" },
})
// Only take the screen for an agent that started.
const failed = await link.started
if (failed) fail(`studio-agent was not found: ${failed} (install it, or name it with -agent)`)

// What libraries print (React logs a component's error) would paint over the
// screen: it is kept, and shown when the program fails.
const logged: string[] = []
for (const k of ["log", "info", "warn", "error", "debug"] as const)
  console[k] = (...a: unknown[]) => {
    logged.push(format(...a))
    if (logged.length > 50) logged.shift()
  }

const renderer = await createCliRenderer({ exitOnCtrlC: false, useKittyKeyboard: {}, consoleMode: "disabled" })
const root = createRoot(renderer)
let done = false
async function quit(stop: boolean, why = "") {
  if (done) return
  done = true
  root.unmount()
  renderer.destroy()
  await renderer.closed.catch(() => {}) // what is printed before it has left full-screen mode is lost
  const sid = link.session()
  const died = link.over()
  const left = await link.leave(stop)
  if (why) sayError([...logged, why].join("\n"))
  if (died && link.stderr()) sayError(link.stderr())
  if (sid) {
    const stopIt = "`studio-agent stop " + sid + "`"
    if (!left || left.stopped || died) sayError(`session: ${sid} (continue with -resume ${sid})`)
    else if (!stop) sayError(`session: ${sid}, still running (pid ${left.pid}): -resume ${sid} joins it, ${stopIt} ends it`)
    else if (left.running) sayError(`session: ${sid}, the agent (pid ${left.pid}) finishes what still runs and then ends: -resume ${sid} joins it until then, ${stopIt} ends it now`)
    else sayError(`session: ${sid}, still running for ${left.viewers} other client(s) (pid ${left.pid}), which keeps it: -resume ${sid} joins it, ${stopIt} ends it`)
  }
  process.exit(why ? 1 : 0)
}
for (const s of ["SIGTERM", "SIGHUP"] as const) process.on(s, () => void quit(false))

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
renderer.keyInput.on("keypress", (k) => {
  if (k.ctrl && k.name === "q") void quit(false) // works when the UI does not
})

type AppModule = { App: ComponentType<AppProps> }
let version = 0
async function draw() {
  const v = ++version
  try {
    const { App } = (packed ? await import("./ui/App.tsx") : await import(`./ui/App.tsx?v=${v}`)) as AppModule
    if (v !== version || done) return
    root.render(createElement(Boundary, { key: v, children: createElement(App, { link, quit: (stop: boolean) => void quit(stop) }) }))
  } catch (e) {
    if (v === 1) return void quit(false, "the UI did not load: " + errText(e))
    link.client.cur?.note("not reloaded: " + errText(e), true)
  }
}
await draw()
if (flags.hot && !packed) {
  let timer: NodeJS.Timeout | undefined
  for (const dir of ["./ui", "."])
    watch(new URL(dir, import.meta.url), () => {
      clearTimeout(timer)
      timer = setTimeout(draw, 80)
    })
}
