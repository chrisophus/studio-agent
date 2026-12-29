import { resolve } from "node:path"
import type { Link } from "./link.ts"

// The command line, as the Go client took it: -C dir, -resume id, and so on,
// with one dash or two; what follows -- is for the agent.
export type Flags = {
  cwd: string
  cwdSet: boolean
  resume: string
  list: boolean
  tier: string
  yolo: boolean
  agent: string
  mcp: string[]
  hot: boolean
  help: boolean
  rest: string[]
}

export const usage = `usage: studio-agent-tui [-C dir] [-resume id] [-tier tier] [-yolo] [-mcp json] [-agent path] [-- studio-agent acp flags, such as --sandbox]
       studio-agent-tui -list
       studio-agent-tui version [-json]
  -C dir       the directory to work in (default ".")
  -resume id   the id of a session to continue, or the path of its directory
  -list        print the sessions (id, last change, title), newest first, and exit
  -tier tier   the tier that runs the loop (default: the config's)
  -yolo        run every command without asking, destructive ones too; for new sessions, which keep it when resumed (not with -resume)
  -agent path  the studio-agent binary (default: the one beside this program, else on PATH)
  -mcp json    an MCP server for the session, as JSON in the config file's mcp_servers shape (an object or a list); may be repeated, and wins over the config's of the same name
  -hot         load the UI's code again when a file of it changes (from source only)`

const takesValue = new Set(["C", "resume", "tier", "agent", "mcp"])
const names: Record<string, keyof Flags> = { C: "cwd", resume: "resume", r: "resume", list: "list", tier: "tier", yolo: "yolo", agent: "agent", mcp: "mcp", hot: "hot", help: "help", h: "help" }

export function parseFlags(argv: string[]): Flags {
  const f: Flags = { cwd: ".", cwdSet: false, resume: "", list: false, tier: "", yolo: false, agent: "", mcp: [], hot: false, help: false, rest: [] }
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i]!
    if (a === "--") {
      f.rest = argv.slice(i + 1)
      break
    }
    // The agent would read a bare word as the session to open; its flags come after --.
    if (!a.startsWith("-") || a === "-") throw new Error(`unexpected argument ${JSON.stringify(a)}: the agent's flags go after --`)
    let name = a.replace(/^--?/, "")
    let value: string | undefined
    const eq = name.indexOf("=")
    if (eq >= 0) [name, value] = [name.slice(0, eq), name.slice(eq + 1)]
    const key = names[name === "r" ? "resume" : name]
    if (!key) throw new Error(`flag provided but not defined: -${name}`)
    const wants = takesValue.has(name === "r" ? "resume" : name)
    if (wants && value === undefined) {
      value = argv[++i]
      if (value === undefined) throw new Error(`flag needs an argument: -${name}`)
    }
    if (key === "mcp") f.mcp.push(value!)
    else if (wants) (f[key] as string) = value!
    else (f[key] as boolean) = value === undefined ? true : value !== "false"
    if (key === "cwd") f.cwdSet = true
  }
  if (f.yolo && f.resume) throw new Error("-yolo is for new sessions: a resumed session keeps the setting it started with")
  return f
}

/** The session a -resume value names: an id, or the path of its directory. */
export const sessionId = (arg: string) => arg.replace(/[/\\]+$/, "").split(/[/\\]/).pop() ?? arg

/**
 * The flags that start this program again on the same session, without
 * -resume: -yolo is left out, as the session keeps it.
 */
export function resumeFlags(f: Flags, cwd: string, mcp: string[]): string[] {
  const out = ["-C", cwd]
  if (f.tier) out.push("-tier", f.tier)
  for (const m of mcp) out.push("-mcp", m)
  if (f.agent) out.push("-agent", f.agent)
  if (f.rest.length) out.push("--", ...f.rest)
  return out
}

/** What -yolo says in each session this program starts. */
export const yoloNote = "-yolo: every command runs without asking, destructive ones too; the session keeps this when it is resumed"

/**
 * Says in the conversation, once it is open, that a -C was not taken (a
 * resumed session keeps its own directory), and in each session this program
 * starts with -yolo, that nothing is asked.
 */
export function flagNotes(link: Link, f: Flags, cwd: string) {
  const c = link.client
  let newAsked = false
  if (f.yolo) {
    const start = c.newSession.bind(c)
    c.newSession = (dir: string) => {
      newAsked = true
      start(dir)
    }
  }
  let cwdTold = !f.resume || !f.cwdSet
  let noted = ""
  return link.subscribe(() => {
    if (!c.isOpen || !c.sid || c.sid === noted) return
    noted = c.sid
    let added = false
    if (!cwdTold && c.cwd && resolve(c.cwd) !== cwd) {
      c.main.note(`-C ${cwd} is ignored: the session keeps its own directory, ${c.cwd}`)
      added = true
    }
    cwdTold = true
    if (newAsked) {
      newAsked = false
      c.main.note(yoloNote)
      added = true
    }
    if (added) c.hooks.changed() // the screen may have drawn this change already
  })
}
