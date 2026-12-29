// A stand-in for `studio-agent share`: a hub whose log the test writes.
import { EventEmitter } from "node:events"
import { PassThrough } from "node:stream"
import type { spawn } from "node:child_process"

export type Fake = {
  spawn: typeof spawn
  /** How each agent was started. */
  runs: string[][]
  /** The lines the client wrote, parsed, of the agent now running. */
  got: any[]
  /** Writes a line of the hub's. */
  line(o: unknown): void
  /** A log entry from the agent, or (sent) one a client sent. */
  entry(msg: unknown, sent?: boolean): void
  /** Answers the client's request in the log that has this method. */
  answer(method: string, result: unknown, error?: unknown): void
  /** The hub's first lines for a session that is open, as a real hub writes them. */
  open(sid?: string, caps?: Record<string, unknown>): void
  exit(): void
}

export function fake(): Fake {
  let out = new PassThrough()
  let kid = new EventEmitter()
  let seq = 0
  const f: Fake = {
    runs: [],
    got: [],
    spawn: ((_cmd: string, args: string[]) => {
      f.runs.push(args)
      f.got = []
      seq = 0
      out = new PassThrough()
      const stdin = new PassThrough()
      let buf = ""
      const mine = f.got
      stdin.on("data", (d: Buffer) => {
        buf += d.toString()
        for (let i = buf.indexOf("\n"); i >= 0; i = buf.indexOf("\n")) {
          const o = JSON.parse(buf.slice(0, i))
          buf = buf.slice(i + 1)
          mine.push(o)
          // The hub logs what a client sends.
          if (o.send && mine === f.got) f.entry(o.send, true)
        }
      })
      kid = new EventEmitter()
      Object.assign(kid, { stdin, stdout: out, stderr: new PassThrough(), pid: 4242, exitCode: null })
      setImmediate(() => kid.emit("spawn"))
      return kid
    }) as unknown as typeof spawn,
    line: (o) => void out.write(JSON.stringify(o) + "\n"),
    entry: (msg, sent) => f.line({ seq: seq++, ...(sent ? { sent: true } : {}), msg }),
    answer(method, result, error) {
      const req = f.got.findLast((o) => o.send?.method === method)
      if (!req) throw new Error("the client sent no " + method)
      f.entry(error ? { jsonrpc: "2.0", id: req.send.id, error } : { jsonrpc: "2.0", id: req.send.id, result })
    },
    open(sid = "s1", caps = {}) {
      f.line({ hello: { hub: "h", upto: 3, does: 1 } })
      f.entry({ jsonrpc: "2.0", id: "hub:initialize", method: "initialize", params: {} }, true)
      f.entry({ jsonrpc: "2.0", id: "hub:load:" + sid, method: "session/load", params: { sessionId: sid, cwd: "/work/toy", _meta: { title: "T" } } }, true)
      f.entry({ jsonrpc: "2.0", id: "hub:initialize", result: { agentCapabilities: { _meta: { subs: "_studio-agent/subs", unsteer: true, context: true, compact: true, recap: true, undo: true, ...caps }, sessionCapabilities: { fork: {} } } } })
      f.entry({ jsonrpc: "2.0", id: "hub:load:" + sid, result: { configOptions: [{ id: "model", currentValue: "strong", options: [{ value: "strong", name: "strong: claude-opus-5-5" }, { value: "fast", name: "fast: claude-haiku-5-5" }] }, { id: "effort", currentValue: "high", options: [{ value: "high", name: "high" }, { value: "low", name: "low" }] }] } })
    },
    exit() {
      Object.assign(kid, { exitCode: 0 })
      out.end()
      kid.emit("close", 0)
    },
  }
  return f
}
