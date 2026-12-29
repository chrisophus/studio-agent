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
       studio-agent-tui version
  -C dir       the directory to work in (default ".")
  -resume id   the id of a session to continue, or the path of its directory
  -list        print the sessions (id, last change, title), newest first, and exit
  -tier tier   the tier that runs the loop (default: the config's)
  -yolo        run every command without asking, destructive ones too; for new sessions
  -agent path  the studio-agent binary (default: the one beside this program, else on PATH)
  -mcp json    an MCP server for the session, in the config file's mcp_servers shape; may be repeated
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
    if (!a.startsWith("-") || a === "-") {
      f.rest = argv.slice(i)
      break
    }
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
