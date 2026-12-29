// The -mcp flag: MCP servers for the sessions this program starts, as JSON in
// the shape of the config file's mcp_servers (one server, or a list). The
// checks and the error texts are the Go client's (cmd/studio-agent-tui/mcp.go),
// so a mistake is told here and not by the agent later.

type NameValue = { name: string; value: string }

/** One server, as the config file gives it. */
export type MCPServer = {
  name: string
  type?: string
  command?: string
  args?: string[]
  env?: NameValue[]
  url?: string
  headers?: NameValue[]
}

/** "stdio", "http", or the type given ("sse"), which the agent does not speak. */
export const transport = (s: MCPServer) => s.type || (s.url ? "http" : "stdio")

/** Reads one -mcp value and checks what the agent would. */
export function parseMCP(v: string): MCPServer[] {
  v = v.trim()
  let servers: MCPServer[]
  try {
    const got: unknown = JSON.parse(v)
    const list = v.startsWith("[") ? got : [got]
    if (!Array.isArray(list)) throw new Error("not a list")
    servers = list.map(server)
  } catch (e) {
    throw new Error("not an MCP server in the config file's shape (a JSON object or list): " + (e instanceof Error ? e.message : String(e)))
  }
  for (const s of servers) {
    if (!s.name || /[ \t\r\n]/.test(s.name)) throw new Error("an MCP server needs a name without spaces")
    const t = transport(s)
    if (t === "stdio") {
      if (!s.command) throw new Error(`MCP server ${s.name}: stdio needs a command`)
    } else if (t === "http") {
      if (!s.url) throw new Error(`MCP server ${s.name}: http needs a url`)
    } else throw new Error(`MCP server ${s.name}: type ${JSON.stringify(t)} is not supported (stdio or http)`)
  }
  return servers
}

// Takes the fields Go's json.Unmarshal would, with their types checked: a
// wrong type is an error there too.
function server(o: unknown): MCPServer {
  if (o === null) return { name: "" }
  if (typeof o !== "object" || Array.isArray(o)) throw new Error("not an object")
  const r = o as Record<string, unknown>
  const str = (k: string) => {
    const x = r[k]
    if (x === undefined || x === null) return undefined
    if (typeof x !== "string") throw new Error(`${k} is not a string`)
    return x
  }
  const strs = (k: string) => {
    const x = r[k]
    if (x === undefined || x === null) return undefined
    if (!Array.isArray(x) || x.some((a) => typeof a !== "string")) throw new Error(`${k} is not a list of strings`)
    return x as string[]
  }
  const pairs = (k: string) => {
    const x = r[k]
    if (x === undefined || x === null) return undefined
    if (!Array.isArray(x)) throw new Error(`${k} is not a list`)
    return x.map((p): NameValue => {
      if (typeof p !== "object" || p === null) throw new Error(`${k} holds a value that is not an object`)
      const { name = "", value = "" } = p as Record<string, unknown>
      if (typeof name !== "string" || typeof value !== "string") throw new Error(`${k}: name and value are strings`)
      return { name, value }
    })
  }
  const s: MCPServer = { name: str("name") ?? "" }
  const set = <K extends keyof MCPServer>(k: K, v: MCPServer[K] | undefined) => {
    if (v !== undefined && v !== "" && !(Array.isArray(v) && v.length === 0)) s[k] = v
  }
  set("type", str("type"))
  set("command", str("command"))
  set("args", strs("args"))
  set("env", pairs("env"))
  set("url", str("url"))
  set("headers", pairs("headers"))
  return s
}

/**
 * Joins servers given before with later ones: a later server replaces an
 * earlier one of the same name, in its place, and the rest follow. Within one
 * list the first of a name is kept (config.MergeMCP).
 */
export function mergeMCP(base: MCPServer[], later: MCPServer[]): MCPServer[] {
  const out: MCPServer[] = []
  const at = new Map<string, number>()
  for (const s of base) if (!at.has(s.name)) at.set(s.name, out.push(s) - 1)
  const seen = new Set<string>()
  for (const s of later) {
    if (seen.has(s.name)) continue
    seen.add(s.name)
    const i = at.get(s.name)
    if (i !== undefined) out[i] = s
    else at.set(s.name, out.push(s) - 1)
  }
  return out
}

/** Every -mcp value, read and merged; throws the first one's error. */
export function mcpFlags(values: string[]): MCPServer[] {
  let servers: MCPServer[] = []
  for (const v of values) {
    try {
      servers = mergeMCP(servers, parseMCP(v))
    } catch (e) {
      throw new Error(`invalid value ${JSON.stringify(v)} for flag -mcp: ${(e as Error).message}`)
    }
  }
  return servers
}

/** The servers as session/new, session/load and session/fork carry them. */
export function acpMCP(servers: MCPServer[]): unknown[] {
  return servers.map((s) =>
    transport(s) === "http"
      ? { type: "http", name: s.name, url: s.url ?? "", headers: (s.headers ?? []).map(({ name, value }) => ({ name, value })) }
      : { name: s.name, command: s.command ?? "", args: s.args ?? [], env: (s.env ?? []).map(({ name, value }) => ({ name, value })) },
  )
}

/** A server as one -mcp value, in Go's field order, for the resume command. */
export const mcpJSON = (s: MCPServer) =>
  JSON.stringify({ name: s.name, type: s.type, command: s.command, args: s.args, env: s.env, url: s.url, headers: s.headers })
