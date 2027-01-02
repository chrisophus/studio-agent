import assert from "node:assert/strict"
import { test } from "node:test"
import type { ScrollBoxRenderable } from "@opentui/core"
import { KeyCodes } from "@opentui/core/testing"
import { parseFlags, sessionId } from "../src/flags.ts"
import { rig } from "./rig.ts"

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
  await r.frame((f) => f.includes("ready") && f.includes("opus-5-5") && f.includes("/work/toy"))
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

test("the composer has a prompt marker that is not sent with the message", async () => {
  const r = await rig()
  try {
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    const idle = await r.frame((f) => f.includes("Message the agent"))
    assert.match(idle, /^> Message the agent/m)
    await r.t.mockInput.typeText("hello")
    await r.frame((f) => /^> hello *$/m.test(f))
    r.t.mockInput.pressEnter()
    await r.frame(() => r.agent.got.some((o) => o.send?.method === "session/prompt"))
    const prompt = r.agent.got.find((o) => o.send?.method === "session/prompt").send.params.prompt
    assert.deepEqual(prompt, [{ type: "text", text: "hello" }])
  } finally {
    await r.close()
  }
})

test("long permission details can be expanded and scrolled without answering", async () => {
  const r = await rig({ resume: "s1", height: 24 })
  try {
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    const details = Array.from({ length: 220 }, (_, i) => `echo detail ${i + 1}`).join("\n")
    r.agent.entry({
      jsonrpc: "2.0", id: 7, method: "session/request_permission",
      params: {
        sessionId: "s1",
        toolCall: { toolCallId: "c1", title: "Allow: multiline command", content: [{ type: "content", content: { type: "text", text: details } }] },
        options: [{ optionId: "yes", name: "Allow once", kind: "allow_once" }, { optionId: "no", name: "Reject", kind: "reject_once" }],
      },
    })
    await r.frame((f) => /ctrl\+o show/i.test(f) && f.includes("2) Reject"))
    r.t.mockInput.pressKey("o", { ctrl: true })
    await r.frame((f) => /ctrl\+o hide/i.test(f) && f.includes("2) Reject"))
    const box = r.t.renderer.root.findDescendantById("permission-details") as ScrollBoxRenderable
    box.focus()
    const page = box.viewport.height
    r.t.mockInput.pressKey("\x1b[6~")
    await r.t.flush()
    assert.ok(box.scrollTop > 0 && box.scrollTop < page, `one page: moved ${box.scrollTop} rows in a ${page}-row viewport`)
    await r.frame((f) => !f.includes("echo detail 1 ") && f.includes("2) Reject"))
    r.t.mockInput.pressKey(KeyCodes.END)
    await r.frame((f) => f.includes("echo detail 220") && f.includes("2) Reject"))
    r.t.mockInput.pressEnter()
    await r.t.flush()
    assert.equal(r.agent.got.some((o) => o.send?.id === 7), false)
    r.t.mockInput.pressKey("o", { ctrl: true })
    await r.frame((f) => /ctrl\+o show/i.test(f) && f.includes("echo detail 1 ") && !f.includes("echo detail 220"))
    await r.t.mockInput.typeText("n")
    await r.frame(() => r.agent.got.some((o) => o.send?.id === 7))
    assert.deepEqual(r.agent.got.find((o) => o.send?.id === 7).send.result, { outcome: { outcome: "selected", optionId: "no" } })
  } finally {
    await r.close()
  }
})

test("wrapped permission details can be read in a narrow terminal", async () => {
  const r = await rig({ resume: "s1", width: 42, height: 16 })
  try {
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    const title = `Allow: echo ${"word ".repeat(100)}tail-marker`
    r.agent.entry({
      jsonrpc: "2.0", id: 7, method: "session/request_permission",
      params: {
        sessionId: "s1", toolCall: { toolCallId: "c1", title },
        options: [{ optionId: "yes", name: "Allow once", kind: "allow_once" }, { optionId: "no", name: "Reject", kind: "reject_once" }],
      },
    })
    await r.frame((f) => f.includes("Ctrl+O show details") && f.includes("2) Reject") && !f.includes("tail-marker"))
    r.t.mockInput.pressKey("o", { ctrl: true })
    await r.frame((f) => f.includes("Ctrl+O hide details"))
    r.t.mockInput.pressKey(KeyCodes.END)
    await r.frame((f) => f.includes("tail-marker") && f.includes("2) Reject"))
  } finally {
    await r.close()
  }
})

test("running commands put their status and keyboard hints together above the input", async () => {
  const r = await rig()
  try {
    r.agent.open()
    await r.frame((f) => f.includes("opus-5-5"))
    await r.type("go")
    const thinking = await r.frame((f) => f.includes("Working…"))
    assert.ok(!thinking.includes("Ctrl+B background"), thinking)
    r.say({ sessionUpdate: "usage_update", used: 5000, size: 300000, cost: { amount: 0.12 } })
    r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "ls", status: "in_progress", rawInput: { command: "ls" } })
    const f = await r.frame((f) => f.includes("$ ls") && f.includes("$0.12"))
    assert.match(f, /Running command · \d+s · Ctrl\+C stop · Ctrl\+B background[^\n]*\n[^\n]*\n> Steer the agent *\n/)
    assert.match(f, /^ opus-5-5 high · \/work\/toy · context 5k\/300k · \$0\.12 *$/m)
    assert.doesNotMatch(f, /working…|no output yet|ctrl\+b backgrounds it/i)
    r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "completed" })
    const after = await r.frame((f) => f.includes("Working…"))
    assert.ok(!after.includes("Ctrl+B background"), after)
  } finally {
    await r.close()
  }
})

test("narrow terminals keep stop, background, and details shortcuts visible", async () => {
  for (const width of [42, 24, 14]) {
    const r = await rig({ resume: "s1", width })
    try {
      r.agent.open()
      await r.frame((f) => f.includes("ready"))
      await r.type("go")
      await r.frame((f) => f.includes("Ctrl+C"))
      r.say({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "thinking ".repeat(60) } })
      r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "ls", status: "in_progress", rawInput: { command: "ls" } })
      const frame = await r.frame((f) => f.includes("$ ls"))
      const activity = frame.slice(frame.indexOf("$ ls"), frame.indexOf("──"))
      assert.match(activity, /Ctrl\+C/, frame)
      assert.match(activity, /Ctrl\+B/, frame)
      assert.match(activity, /Ctrl\+O/, frame)
      assert.doesNotMatch(activity, /tokens/, frame)
      r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "completed" })
      await r.frame((f) => f.includes("Ctrl+O") && !f.includes("Ctrl+B"))
    } finally {
      await r.close()
    }
  }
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

test("a command's leading cd is left out, and its directory named when it changes; ctrl+o shows it as run", async () => {
  const r = await rig()
  r.agent.open()
  await r.frame((f) => f.includes("ready"))
  await r.type("go") // commands that run while the turn works are not folded
  await r.frame((f) => f.includes("Working…"))
  const cmds = ["cd /tmp/wt && go test ./x", "cd /tmp/wt && sed -n 1,9p a.go", "cd /tmp/other; ls", "git status", "cd /tmp/wt && make"]
  cmds.forEach((command, i) => r.say({ sessionUpdate: "tool_call", toolCallId: "c" + i, title: command, status: "in_progress", rawInput: { command } }))
  const f = await r.frame((f) => f.includes("$ make"))
  assert.ok(!f.includes("cd /tmp"), f)
  for (const s of ["$ go test ./x  in /tmp/wt", "$ ls  in /tmp/other", "$ git status", "$ make  in /tmp/wt"]) assert.ok(f.includes(s), s + "\n" + f)
  assert.ok(f.includes("$ sed -n 1,9p a.go") && !f.includes("a.go  in"), f)
  r.t.mockInput.pressKey("o", { ctrl: true })
  await r.frame((f) => f.includes("$ cd /tmp/wt && sed -n 1,9p a.go"))
  await r.close()
})

test("command headlines stay short and teach Ctrl+O once; expanding shows the whole command and output", async () => {
  const r = await rig({ resume: "s1", width: 120, height: 36 })
  try {
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    await r.type("go")
    r.say({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "considering" } })
    const command = "printf '%s' " + "long-argument-".repeat(6) + "END-OF-COMMAND"
    r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: command, status: "in_progress", rawInput: { command } })
    const output = ["first-output-line", ...Array.from({ length: 8 }, (_, i) => "output line " + (i + 1))].join("\n")
    r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", content: [{ type: "content", content: { type: "text", text: output } }] })
    const preview = await r.frame((f) => f.includes("output line 8") && f.includes("▸ 1 thought"))
    const headline = preview.split("\n").find((l) => l.includes("$ printf"))!.trimEnd()
    assert.ok(headline.length <= 80 && headline.includes("…"), headline)
    assert.ok(!preview.includes("END-OF-COMMAND") && !preview.includes("first-output-line"), preview)
    assert.match(preview, /Ctrl\+O show details/)
    assert.equal((preview.match(/ctrl\+o/gi) ?? []).length, 1)
    r.t.mockInput.pressKey("o", { ctrl: true })
    const expanded = await r.frame((f) => f.includes("first-output-line") && f.includes("END-OF-COMMAND"))
    assert.ok(expanded.includes("$ " + command), expanded)
    assert.match(expanded, /Ctrl\+O hide details/)
    r.t.mockInput.pressKey("o", { ctrl: true })
    await r.frame((f) => f.includes("Ctrl+O show details") && !f.includes("END-OF-COMMAND"))
  } finally {
    await r.close()
  }
})

test("ctrl+b in a sub-agent's view does not move main's commands to the background", async () => {
  const r = await rig()
  r.agent.open()
  await r.frame((f) => f.includes("ready"))
  r.agent.line({ state: { subs: [{ sessionId: "a1", number: 1, state: "running", task: "look", turns: 1, costUSD: 0 }], jobs: [] } })
  await r.frame((f) => f.includes("agent 1"))
  await r.type("/agents 1")
  await r.frame(() => r.link.client.shown === "a1")
  r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "ls", status: "in_progress", rawInput: { command: "ls" } }, "a1")
  const f = await r.frame((f) => f.includes("agent 1 · Running command"))
  assert.ok(!f.includes("Ctrl+B background"), f)
  r.t.mockInput.pressKey("b", { ctrl: true })
  await r.type("/main")
  await r.frame(() => r.link.client.shown === "s1")
  await r.type("go")
  await r.frame((f) => f.includes("Working…"))
  r.t.mockInput.pressKey("b", { ctrl: true })
  await r.frame(() => r.agent.got.some((o) => o.method === "_studio-agent/background"))
  assert.equal(r.agent.got.filter((o) => o.method === "_studio-agent/background").length, 1)
  await r.close()
})

test("leaving to stop it all leaves another client's turn alone", async () => {
  const r = await rig()
  r.agent.open()
  await r.frame((f) => f.includes("ready"))
  r.agent.entry({ jsonrpc: "2.0", id: "page-1", method: "session/prompt", params: { sessionId: "s1", prompt: [{ type: "text", text: "from the page" }] } }, true)
  await r.frame((f) => f.includes("from the page") && f.includes("Working…"))
  const left = r.link.leave(true)
  await r.frame(() => r.agent.got.some((o) => o.bye))
  assert.equal(r.agent.got.some((o) => o.send?.method === "session/cancel"), false)
  r.agent.line({ left: { stopped: false, viewers: 1, running: true } })
  await left
  await r.close()
})

test("leaving to stop it all cancels the turns that run, waits for them, then says bye", async () => {
  const r = await rig()
  r.agent.open()
  await r.frame((f) => f.includes("ready"))
  await r.type("go")
  await r.frame((f) => f.includes("Working…"))
  const left = r.link.leave(true)
  await r.frame(() => r.agent.got.some((o) => o.send?.method === "session/cancel"))
  assert.deepEqual(r.agent.got.find((o) => o.send?.method === "session/cancel").send.params, { sessionId: "s1" })
  await new Promise((res) => setTimeout(res, 50))
  assert.equal(r.agent.got.some((o) => o.bye), false, "bye before the turn ended")
  r.agent.answer("session/prompt", { stopReason: "cancelled" })
  await r.frame(() => r.agent.got.some((o) => o.bye))
  r.agent.line({ left: { stopped: true, viewers: 0 } })
  assert.deepEqual(await left, { pid: 4242, stopped: true, viewers: 0 })
  await r.close()
})

test("a fenced command in a reply uses the terminal's text colour, in every mode", async () => {
  const r = await rig()
  try {
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Prose before\n\n```sh\nstudio-agent-tui -tier opus\n```\n\nProse after" } })
    await r.frame((f) => f.includes("Prose after") && f.includes("-tier opus"))
    const spans = () => r.t.captureSpans().lines.flatMap((row) => row.spans)
    const fg = (text: string) => {
      const found = spans().find((s) => s.text.includes(text))
      assert.ok(found, `no span contains ${JSON.stringify(text)}`)
      return found.fg
    }
    for (const mode of ["light", "dark"] as const) {
      r.t.renderer.emit("theme_mode", mode)
      await r.t.flush()
      const prose = fg("Prose before")
      assert.equal(fg("-tier opus").equals(prose), true, `${mode}: command colour ${fg("-tier opus")} differs from prose ${prose}`)
    }
  } finally {
    await r.close()
  }
})
