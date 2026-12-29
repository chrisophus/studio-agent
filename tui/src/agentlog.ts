// What the agent wrote to stderr, and what is printed when the program ends.
// The last run's stderr is kept in a file, as the Go client keeps it, so a
// failure that leaves nothing on screen can still be read afterwards.
import { spawn as realSpawn, type ChildProcess } from "node:child_process"
import { closeSync, mkdirSync, openSync, statSync, writeSync } from "node:fs"
import { homedir } from "node:os"
import { join } from "node:path"
import type { Left } from "./link.ts"

/** The folder Go's os.UserConfigDir names; "" when it is not known. */
export function configDir(env = process.env, platform = process.platform): string {
  const home = env.HOME || homedir()
  if (platform === "darwin") return home ? join(home, "Library", "Application Support") : ""
  if (platform === "win32") return env.AppData ?? ""
  if (env.XDG_CONFIG_HOME?.startsWith("/")) return env.XDG_CONFIG_HOME
  return home ? join(home, ".config") : ""
}

/** Where the last run's agent stderr is kept; "" if unknown. */
export function agentLogPath(env = process.env): string {
  const d = configDir(env)
  return d ? join(d, "studio-agent", "tui-agent.log") : ""
}

/** The agent's state folder (agent.Home). */
export function agentHome(env = process.env): string {
  if (env.STUDIO_AGENT_HOME) return env.STUDIO_AGENT_HOME
  if (env.XDG_STATE_HOME) return join(env.XDG_STATE_HOME, "studio-agent")
  return join(env.HOME || homedir(), ".local", "state", "studio-agent")
}

const keep = 8192

/** The end of one agent's stderr: the last 8192 bytes, and whether more came before. */
export class Tail {
  private b = Buffer.alloc(0)
  dropped = false
  write(d: Buffer) {
    this.b = Buffer.concat([this.b, d])
    if (this.b.length > keep) {
      this.b = this.b.subarray(this.b.length - keep)
      this.dropped = true
    }
  }
  /** The kept end, without a first line that may be cut in the middle. */
  text(): string {
    const s = this.b.toString()
    if (!this.dropped) return s
    const i = s.indexOf("\n")
    return i >= 0 ? s.slice(i + 1) : s
  }
}

/** The last n lines of text, with the log file named if lines were cut. */
export function stderrTail(text: string, logPath: string, n = 8): string {
  text = text.trim()
  if (!text) return ""
  const lines = text.split("\n")
  if (lines.length <= n) return text
  return lines.slice(-n).join("\n") + (logPath ? "\n(cut; the whole of it is in " + logPath + ")" : "")
}

/**
 * Keeps the stderr of the agents this program starts: in the log file
 * (emptied once per run, not by -list) and, for the one started last, its
 * end. spawn goes to connect() in place of node's.
 */
export function agentLog(o: { file: boolean; env?: NodeJS.ProcessEnv }) {
  const path = o.file ? agentLogPath(o.env) : ""
  let fd: number | undefined
  if (path) {
    try {
      mkdirSync(join(path, ".."), { recursive: true, mode: 0o755 })
      fd = openSync(path, "w", 0o644)
    } catch {
      fd = undefined
    }
  }
  let tail = new Tail()
  let ended: Promise<void> = Promise.resolve()
  let pid: number | undefined
  const spawn = ((cmd: string, args: string[], opts: object) => {
    const kid: ChildProcess = realSpawn(cmd, args, opts)
    const mine = (tail = new Tail())
    pid = kid.pid
    ended = new Promise((resolve) => {
      kid.stderr?.on("end", resolve)
      kid.stderr?.on("close", resolve)
      kid.on("error", () => resolve())
    })
    kid.stderr?.on("data", (d: Buffer) => {
      mine.write(d)
      if (fd !== undefined) {
        try {
          writeSync(fd, d)
        } catch {
          /* a full disk does not stop the program */
        }
      }
    })
    return kid
  }) as unknown as typeof realSpawn
  return {
    path: fd === undefined ? "" : path,
    spawn,
    /**
     * The last lines of the last agent's stderr, to put after an error; ""
     * if it wrote nothing. With gone the rest of it is waited for, briefly, as
     * it may still be in flight, and the agent's own log is named if it has
     * one: what it wrote after it moved there is not in these lines.
     */
    async detail(gone: boolean): Promise<string> {
      await Promise.race([gone ? ended : new Promise(() => {}), new Promise((r) => setTimeout(r, gone ? 2000 : 300))])
      const logPath = fd === undefined ? "" : path
      let out = stderrTail(tail.text(), logPath)
      if (tail.dropped && out && !out.includes("(cut;") && logPath) out += "\n(cut; the whole of it is in " + logPath + ")"
      if (gone && pid) {
        const own = join(agentHome(o.env), "agents", pid + ".log")
        try {
          if (statSync(own).size > 0) out += (out ? "\n" : "") + "(the agent's own log: " + own + ")"
        } catch {
          /* it has none */
        }
      }
      return out
    },
    close() {
      if (fd !== undefined) closeSync(fd)
      fd = undefined
    },
  }
}

/**
 * The line that says what became of the session, as the Go client prints it:
 * kept says this client asked for the agent to be kept running; left is what
 * the hub said when it left; died, that the agent had already ended.
 */
export function exitLine(sid: string, left: Left | undefined, o: { kept: boolean; died: boolean }): string {
  if (!sid) return ""
  const stopIt = "`studio-agent stop " + sid + "`"
  if (!left || left.stopped || o.died) return `session: ${sid} (continue with -resume ${sid})`
  if (o.kept) return `session: ${sid}, still running (pid ${left.pid}): -resume ${sid} joins it, ${stopIt} ends it`
  if (left.running) return `session: ${sid}, the agent (pid ${left.pid}) finishes what still runs and then ends: -resume ${sid} joins it until then, ${stopIt} ends it now`
  return `session: ${sid}, still running for ${left.viewers} other client(s) (pid ${left.pid}), which keeps it: -resume ${sid} joins it, ${stopIt} ends it`
}
