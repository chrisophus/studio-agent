import assert from "node:assert/strict"
import { test } from "node:test"
import { createElement } from "react"
import { testRender } from "@opentui/react/test-utils"
import "../src/loader.ts"
import { connect } from "../src/link.ts"
import { parseFlags, sessionId } from "../src/flags.ts"
import { fake } from "./fake.ts"

const { App } = await import("../src/ui/App.tsx" as string)

/** The app on a fake agent whose session is open. */
async function rig(o: { resume?: string } = { resume: "s1" }) {
  const agent = fake()
  const link = connect({ agent: "studio-agent", args: [], cwd: "/work/toy", resume: o.resume, spawn: agent.spawn })
  const quits: boolean[] = []
  const t = await testRender(createElement(App, { link, quit: (stop: boolean) => void quits.push(stop) }), { width: 90, height: 30, exitOnCtrlC: false })
  // testRender turns act() on; here updates come from outside React, as in the program.
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = false
  console.error = () => {} // React says so once more when the flag is taken away
  const say = (update: unknown, sid = "s1") => agent.entry({ jsonrpc: "2.0", method: "session/update", params: { sessionId: sid, update } })
  const type = async (text: string) => {
    await t.mockInput.typeText(text)
    t.mockInput.pressEnter()
  }
  // What the agent says arrives over a stream: wait in real time for the frame.
  const frame = async (want: (frame: string) => boolean) => {
    let f = ""
    for (const until = Date.now() + 3000; Date.now() < until; ) {
      await t.flush()
      f = t.captureCharFrame()
      if (want(f)) return f
      await new Promise((r) => setTimeout(r, 10))
    }
    throw new Error("the frame never came; the last one was\n" + f)
  }
  const close = async () => {
    t.renderer.destroy()
    await (t.renderer as unknown as { closed: Promise<void> }).closed.catch(() => {})
  }
  return { agent, link, t, quits, say, type, frame, close }
}

test("flags: one dash or two, and what follows -- is the agent's", () => {
  const f = parseFlags(["-C", "/x", "--resume=/h/sessions/abc/", "-mcp", "{}", "-mcp", "[]", "--", "--sandbox"])
  assert.deepEqual([f.cwd, f.cwdSet, f.resume, f.mcp, f.rest], ["/x", true, "/h/sessions/abc/", ["{}", "[]"], ["--sandbox"]])
  assert.equal(sessionId(f.resume), "abc")
  assert.throws(() => parseFlags(["-yolo", "-resume", "x"]), /-yolo is for new sessions/)
  assert.throws(() => parseFlags(["-nope"]), /not defined/)
})

test("a session the hub opened: a prompt, a question, and the answer", async () => {
  const r = await rig()
  assert.deepEqual(r.agent.runs, [["share", "s1"]])
  r.agent.open()
  await r.frame((f) => f.includes("ready · opus-5-5") && f.includes("/work/toy"))
  await r.type("clean up")
  await r.frame((f) => f.includes("> clean up") && f.includes("Working…"))
  const prompt = r.agent.got.find((o) => o.send?.method === "session/prompt").send
  assert.deepEqual(prompt.params, { sessionId: "s1", prompt: [{ type: "text", text: "clean up" }] })

  r.agent.entry({ jsonrpc: "2.0", id: 7, method: "session/request_permission", params: { sessionId: "s1", toolCall: { toolCallId: "c1", title: "Allow: rm -r old", content: [{ type: "content", content: { type: "text", text: "rm -r old\x1b[2J" } }] }, options: [{ optionId: "yes", name: "Allow once", kind: "allow_once" }, { optionId: "no", name: "Reject", kind: "reject_once" }] } })
  await r.frame((f) => f.includes("1) Allow once (enter)") && f.includes("Waiting for your answer"))
  // Enter typed as the question comes up is no answer.
  r.t.mockInput.pressEnter()
  await r.t.flush()
  assert.equal(r.agent.got.some((o) => o.send?.id === 7), false)
  await r.t.mockInput.typeText("n")
  await r.frame((f) => !f.includes("1) Allow once"))
  assert.deepEqual(r.agent.got.find((o) => o.send?.id === 7).send.result, { outcome: { outcome: "selected", optionId: "no" } })
  r.agent.answer("session/prompt", { stopReason: "end_turn" })
  await r.frame((f) => f.includes("Worked for"))
  await r.close()
})

test("a new session is the client's to start; quitting asks when something still runs", async () => {
  const r = await rig({})
  assert.deepEqual(r.agent.runs, [["share"]])
  r.agent.line({ hello: { hub: "h", upto: 1, does: 1 } })
  r.agent.entry({ jsonrpc: "2.0", id: "hub:initialize", method: "initialize", params: {} }, true)
  r.agent.entry({ jsonrpc: "2.0", id: "hub:initialize", result: {} })
  await r.frame(() => r.agent.got.some((o) => o.send?.method === "session/new"))
  assert.deepEqual(r.agent.got.find((o) => o.send?.method === "session/new").send.params, { cwd: "/work/toy", mcpServers: [], _meta: { confirm: "destructive", mode: "interactive" } })
  r.agent.answer("session/new", { sessionId: "n1" })
  await r.frame((f) => f.includes("ready"))
  // Nothing runs: ctrl+c leaves at once, and the agent is not kept for this client.
  r.t.mockInput.pressKey("c", { ctrl: true })
  await r.t.flush()
  assert.deepEqual(r.quits, [true])
  // With a turn at work it asks, and k keeps the agent.
  await r.type("go")
  await r.frame((f) => f.includes("Working…"))
  r.t.mockInput.pressKey("c", { ctrl: true }) // stops the turn
  await r.t.flush()
  assert.ok(r.agent.got.some((o) => o.send?.method === "session/cancel"))
  await r.type("/quit")
  await r.frame((f) => f.includes("quitting stops what still runs here") && f.includes("main's turn"))
  await r.t.mockInput.typeText("k")
  assert.deepEqual(r.quits, [true, false])
  await r.close()
})

test("an agent that ends is said, with what it wrote", async () => {
  const r = await rig()
  r.agent.open()
  await r.frame((f) => f.includes("ready"))
  r.agent.exit()
  await r.frame((f) => f.includes("error: the agent process ended"))
  await r.close()
})
