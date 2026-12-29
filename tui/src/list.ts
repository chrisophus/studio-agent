// -list: the sessions, newest first, from an agent of this program's own
// (`studio-agent acp`, plain ACP over its stdin and stdout); no session is
// opened and no shared agent is joined.
import { spawn as nodeSpawn } from "node:child_process"
import { createInterface } from "node:readline"
import { clean } from "./text.ts"

type Session = { sessionId: string; updatedAt?: string | null; title?: string | null; _meta?: { agent?: { pid?: number } } | null }

/** One line per session: id, last change, title, and the pid of an agent that holds it. */
export function sessionLines(sessions: Session[]): string[] {
  return sessions.map((s) => {
    let title = clean(s.title ?? "").split("\n")[0] ?? "" // a title is the model's text
    const pid = s._meta?.agent?.pid
    if (typeof pid === "number" && pid > 0) title += ` (running, pid ${pid})`
    return `${s.sessionId}  ${s.updatedAt ?? "-"}  ${title}`
  })
}

/**
 * Asks the agent for its sessions and returns the lines to print. Rejects
 * with the agent's error, or with why it ended, and the end of its stderr.
 */
export async function listSessions(o: { agent: string; args: string[]; cwd: string; spawn?: typeof nodeSpawn; detail?: (gone: boolean) => Promise<string> }): Promise<string[]> {
  const kid = (o.spawn ?? nodeSpawn)(o.agent, ["acp", ...o.args], { cwd: o.cwd, stdio: ["pipe", "pipe", "pipe"] })
  kid.stdin!.on("error", () => {})
  if (!o.spawn) kid.stderr!.resume()
  const exited = new Promise<void>((resolve) => {
    kid.on("close", () => resolve())
    kid.on("error", () => resolve())
  })
  let seq = 0
  const waiting = new Map<number, { resolve(v: any): void; reject(e: Error): void }>()
  let gone: Error | undefined
  const fail = (e: Error) => {
    gone ??= e
    for (const w of waiting.values()) w.reject(e)
    waiting.clear()
  }
  kid.on("error", (e) => fail(e))
  kid.on("close", () => fail(new Error("the agent ended before it answered")))
  const write = (m: unknown) => {
    if (kid.stdin?.writable) kid.stdin.write(JSON.stringify(m) + "\n")
  }
  createInterface({ input: kid.stdout! }).on("line", (line) => {
    let m: any
    try {
      m = JSON.parse(line)
    } catch {
      return
    }
    if (m.method !== undefined) {
      // A question from the agent: this client takes none.
      if (m.id !== undefined) write({ jsonrpc: "2.0", id: m.id, error: { code: -32601, message: m.method + " is not supported by this client" } })
      return
    }
    const w = waiting.get(m.id)
    if (!w) return
    waiting.delete(m.id)
    if (m.error) w.reject(new Error(m.error.message ?? JSON.stringify(m.error)))
    else w.resolve(m.result ?? {})
  })
  const call = (method: string, params: unknown) =>
    new Promise<any>((resolve, reject) => {
      if (gone) return reject(gone)
      const id = ++seq
      waiting.set(id, { resolve, reject })
      write({ jsonrpc: "2.0", id, method, params })
    })
  try {
    await call("initialize", { protocolVersion: 1, clientInfo: { name: "studio-agent-tui", version: "dev" }, clientCapabilities: {} })
    const r = await call("session/list", {})
    return sessionLines(r.sessions ?? [])
  } catch (e) {
    const why = (e as Error).message
    if ((e as NodeJS.ErrnoException).code === "ENOENT") throw new Error(`studio-agent was not found: ${why} (install it, or name it with -agent)`)
    const more = o.detail ? await o.detail(true) : ""
    throw new Error(more ? why + "\n" + more : why)
  } finally {
    kid.stdin?.end()
    // It ends when its input does; one that does not is not waited for long.
    const timer = setTimeout(() => kid.kill(), 5000)
    await exited
    clearTimeout(timer)
  }
}
