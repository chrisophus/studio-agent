// Reports to the terminal, byte for byte as the Go client writes them
// (cmd/studio-agent-tui/status.go), so tools that watch the terminal keep
// working:
//   - OSC 7501, the Program Status Protocol (Herdr reads it): what the agent
//     is doing; working, blocked on a question, done, idle or in error.
//   - OSC 7577, the program resume protocol: how to start this program again
//     with -resume <sid> if the terminal is lost, when the terminal gave an
//     OSC7577_TOKEN.
// Terminals that speak neither ignore them. They are written straight to the
// terminal, beside the screen's own output, as the Go client does.
import { createHash } from "node:crypto"
import type { Link } from "./link.ts"

/** How to bring the program back: the command and its flags, without -resume. */
export type ResumeInfo = { token: string; argv: string[]; cwd: string; pid: number; now(): number }

export class StatusReporter {
  last = ""
  private sid = ""
  private write: (s: string) => void
  resume?: ResumeInfo
  constructor(write: (s: string) => void, resume?: ResumeInfo) {
    this.write = write
    this.resume = resume
  }

  /** Reports state ("idle", "working", "done", "blocked", "error", "clear") unless it is the last one reported. */
  set(state: string, kind = "") {
    const s = kind ? state + ":kind=" + kind : state
    if (s === this.last) return
    this.last = s
    this.write("\x1b]7501;state=" + state + ":app=studio-agent" + (kind ? ":kind=" + kind : "") + "\x1b\\")
  }

  /** The state last reported, without its kind. */
  lastState() {
    const i = this.last.indexOf(":")
    return i < 0 ? this.last : this.last.slice(0, i)
  }

  /** Announces the command that continues sid; "" withdraws it. Nothing if sid is the one announced. */
  announce(sid: string) {
    const c = this.resume
    if (!c || sid === this.sid) return
    this.sid = sid
    const enc = (s: string) => Buffer.from(s).toString("base64")
    let body = `pid=${c.pid}:time=${Math.floor(c.now() / 1000)}:`
    if (!sid) body += "clear=1"
    else {
      body += "argv=" + [...c.argv, "-resume", sid].map(enc).join(",")
      if (c.cwd) body += ":cwd=" + enc(c.cwd)
    }
    const mac = createHash("sha256").update(body + ":" + c.token).digest("hex")
    this.write("\x1b]7577;" + body + ":mac=" + mac + "\x1b\\")
  }

  /** Takes back what was reported, once the program has ended. */
  leave() {
    this.set("clear")
    this.announce("")
  }
}

/**
 * The reporter for this program: none when STUDIO_AGENT_STATUS=0 or stdout
 * is not a terminal. With OSC7577_TOKEN set it also announces how to resume:
 * self is how this program is started (the runtime, its flags and the script,
 * or the packed file alone), flags its flags without -resume.
 */
export function newReporter(o: { self: string[]; flags: string[]; cwd: string; env?: NodeJS.ProcessEnv; out?: NodeJS.WriteStream }): StatusReporter | undefined {
  const env = o.env ?? process.env
  const out = o.out ?? process.stdout
  if (env.STUDIO_AGENT_STATUS === "0" || !out.isTTY) return undefined
  const token = env.OSC7577_TOKEN ?? ""
  const resume = token ? { token, argv: [...o.self, ...o.flags], cwd: o.cwd, pid: process.pid, now: Date.now } : undefined
  return new StatusReporter((s) => void out.write(s), resume)
}

/**
 * What the agent is doing now, for the report. After work or a question it is
 * "done" (the terminal makes that "idle" once the user has looked), or
 * "error" if the turn failed or the agent ended.
 */
export function stateOf(link: Link, failed: boolean, last: string): [string, string] {
  const c = link.client
  if ([...c.views.values()].some((v) => v.waits)) return ["blocked", "permission"]
  const v = c.cur ?? (c.sid ? c.main : undefined)
  const main = c.sid ? c.main : undefined
  if (!link.over() && (v?.busy || main?.busy || v?.phase)) return ["working", ""]
  if (failed || link.over()) return ["error", ""]
  if (last === "working" || last === "blocked" || last === "done") return ["done", ""]
  if (last === "error") return ["error", ""]
  return ["idle", ""]
}

/**
 * Reports what the link shows, each time it changes. A turn failed when it
 * ended with an error note in its conversation; the next turn clears that.
 * Returns a function that stops watching.
 */
export function watch(link: Link, r: StatusReporter): () => void {
  let failed = false
  let wasBusy = false
  const check = () => {
    const c = link.client
    const v = c.sid ? c.main : undefined
    const busy = !!v?.busy
    if (busy) failed = false
    else if (wasBusy && v) {
      const e = v.list.at(-1)
      failed = e?.kind === "note" && e.error
    }
    wasBusy = busy
    const [state, kind] = stateOf(link, failed, r.lastState())
    r.set(state, kind)
    if (c.isOpen && c.sid) r.announce(c.sid)
  }
  check()
  return link.subscribe(check)
}
