// The Go hub's JSON-lines envelope (internal/share/protocol.go). ACP payloads
// still belong to the shared client; only the fields the link reads are here.
export type Departure = { stopped: boolean; viewers: number; running?: boolean }
export type Rpc = {
  id?: unknown
  method?: string
  params?: { sessionId?: string; _meta?: { then?: string } }
  result?: { sessionId?: string }
}
type Reply = { result?: unknown; error?: { message: string; data?: unknown } }
type State = Parameters<import("./core.ts").Client["state"]>[0]
type HubLine =
  | { hello: { upto: number; does?: number; socket?: string } }
  | { answer: string; error?: string; msg?: Reply }
  | { state: State }
  | { left: Departure }
  | { closed?: boolean; gone?: boolean }
  | { seq: number; sent?: boolean; msg: Rpc }

function record(v: unknown): v is Record<string, unknown> {
  return v !== null && typeof v === "object" && !Array.isArray(v)
}

/** Read just the envelope, skipping malformed lines and kinds we don't use. */
export function hubLine(line: string): HubLine | undefined {
  let m: unknown
  try { m = JSON.parse(line) } catch { return }
  if (!record(m)) return
  if (record(m.hello) && typeof m.hello.upto === "number") {
    const { upto, does, socket } = m.hello
    return { hello: { upto, does: typeof does === "number" ? does : undefined, socket: typeof socket === "string" ? socket : undefined } }
  }
  if (typeof m.answer === "string") {
    const msg = record(m.msg) ? m.msg : undefined
    const e = msg?.error
    const error = record(e) && typeof e.message === "string" ? { message: e.message, data: e.data } : undefined
    return { answer: m.answer, error: typeof m.error === "string" ? m.error : undefined, msg: { result: msg?.result, error } }
  }
  if (record(m.state)) {
    const { subs, jobs } = m.state
    return { state: { subs: Array.isArray(subs) ? subs : undefined, jobs: Array.isArray(jobs) ? jobs : undefined } }
  }
  if (record(m.left) && typeof m.left.stopped === "boolean" && typeof m.left.viewers === "number") {
    const { stopped, viewers, running } = m.left
    return { left: { stopped, viewers, ...(typeof running === "boolean" ? { running } : {}) } }
  }
  if (m.closed === true || m.gone === true) return { closed: m.closed === true, gone: m.gone === true }
  if (record(m.msg) && typeof m.seq === "number") return { seq: m.seq, sent: m.sent === true, msg: m.msg as Rpc }
}
