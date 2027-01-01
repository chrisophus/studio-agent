import assert from "node:assert/strict"
import { test } from "node:test"
import { rig } from "./rig.ts"
import { recapTiming } from "../src/ui/hooks.ts"
// Files with JSX load once rig has the loader in.
const { age } = (await import("../src/commands.ts" as string)) as typeof import("../src/commands.ts")

type Rig = Awaited<ReturnType<typeof rig>>

/** The rig with the session open and drawn. */
async function opened(caps: Record<string, unknown> = {}) {
  const r = await rig()
  r.agent.open("s1", caps)
  await r.frame((f) => f.includes("ready"))
  return r
}

/** Waits for the client to ask the agent something for itself, and answers it. */
async function answerCall(r: Rig, method: string, result: unknown) {
  let c: any
  await r.frame(() => !!(c = r.agent.got.findLast((o) => o.call && o.method === method && !o.answered)))
  c.answered = true
  r.agent.line({ answer: c.call, msg: { result } })
  return c
}

const sent = (r: Rig, method: string) => r.agent.got.findLast((o) => o.send?.method === method)?.send

test("/help shows the keys and commands in a box that esc closes", async () => {
  const r = await opened()
  await r.type("/help")
  await r.frame((f) => f.includes("Keys") && f.includes("send the message") && f.includes("search the whole conversation") && f.includes("esc closes"))
  // The commands are further down the box.
  for (let i = 0; i < 20; i++) r.t.mockInput.pressArrow("down")
  await r.frame((f) => f.includes("/resume [all|id]") && f.includes("/exit"))
  r.t.mockInput.pressEscape()
  await r.frame((f) => !f.includes("esc closes"))
  await r.close()
})

test("/model opens a picker: enter sets and trims, k keeps the context", async () => {
  const r = await opened()
  await r.type("/model")
  await r.frame((f) => f.includes("✓ strong: claude-opus-5-5") && f.includes("k set and keep context"))
  r.t.mockInput.pressArrow("down")
  await r.t.mockInput.typeText("k")
  await r.frame((f) => !f.includes("k set and keep context"))
  assert.deepEqual(sent(r, "session/set_config_option").params, { sessionId: "s1", configId: "model", value: "fast", _meta: { trim: false } })
  r.agent.answer("session/set_config_option", {})
  await r.frame((f) => f.includes("model: opus-5-5 → haiku-5-5 · context kept"))

  await r.type("/effort")
  await r.frame((f) => f.includes("✓ high") && f.includes("enter set · esc close"))
  r.t.mockInput.pressArrow("down")
  r.t.mockInput.pressEnter()
  await r.frame((f) => !f.includes("enter set · esc close"))
  assert.deepEqual(sent(r, "session/set_config_option").params, { sessionId: "s1", configId: "effort", value: "low" })

  // With a value it is set at once; the core words the note.
  await r.type("/model nope")
  await r.frame((f) => f.includes('no model "nope" (have strong, fast)'))
  await r.close()
})

test("/agents lists the sub-agents and jobs; enter shows one, /main goes back", async () => {
  const r = await opened()
  await r.type("/agents")
  await r.frame((f) => f.includes("no sub-agents in this session"))
  r.agent.line({ state: { subs: [{ sessionId: "a1", number: 1, state: "running", task: "look around", turns: 1, costUSD: 0.01 }], jobs: [{ id: 3, command: "make test", state: "running", seconds: 12 }, { id: 2, command: "ls", state: "exited", exit: 0, done: true }] } })
  await r.frame((f) => f.includes("agent 1"))
  await r.type("/agents")
  await r.frame((f) => f.includes("› main") && f.includes("agent 1 · working · $0.01 · look around") && f.includes("job 3 · running · 12s · make test") && !f.includes("finished job") && !f.includes("job 2"))
  r.t.mockInput.pressArrow("down")
  r.t.mockInput.pressEnter()
  await r.frame((f) => f.includes("agent 1 · Working…") && !f.includes("› main"))
  assert.equal(r.link.client.shown, "a1")
  // The session's commands are main's.
  await r.type("/compact")
  await r.frame((f) => f.includes("this applies to the main session; /main switches back"))
  await r.type("/main")
  await r.frame(() => r.link.client.shown === "s1")
  await r.type("/agents 1")
  await r.frame(() => r.link.client.shown === "a1")
  await r.type("/agents 9")
  await r.frame((f) => f.includes("no agent 9 (/agents lists them)"))
  await r.close()
})

test("/jobs opens a job's panel: its output is looked at again, x stops it", async () => {
  const r = await opened()
  r.agent.line({ state: { subs: [], jobs: [{ id: 3, command: "make test", state: "running", seconds: 12 }, { id: 4, command: "serve", state: "exited", draining: true }] } })
  await r.frame((f) => f.includes("job 3 ● · job 4 ●"))
  await r.type("/jobs")
  await r.frame((f) => f.includes("› job 3") && f.includes("job 4 · exited 0, a process it started still runs"))
  r.t.mockInput.pressEnter()
  const ask = await answerCall(r, "_studio-agent/jobs", { details: [{ id: 3, command: "make test", state: "running", seconds: 13, log: "/l/3.log", output: "one\ntwo\n" }] })
  assert.deepEqual(ask.params, { sessionId: "s1", details: true, output: true })
  await r.frame((f) => f.includes("Job details") && f.includes("/l/3.log") && f.includes("two") && f.includes("Showing 2 lines") && f.includes("x to stop"))
  // A second later it asks again.
  await answerCall(r, "_studio-agent/jobs", { details: [{ id: 3, command: "make test", state: "running", seconds: 14, log: "/l/3.log", output: "one\ntwo\nthree\n" }] })
  await r.frame((f) => f.includes("three") && f.includes("Showing 3 lines"))
  await r.t.mockInput.typeText("x")
  const stop = await answerCall(r, "_studio-agent/job_stop", { stopped: 3 })
  assert.deepEqual(stop.params, { sessionId: "s1", id: 3 })
  await r.frame((f) => f.includes("stopped job 3; the agent is told with your next message"))
  // ← goes back to the list, esc closes it.
  r.t.mockInput.pressArrow("left")
  await r.frame((f) => f.includes("› job 3") && !f.includes("Job details"))
  r.t.mockInput.pressEscape()
  await r.frame((f) => !f.includes("› job 3"))
  await r.close()
})

test("finished jobs are only shown by /jobs all", async () => {
  const r = await opened()
  r.agent.line({ state: { subs: [], jobs: [{ id: 2, command: "make test", state: "exited", exit: 0, done: false }] } })
  await r.frame((f) => r.link.client.jobs.length === 1 && !/^ +jobs *$/m.test(f))
  r.t.mockInput.pressArrow("down")
  await r.frame((f) => f.includes("ready") && !f.includes("up/down choose"))
  await r.type("/jobs")
  await r.frame((f) => f.includes("no active jobs") && !f.includes("up/down choose"))
  await r.type("/agents")
  await r.frame((f) => f.includes("no sub-agents in this session") && !f.includes("up/down choose"))
  await r.type("/jobs all")
  await r.frame((f) => f.includes("› job 2 · exited 0 · make test"))
  r.t.mockInput.pressEnter()
  await answerCall(r, "_studio-agent/jobs", { details: [{ id: 2, command: "make test", state: "exited", exit: 0, output: "tests passed" }] })
  await r.frame((f) => f.includes("Job details") && f.includes("tests passed") && !f.includes("x to stop"))
  await r.close()
})

test("/context shows what the context holds", async () => {
  const r = await opened()
  await r.type("/context")
  await answerCall(r, "_studio-agent/context", { used: 42000, limit: 300000, warnAt: 200000, compactAt: 250000, messages: 7, parts: { system: { tokens: 30000 }, user: { tokens: 12000 } } })
  await r.frame((f) => f.includes("42k of 300k tokens") && f.includes("system") && f.includes("█") && f.includes("esc closes"))
  r.t.mockInput.pressEscape()
  await r.frame((f) => !f.includes("esc closes"))
  await r.close()
})

test("/resume lists this directory's sessions; enter starts the agent of the one picked", async () => {
  const r = await opened()
  await r.type("/resume")
  const list = await answerCall(r, "session/list", {
    sessions: [
      { sessionId: "s1", cwd: "/work/toy", title: "this one" },
      { sessionId: "s2", cwd: "/work/toy", title: "the other\nmore", updatedAt: new Date(Date.now() - 5 * 60_000).toISOString() },
      { sessionId: "s3", cwd: "/work/toy", title: "", _meta: { agent: { pid: 1 } } },
    ],
  })
  assert.deepEqual(list.params, { cwd: "/work/toy" })
  // The running ones first.
  await r.frame((f) => f.includes("5m ago   the other") && f.includes("› -        s3 (running)") && f.includes("1 of 2") && !f.includes("this one"))
  r.t.mockInput.pressArrow("down")
  r.t.mockInput.pressEnter()
  await r.frame(() => r.agent.runs.length === 2)
  assert.deepEqual(r.agent.runs[1], ["share", "s2"])
  await r.frame((f) => f.includes("session s2; the one before is kept (/resume s1 returns to it)"))
  await r.close()
})

test("/clear starts another agent with a new session; the old one is told bye", async () => {
  const r = await opened()
  const old = r.agent.got
  await r.type("/clear")
  await r.frame(() => r.agent.runs.length === 2)
  assert.deepEqual(r.agent.runs[1], ["share"])
  assert.ok(old.some((o) => o.bye))
  await r.frame((f) => f.includes("the one before is kept (/resume s1 returns to it)"))
  await r.close()
})

test("a ! line runs a command; while the session works it stays in the input", async () => {
  const r = await opened()
  await r.type("!ls -l")
  await r.frame((f) => f.includes("> !ls -l") && f.includes("Working"))
  assert.deepEqual(sent(r, "_studio-agent/run").params, { sessionId: "s1", command: "ls -l" })
  await r.type("!pwd")
  await r.frame((f) => f.includes("the session is working; run the command when it is done") && f.includes("!pwd"))
  assert.equal(r.agent.got.filter((o) => o.send?.method === "_studio-agent/run").length, 1)
  r.agent.answer("_studio-agent/run", { output: "x", exit: 0 })
  await r.frame((f) => f.includes("Worked for") && !f.includes("Ctrl+C stop"))
  await r.close()
})

test("/undo and /mcp go to the agent and say what came back", async () => {
  const r = await opened()
  await r.type("/undo")
  await r.frame(() => !!sent(r, "_studio-agent/undo"))
  r.agent.answer("_studio-agent/undo", { files: ["a.go"], request: "fix it", left: 0 })
  await r.frame((f) => f.includes("undid the changes of “fix it” to 1 file:") && f.includes("a.go"))
  await r.type("/mcp")
  await answerCall(r, "_studio-agent/mcp", { servers: [] })
  await r.frame((f) => f.includes("this session has no MCP servers"))
  await r.close()
})

test("after a turn, someone away is given a recap when they are back", async () => {
  Object.assign(recapTiming, { away: 150, poll: 50, until: 400 })
  const r = await opened()
  await r.type("go")
  await r.frame((f) => f.includes("Working"))
  r.agent.answer("session/prompt", { stopReason: "end_turn" })
  const ask = await answerCall(r, "_studio-agent/recap", { text: "It cleaned up." })
  assert.deepEqual(ask.params, { sessionId: "s1", force: false })
  await new Promise((f) => setTimeout(f, 50))
  await r.t.flush()
  assert.ok(!r.t.captureCharFrame().includes("It cleaned up."), "not shown while they are away")
  await r.t.mockInput.typeText("a")
  await r.frame((f) => f.includes("recap: It cleaned up.") && f.includes('"recap": false'))
  Object.assign(recapTiming, { away: 180_000, poll: 30_000, until: 270_000 })
  await r.close()
})

test("ages are said in a few letters", () => {
  const now = Date.parse("2026-12-29T12:00:00Z")
  assert.deepEqual(
    ["2026-12-29T11:59:30Z", "2026-12-29T11:00:30Z", "2026-12-28T00:00:00Z", "2026-12-20T00:00:00Z", undefined].map((t) => age(t, now)),
    ["just now", "59m ago", "36h ago", "9d ago", "-"],
  )
})
