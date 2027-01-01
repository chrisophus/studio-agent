import assert from "node:assert/strict"
import { test } from "node:test"
import { isDeepStrictEqual } from "node:util"
import { parseColor, ScrollBoxRenderable, TextAttributes, TextTableRenderable } from "@opentui/core"
import { findCopy, mergeCopy } from "../src/copy.ts"
import { palette } from "../src/ui/theme.ts"
import { rig } from "./rig.ts"

test("Esc opens copy mode during a turn; Ctrl+C interrupts without losing the draft", async () => {
  const r = await rig()
  try {
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    await r.type("start work")
    await r.frame((f) => f.includes("Working…"))
    await r.t.mockInput.typeText("keep this draft")
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE") && !f.includes("Loading archived"))
    const cancelled = () => r.agent.got.filter((o) => o.send?.method === "session/cancel").length
    assert.equal(cancelled(), 0)
    r.t.mockInput.pressKey("c", { ctrl: true })
    await r.frame(() => cancelled() === 1)
    r.t.mockInput.pressEscape()
    await r.frame((f) => !f.includes("COPY MODE") && f.includes("keep this draft"))
    assert.equal(r.agent.got.filter((o) => o.send?.method === "session/prompt").length, 1)
  } finally {
    await r.close()
  }
})

test("copy mode finds folded command output outside the viewport and yanks the marked lines", async () => {
  const r = await rig({ resume: "s1", height: 15 })
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (s) => { copied = s; return true }
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "echo old" })
    r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "completed", content: [{ type: "content", content: { type: "text", text: "Ancient 🐈 marker\nsecond line\n" + "old output\n".repeat(25) } }] })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Recent history\n".repeat(30) + "newest reply" } })
    await r.frame((f) => f.includes("newest reply") && !f.includes("Ancient"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE") && f.includes("newest reply"))
    r.t.mockInput.pressKey("?")
    await r.frame((f) => f.includes("Search backward"))
    await r.t.mockInput.typeText("ancient")
    await r.frame((f) => f.includes("ancient"))
    r.t.mockInput.pressEnter()
    await r.frame((f) => f.includes("Ancient 🐈 marker") && f.includes("second line"))
    r.t.mockInput.pressKey("V")
    r.t.mockInput.pressKey("j")
    r.t.mockInput.pressKey("y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "Ancient 🐈 marker\nsecond line\n")
    assert.equal(r.agent.got.some((o) => o.send?.method === "session/prompt"), false)
  } finally {
    await r.close()
  }
})

test("copy mode searches the archived history of a resumed conversation", async () => {
  const r = await rig({ resume: "s1", height: 15 })
  try {
    r.agent.open("s1", { copyArchive: true })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "kept reply" } })
    await r.frame((f) => f.includes("kept reply"))
    r.t.mockInput.pressEscape()
    await r.frame(() => r.agent.got.some((o) => o.method === "_studio-agent/copy_archive"))
    const req = r.agent.got.find((o) => o.method === "_studio-agent/copy_archive")
    assert.deepEqual(req.params, { sessionId: "s1" })
    r.agent.line({ answer: req.call, msg: { result: { snapshots: [[{ text: "a recovered thought", fold: "thinking" }, { text: "kept reply" }]] } } })
    await r.frame((f) => f.includes("COPY MODE") && f.includes("kept reply") && !f.includes("a recovered thought"))
    r.t.mockInput.pressKey("?")
    await r.frame((f) => f.includes("Search backward"))
    await r.t.mockInput.typeText("recovered")
    r.t.mockInput.pressEnter()
    await r.frame((f) => f.includes("?recovered") && f.includes("a recovered thought"))
  } finally {
    await r.close()
  }
})

test("visual character motion copies whole graphemes in either direction", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (s) => { copied = s; return true }
    r.agent.open()
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "a🐈bc\nlast line" } })
    await r.frame((f) => f.includes("last line"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    for (const key of ["g", "g", "l", "v", "l", "y"]) r.t.mockInput.pressKey(key)
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "🐈b")
    for (const key of ["v", "h", "h", "y"]) r.t.mockInput.pressKey(key)
    await r.frame(() => copied === "a🐈b")
  } finally {
    await r.close()
  }
})

test("literal search wraps in both directions and preserves Unicode offsets", () => {
  const text = "İ🐈 [abc] / [ABC]"
  const first = text.indexOf("[")
  const last = text.lastIndexOf("[")
  assert.deepEqual(findCopy(text, "[abc]", first, 1), [last, last + 5])
  assert.deepEqual(findCopy(text, "[abc]", last, 1), [first, first + 5])
  assert.deepEqual(findCopy(text, "[abc]", last, -1), [first, first + 5])
  assert.deepEqual(findCopy(text, "[abc]", first, -1), [last, last + 5])
  assert.equal(findCopy(text, "nope", first, 1), undefined)
})

test("overlapping snapshots keep distinct chronological entries and edited text", () => {
  const merge = (a: string[], b: string[]) => mergeCopy(a.map((text) => ({ text })), b.map((text) => ({ text }))).map((b) => b.text)
  const old = ["> go", "first reply", "> go", "removed output", "later reply"]
  const trimmed = ["> go", "later reply", "> go", "newest reply"]
  assert.deepEqual(merge(old, trimmed), [...old, "> go", "newest reply"])
  assert.deepEqual(merge(["one", "old version", "three"], ["one", "new version", "three"]), ["one", "old version", "new version", "three"])
  assert.deepEqual(merge(["before compaction", "kept"], ["kept", "current"]), ["before compaction", "kept", "current"])
})

test("copy mode preserves grouped folds and obeys Vim fold commands", async () => {
  const r = await rig()
  try {
    r.agent.open()
    r.say({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "hidden thought" } })
    r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "echo hello", rawInput: { command: "echo hello" } })
    r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "completed", content: [{ type: "content", content: { type: "text", text: "hidden output" } }] })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "visible answer" } })
    await r.frame((f) => f.includes("visible answer"))
    const keys = (...keys: string[]) => keys.forEach((k) => r.t.mockInput.pressKey(k))
    r.t.mockInput.pressEscape()
    const closed = await r.frame((f) => f.includes("COPY MODE"))
    assert.match(closed, /▸ 1 command, 1 thought/)
    assert.doesNotMatch(closed, /echo hello/)
    assert.doesNotMatch(closed, /hidden thought|hidden output/)
    keys("g", "g", "z", "o")
    await r.frame((f) => f.includes("hidden thought"))
    keys("z", "c")
    await r.frame((f) => !f.includes("hidden thought"))
    keys("z", "a")
    await r.frame((f) => f.includes("hidden thought"))
    keys("z", "R")
    await r.frame((f) => f.includes("hidden thought") && f.includes("hidden output"))
    keys("z", "M")
    await r.frame((f) => !f.includes("hidden thought") && !f.includes("hidden output"))
    keys("?")
    await r.frame((f) => f.includes("Search backward"))
    await r.t.mockInput.typeText("hidden")
    r.t.mockInput.pressEnter()
    await r.frame((f) => f.includes("hidden output") && !f.includes("hidden thought"))
    keys("n")
    await r.frame((f) => f.includes("hidden thought"))
    keys("N")
    await r.frame((f) => f.includes("/hidden"))
    keys("z", "c")
    await r.frame((f) => !f.includes("hidden output") && f.includes("hidden thought"))
  } finally {
    await r.close()
  }
})

test("copy mode keeps the conversation palette and yanks rendered Markdown", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (s) => { copied = s; return true }
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    r.t.renderer.emit("theme_mode", "dark")
    await r.type("🐈 prompt")
    r.say({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "hidden thought" } })
    r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "echo hello", rawInput: { command: "echo hello" } })
    r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "completed", content: [{ type: "content", content: { type: "text", text: "hidden output" } }] })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "# A heading\n\n🐈 and `code`" } })
    await r.frame((f) => f.includes("A heading") && f.includes("code"))
    const spans = () => r.t.captureSpans().lines.flatMap((row) => row.spans)
    const span = (text: string) => {
      const found = spans().find((s) => s.text.includes(text))
      assert.ok(found, `no span contains ${JSON.stringify(text)}`)
      return found
    }
    const code = span("code")
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    const dark = palette("dark")
    assert.ok(span("> ").fg.equals(parseColor(dark.accent)), "prompt marker is accented")
    assert.ok(span(" prompt").bg.equals(parseColor(dark.userBg!)), "prompt has its usual background")
    assert.ok(span("▸ 1 command, 1 thought").fg.equals(parseColor(dark.dim)), "closed fold is dim")
    assert.ok(span("code").fg.equals(code.fg), "inline code keeps its rendered foreground")
    for (const key of ["z", "R"]) r.t.mockInput.pressKey(key)
    await r.frame((f) => f.includes("hidden thought") && f.includes("hidden output"))
    assert.ok(span("hidden thought").attributes & TextAttributes.ITALIC)
    assert.ok(span("hidden output").fg.equals(parseColor(dark.dim)))
    assert.ok(span("$ echo hello").fg.equals(parseColor(dark.warn)))
    r.t.renderer.emit("theme_mode", "light")
    const light = palette("light")
    await r.frame(() => span("$ echo hello").fg.equals(parseColor(light.warn)))
    const before = span("code")
    for (const key of ["G", "V"]) r.t.mockInput.pressKey(key)
    await r.frame((f) => f.includes("VISUAL"))
    const selected = span("code")
    assert.ok(!selected.fg.equals(before.fg) || !selected.bg.equals(before.bg) || selected.attributes !== before.attributes, "syntax highlighting does not hide selection")
    r.t.mockInput.pressKey("y")
    await r.frame(() => copied === "🐈 and code\n")
  } finally {
    await r.close()
  }
})

test("Esc keeps the same rendered transcript and viewport", async () => {
  const r = await rig({ resume: "s1", height: 20, width: 65 })
  try {
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    await r.type("user prompt")
    r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "echo not in the transcript" })
    r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "completed", content: [{ type: "content", content: { type: "text", text: "hidden output" } }] })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "# Heading\n\n| one | two |\n| --- | --- |\n| `code` | table |\n\n" + "more lines\n".repeat(25) + "last reply" } })
    r.agent.answer("session/prompt", { stopReason: "end_turn" })
    await r.frame((f) => f.includes("last reply") && f.includes("Worked for"))
    const box = r.t.renderer.root.findDescendantById("conversation")
    assert.ok(box instanceof ScrollBoxRenderable)
    box.scrollTop = 0
    await r.frame((f) => f.includes("table") && f.includes("▸ 1 command"))
    await r.t.mockInput.typeText("keep a draft that is long enough to wrap onto a second line without touching the transcript")
    await r.frame((f) => f.includes("keep a draft"))
    const transcript = () => r.t.captureSpans().lines.slice(box.viewport.screenY, box.viewport.screenY + box.viewport.height)
    const before = transcript()
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    assert.ok(isDeepStrictEqual(transcript(), before), "Esc should change the controls, not the transcript cells")
    r.t.mockInput.pressKey("G")
    await r.frame((f) => f.includes("last reply"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("keep a draft") && f.includes("table") && !f.includes("COPY MODE"))
    assert.ok(isDeepStrictEqual(transcript(), before), "leaving copy mode restores the original viewport")
  } finally {
    await r.close()
  }
})

test("copy mode yanks one marked character without moving", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (text) => { copied = text; return true }
    r.agent.open()
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "abc" } })
    await r.frame((f) => f.includes("abc"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    for (const key of ["g", "g", "v", "y"]) r.t.mockInput.pressKey(key)
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "a")
  } finally {
    await r.close()
  }
})

test("repeat search advances between hits in the same rendered reply", async () => {
  const r = await rig()
  try {
    r.agent.open()
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "first `hit`\n\nsecond `hit`" } })
    await r.frame((f) => f.includes("second hit"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    r.t.mockInput.pressKey("G")
    r.t.mockInput.pressKey("$")
    r.t.mockInput.pressKey("?")
    await r.frame((f) => f.includes("Search backward"))
    await r.type("hit")
    await r.frame((f) => f.includes("?hit"))
    const second = r.t.renderer.getCursorState().y
    r.t.mockInput.pressKey("n")
    await r.frame(() => r.t.renderer.getCursorState().y < second)
    assert.ok(r.t.renderer.getCursorState().visible)
  } finally {
    await r.close()
  }
})

test("visual highlight uses one background across prompts, prose, and inline code", async () => {
  const r = await rig({ resume: "s1", width: 65 })
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (text) => { copied = text; return true }
    r.agent.open()
    await r.frame((f) => f.includes("ready"))
    r.t.renderer.emit("theme_mode", "light")
    await r.type("a visual prompt " + "wrapped words ".repeat(6) + "end of prompt")
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "plain prose and `inline-code`\n\nfinal line" } })
    await r.frame((f) => f.includes("final line") && f.includes("inline-code"))
    const spans = () => r.t.captureSpans().lines.flatMap(({ spans }) => spans)
    const bg = (text: string) => {
      const span = spans().find((span) => span.text.includes(text))
      assert.ok(span, `missing ${text}`)
      return span.bg
    }
    const plain = bg("plain prose")
    const beforeColors = [r.t.renderer.selectionBg, r.t.renderer.selectionFg]
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    for (const key of ["g", "g", "V", "G"]) r.t.mockInput.pressKey(key)
    await r.frame((f) => f.includes("VISUAL"))
    const selected = bg("plain prose")
    assert.ok(!selected.equals(plain), "selected plain text must have a visible background")
    for (const text of ["a visual prompt", "end of prompt", "inline-code", "final line"]) {
      assert.ok(bg(text).equals(selected), `${text} must use the same highlight background`)
    }
    r.t.mockInput.pressKey("y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.match(copied!, /end of prompt\nplain prose and inline-code\nfinal line\n$/)
    assert.ok(bg("plain prose").equals(plain), "yank clears the highlight")
    r.t.mockInput.pressEscape()
    await r.frame((f) => !f.includes("COPY MODE"))
    assert.deepEqual([r.t.renderer.selectionBg, r.t.renderer.selectionFg], beforeColors)
  } finally {
    await r.close()
  }
})

test("zR and zM above the cursor keep it on the same line of its entry", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (text) => { copied = text; return true }
    r.agent.open()
    r.say({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "expanded thought line one\n\nexpanded thought line two\n\nexpanded thought line three" } })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "visible reply" } })
    await r.frame((f) => f.includes("visible reply"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    const keys = (...ks: string[]) => ks.forEach((k) => r.t.mockInput.pressKey(k))
    keys("G", "z", "R")
    await r.frame((f) => f.includes("expanded thought line three"))
    keys("V", "y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "visible reply\n")
    copied = undefined
    keys("z", "M")
    await r.frame((f) => !f.includes("expanded thought line three"))
    keys("V", "y")
    await r.frame(() => copied !== undefined)
    assert.equal(copied, "visible reply\n")
  } finally {
    await r.close()
  }
})

test("copy mode keeps the cursor on the same entry when a fold command relayouts it", async () => {
  const r = await rig({ height: 20 })
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (s) => { copied = s; return true }
    r.agent.open()
    r.say({ sessionUpdate: "agent_thought_chunk", content: { type: "text", text: "hidden thought line one\nhidden thought line two\nhidden thought line three" } })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "visible reply" } })
    await r.frame((f) => f.includes("visible reply"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    const keys = (...keys: string[]) => keys.forEach((k) => r.t.mockInput.pressKey(k))
    keys("G")
    await r.frame((f) => f.includes("visible reply"))
    keys("z", "R")
    await r.frame((f) => f.includes("hidden thought line three"))
    keys("V", "y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "visible reply\n")
  } finally {
    await r.close()
  }
})

test("copy mode moves and yanks inside a rendered Markdown table", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (s) => { copied = s; return true }
    r.agent.open()
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "| one | two |\n| --- | --- |\n| alpha | beta |" } })
    await r.frame((f) => f.includes("alpha"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    const keys = (...keys: string[]) => keys.forEach((k) => r.t.mockInput.pressKey(k))
    // G is the table's bottom border; k reaches the "alpha" row at its first grapheme.
    keys("G", "k")
    await r.frame((f) => f.includes("COPY MODE"))
    const box = r.t.renderer.root.findDescendantById("conversation")
    assert.ok(box instanceof ScrollBoxRenderable)
    const findTable = (node: import("@opentui/core").Renderable): TextTableRenderable | undefined =>
      node instanceof TextTableRenderable ? node : node.getChildren().map(findTable).find(Boolean)
    const table = findTable(box)
    assert.ok(table, "the reply is rendered as a table")
    assert.equal(r.t.renderer.getCursorState().x, 3, "the cursor is on the first character of the alpha row")
    assert.equal(r.t.renderer.getCursorState().y, table.y + 3 + 1, "the cursor is on the alpha row")
    keys("l")
    await r.frame((f) => f.includes("COPY MODE"))
    keys("v", "y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "l")
    keys("v", "l", "l", "y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "lph")
  } finally {
    await r.close()
  }
})

test("a first search starts at the cursor inside its reply, not at the reply's edge", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (text) => { copied = text; return true }
    r.agent.open()
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "word first\n\nmiddle paragraph\n\nword last" } })
    await r.frame((f) => f.includes("word last"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    const keys = (...ks: string[]) => ks.forEach((k) => r.t.mockInput.pressKey(k))
    const search = async (k: string) => {
      keys(k)
      await r.frame((f) => f.includes("Search "))
      await r.type("word")
      r.t.mockInput.pressEnter()
      await r.frame((f) => f.includes(k + "word"))
    }
    const yank = async () => {
      copied = undefined
      keys("V", "y")
      await r.frame(() => copied !== undefined)
      return copied
    }
    const middle = async () => {
      keys("g", "g")
      for (let n = 0; n < 6; n++) {
        keys("j")
        await r.frame(() => true)
        const y = r.t.renderer.getCursorState().y
        if (r.t.captureCharFrame().split("\n")[y - 1]?.includes("middle")) return
      }
      assert.fail("cursor never reached the middle paragraph")
    }
    await middle()
    await search("/")
    assert.equal(await yank(), "word last\n")
    await middle()
    await search("?")
    assert.equal(await yank(), "word first\n")
  } finally {
    await r.close()
  }
})

test("searching in visual mode keeps the mark and extends the selection to the match", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (text) => { copied = text; return true }
    r.agent.open()
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "alpha\n\nbeta\n\ngamma target\n\nomega" } })
    await r.frame((f) => f.includes("omega"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    const keys = (...ks: string[]) => ks.forEach((k) => r.t.mockInput.pressKey(k))
    keys("g", "g", "V", "/")
    await r.frame((f) => f.includes("Search forward"))
    await r.type("target")
    r.t.mockInput.pressEnter()
    await r.frame((f) => f.includes("/target") && f.includes("VISUAL"))
    keys("y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "alpha\nbeta\ngamma target\n")
  } finally {
    await r.close()
  }
})

test("a search that opens a fold above keeps the visual mark on its line", async () => {
  const r = await rig()
  try {
    let copied: string | undefined
    r.t.renderer.copyToClipboardOSC52 = (text) => { copied = text; return true }
    r.agent.open()
    r.say({ sessionUpdate: "tool_call", toolCallId: "c1", title: "echo hidden" })
    r.say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "completed", content: [{ type: "content", content: { type: "text", text: "first hidden line\nneedle line\nlast hidden line\n" } }] })
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "marked reply" } })
    await r.frame((f) => f.includes("marked reply") && !f.includes("needle"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    const keys = (...ks: string[]) => ks.forEach((k) => r.t.mockInput.pressKey(k))
    keys("G", "V", "?")
    await r.frame((f) => f.includes("Search backward"))
    await r.type("needle")
    r.t.mockInput.pressEnter()
    await r.frame((f) => f.includes("needle line") && f.includes("VISUAL"))
    // The cursor and the mark move once the opened fold has been laid out.
    for (let n = 0; n < 8; n++) await r.frame(() => true)
    keys("y")
    await r.frame((f) => f.includes("Copied to clipboard"))
    assert.equal(copied, "needle line\nlast hidden line\nmarked reply\n")
  } finally {
    await r.close()
  }
})

test("a first search in a reply with hundreds of matches lands on the nearest one quickly", async () => {
  const r = await rig()
  try {
    r.agent.open()
    const text = Array.from({ length: 300 }, (_, n) => `paragraph ${n + 1} here the config file is read by the server`).join("\n\n")
    r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text } })
    await r.frame((f) => f.includes("paragraph 300"))
    r.t.mockInput.pressEscape()
    await r.frame((f) => f.includes("COPY MODE"))
    r.t.mockInput.pressKey("G")
    r.t.mockInput.pressKey("?")
    await r.frame((f) => f.includes("Search backward"))
    await r.t.mockInput.typeText("e")
    const start = Date.now()
    r.t.mockInput.pressEnter()
    await r.frame((f) => f.includes("?e") && f.split("\n")[r.t.renderer.getCursorState().y - 1]?.includes("paragraph 299"))
    const took = Date.now() - start
    assert.ok(took < 2000, `the search took ${took} ms`)
    // Nearest before the cursor (col 0 of paragraph 300) is the last `e` of paragraph 299.
    assert.equal(r.t.renderer.getCursorState().x - 1, "paragraph 299 here the config file is read by the server".length - 1)
  } finally {
    await r.close()
  }
})
