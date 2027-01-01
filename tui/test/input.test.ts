import assert from "node:assert/strict"
import { mkdtempSync, readFileSync, statSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { test } from "node:test"

// History goes to a file of its own, not the user's.
const home = mkdtempSync(join(tmpdir(), "tui-input-"))
process.env.XDG_CONFIG_HOME = home
const { rig } = await import("./rig.ts")
const { droppedImages } = await import("../src/images.ts")
const { rankFiles, completeFile, fileTyped } = await import("../src/files.ts")

type Rig = Awaited<ReturnType<typeof rig>>

/** The input text between the last two rules, without the two-column prompt gutter. */
function inputLines(frame: string): string[] {
  const lines = frame.split("\n")
  const rules = lines.map((l, i) => (/^─{10,}/.test(l.trim()) ? i : -1)).filter((i) => i >= 0)
  const [a, b] = rules.slice(-2)
  return lines.slice(a! + 1, b).map((l) => l.slice(2).trimEnd())
}
const inputIs = (r: Rig, want: string) => r.frame((f) => inputLines(f).join("\n").trim() === want)

/** The call the client made with this method, once it is there. */
async function called(r: Rig, method: string) {
  await r.frame(() => r.agent.got.some((o) => o.call && o.method === method))
  return r.agent.got.findLast((o) => o.call && o.method === method)
}

async function opened(caps: Record<string, unknown> = {}) {
  const r = await rig()
  r.agent.open("s1", caps)
  await r.frame((f) => f.includes("ready"))
  return r
}

test("up and down walk the messages sent, down past the newest gives the draft back, and the file keeps them", async () => {
  const r = await opened()
  await r.type("first")
  await r.frame((f) => f.includes("Working…"))
  r.agent.answer("session/prompt", { stopReason: "end_turn" })
  await r.frame((f) => f.includes("Worked for"))
  for (let i = 0; i < 2; i++) {
    await r.type("second") // a repeat is not kept twice
    await r.frame((f) => f.includes("Working…"))
    r.agent.answer("session/prompt", { stopReason: "end_turn" })
    await r.frame((f) => f.includes("Worked for"))
  }
  await r.t.mockInput.typeText("draft")
  r.t.mockInput.pressArrow("up")
  await inputIs(r, "second")
  r.t.mockInput.pressArrow("up")
  await inputIs(r, "first")
  r.t.mockInput.pressArrow("up") // the oldest stays
  await inputIs(r, "first")
  r.t.mockInput.pressArrow("down")
  await inputIs(r, "second")
  r.t.mockInput.pressArrow("down")
  await inputIs(r, "draft")
  const file = join(home, "studio-agent", "tui-history")
  assert.deepEqual(readFileSync(file, "utf8"), '"first"\n"second"\n')
  assert.equal(statSync(file).mode & 0o777, 0o600)
  assert.equal(statSync(join(home, "studio-agent")).mode & 0o777, 0o700)
  await r.close()
})

test("the slash menu: commands then skills, prefix matches first, tab and enter complete", async () => {
  const r = await opened()
  r.say({ sessionUpdate: "available_commands_update", availableCommands: [{ name: "mct-plan", description: "Plans\nin detail" }, { name: "mct-push", description: "Pushes" }, { name: "xa-one", description: "One" }, { name: "boxa", description: "Box" }] })
  await r.t.mockInput.typeText("/")
  await r.frame((f) => f.includes("/help") && f.includes("more"))
  await r.t.mockInput.typeText("mct")
  await r.frame((f) => !f.includes("/quit") && f.includes("/mct-plan  Plans") && !f.includes("in detail") && f.includes("/mct-push  Pushes"))
  r.t.mockInput.pressTab()
  await inputIs(r, "/mct-p")
  // A match in the middle comes after those that start so; tab keeps what is typed when the prefix does not extend it.
  r.t.mockInput.pressKey("u", { ctrl: true })
  await r.t.mockInput.typeText("/xa")
  await r.frame((f) => f.includes("/boxa") && f.indexOf("/xa-one") < f.indexOf("/boxa"))
  r.t.mockInput.pressTab()
  await r.t.flush()
  await inputIs(r, "/xa")
  // Up from nothing chosen picks the last; enter completes it with a space and sends nothing.
  r.t.mockInput.pressArrow("up")
  await r.t.flush()
  const before = r.agent.got.length
  r.t.mockInput.pressEnter()
  await r.frame((f) => inputLines(f).join("\n") === "/boxa" && !f.includes("/xa-one"))
  assert.equal(r.agent.got.length, before)
  // One match in the middle: tab completes it.
  r.t.mockInput.pressKey("u", { ctrl: true })
  await r.t.mockInput.typeText("/-pu")
  await r.frame((f) => f.includes("/mct-push"))
  r.t.mockInput.pressTab()
  await inputIs(r, "/mct-push")
  await r.close()
})

test("a long slash list shows eight and says how many more, and follows the choice", async () => {
  const r = await opened()
  r.say({ sessionUpdate: "available_commands_update", availableCommands: Array.from({ length: 20 }, (_, i) => ({ name: "zz" + String(i).padStart(2, "0"), description: "skill " + i })) })
  await r.t.mockInput.typeText("/zz")
  await r.frame((f) => f.includes("/zz07") && !f.includes("/zz08") && f.includes("… 12 more"))
  for (let i = 0; i < 10; i++) r.t.mockInput.pressArrow("down")
  await r.frame((f) => f.includes("/zz09") && !f.includes("/zz01"))
  await r.close()
})

test("@ completes a file from the agent's list, ranked, and quotes a path with a space", async () => {
  const r = await opened()
  await r.t.mockInput.typeText("look at @rea")
  const c = await called(r, "_studio-agent/files")
  assert.deepEqual(c.params, { sessionId: "s1" })
  r.agent.line({ answer: c.call, msg: { result: { files: ["docs/area/x.md", "src/thread.ts", "README.md", "my read me.txt"] } } })
  await r.frame((f) => f.includes("@README.md") && f.includes("@docs/area/x.md"))
  const f = await r.frame((f) => f.includes("@src/thread.ts"))
  // The start of the name, then in the name (shorter first), then in the path.
  const at = ["@README.md", "@src/thread.ts", "@my read me.txt", "@docs/area"].map((n) => f.indexOf(n))
  assert.deepEqual([...at].sort((a, b) => a - b), at)
  r.t.mockInput.pressTab()
  await inputIs(r, "look at README.md")
  // The list is kept: no second call.
  await r.t.mockInput.typeText("@my")
  await r.frame((f) => f.includes("@my read me.txt"))
  r.t.mockInput.pressArrow("down")
  r.t.mockInput.pressEnter()
  await inputIs(r, 'look at README.md "my read me.txt"')
  assert.equal(r.agent.got.filter((o) => o.method === "_studio-agent/files").length, 1)
  await r.close()
})

test("file ranking, quoting and when a file is being named", () => {
  assert.deepEqual(rankFiles(["a/bx.go", "x.go", "b/x/c.go", "long/xa.go"], "x"), ["x.go", "long/xa.go", "a/bx.go", "b/x/c.go"])
  assert.equal(completeFile("see @a", "a", "a b.txt"), 'see "a b.txt" ')
  assert.equal(fileTyped("see @ab", true), "ab")
  assert.equal(fileTyped("see @ab", false), undefined)
  assert.equal(fileTyped("see @ab x", true), undefined)
})

test("image paths in the text: quoted, escaped, bare, file URLs, and the macOS screenshot space", () => {
  const dir = mkdtempSync(join(tmpdir(), "tui-img-"))
  for (const n of ["a b.png", "c.JPG", "Shot 1.02.03\u202fPM.png", "d.png"]) writeFileSync(join(dir, n), "x")
  writeFileSync(join(dir, "e.txt"), "x")
  const text = `'${dir}/a b.png' and ${dir}/c.JPG, ${dir.replaceAll("/", "/")}/Shot\\ 1.02.03\\ PM.png file://${dir}/d.png "${dir}/e.txt" ${dir}/c.JPG ${dir}/none.png`
  assert.deepEqual(droppedImages(text), [join(dir, "a b.png"), join(dir, "c.JPG"), join(dir, "Shot 1.02.03\u202fPM.png"), join(dir, "d.png")])
})

test("an image named in a message is sent with it; one too large is not, and says so", async () => {
  const dir = mkdtempSync(join(tmpdir(), "tui-img-"))
  writeFileSync(join(dir, "small.png"), Buffer.from([1, 2, 3]))
  writeFileSync(join(dir, "big.png"), Buffer.alloc(3_750_001))
  const r = await opened()
  await r.type(`what is in ${dir}/small.png and ${dir}/big.png`)
  await r.frame((f) => f.includes("image not attached: big.png is too large") && f.includes("image attached: small.png"))
  const prompt = r.agent.got.find((o) => o.send?.method === "session/prompt").send
  assert.deepEqual(prompt.params.prompt, [
    { type: "text", text: `what is in ${dir}/small.png and ${dir}/big.png` },
    { type: "image", mimeType: "image/png", data: "AQID" },
  ])
  await r.close()
})

test("up takes back every queued steer, oldest on top", async () => {
  const r = await opened()
  await r.type("go")
  await r.frame((f) => f.includes("Working…"))
  await r.type("one")
  await r.frame((f) => f.includes("> one") && !inputLines(f).includes("one"))
  await r.type("two")
  await r.frame((f) => f.includes("> two") && !inputLines(f).includes("two"))
  r.t.mockInput.pressArrow("up")
  await r.frame(() => r.agent.got.filter((o) => o.send?.method === "_studio-agent/unsteer").length === 2)
  const asks = r.agent.got.filter((o) => o.send?.method === "_studio-agent/unsteer").map((o) => o.send)
  const steers = r.agent.got.filter((o) => o.send?.params?._meta?.steer).map((o) => o.send.params._meta.steerId)
  assert.deepEqual(asks.map((a) => a.params.steerId), [steers[1], steers[0]])
  for (const a of asks) r.agent.entry({ jsonrpc: "2.0", id: a.id, result: { removed: true } })
  await inputIs(r, "one\ntwo")
  await r.close()
})

test("a suggestion after the reply: tab takes it, and it comes back when the input is emptied", async () => {
  const r = await opened({ suggest: true })
  await r.type("hi")
  await r.frame((f) => f.includes("Working…"))
  r.say({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "hello there" } })
  r.agent.answer("session/prompt", { stopReason: "end_turn" })
  const c = await called(r, "_studio-agent/suggest")
  assert.deepEqual(c.params, { sessionId: "s1" })
  r.agent.line({ answer: c.call, msg: { result: { text: "run the tests" } } })
  await r.frame((f) => f.includes("run the tests   (tab to use)"))
  await r.t.mockInput.typeText("x")
  await r.frame((f) => !f.includes("(tab to use)"))
  r.t.mockInput.pressBackspace()
  await r.frame((f) => f.includes("run the tests   (tab to use)"))
  r.t.mockInput.pressTab()
  await inputIs(r, "run the tests")
  r.t.mockInput.pressEnter()
  await r.frame(() => r.agent.got.some((o) => o.send?.method === "session/prompt" && o.send.params.prompt[0]?.text === "run the tests"))
  await r.frame((f) => f.includes("> run the tests") && !inputLines(f).includes("run the tests"))
  await r.close()
})

test("ctrl+u at the start of a line and ctrl+k at its end join it with the next; the input grows", async () => {
  const r = await opened()
  await r.t.mockInput.typeText("ab")
  r.t.mockInput.pressKey("j", { ctrl: true })
  await r.t.mockInput.typeText("cd")
  await inputIs(r, "ab\ncd")
  r.t.mockInput.pressArrow("left")
  r.t.mockInput.pressArrow("left")
  r.t.mockInput.pressKey("u", { ctrl: true })
  await inputIs(r, "abcd")
  r.t.mockInput.pressKey("j", { ctrl: true })
  await inputIs(r, "ab\ncd")
  r.t.mockInput.pressArrow("left")
  r.t.mockInput.pressKey("k", { ctrl: true })
  await inputIs(r, "abcd")
  for (let i = 0; i < 12; i++) {
    r.t.mockInput.pressKey("j", { ctrl: true })
    await r.t.mockInput.typeText("l" + i)
  }
  // A third of 30 rows at most.
  await r.frame((f) => inputLines(f).length === 10 && inputLines(f).at(-1)!.includes("l11"))
  await r.close()
})

test("suggestions: after five unused in a row only every other turn is asked; taking one asks every turn again", async () => {
  const { Suggester } = await import("../src/core.ts")
  const s = new Suggester()
  let asks = 0
  const call = async () => (asks++, { text: "next" })
  const turn = async () => {
    s.ask("s1", call, () => true, () => {})
    await new Promise((r) => setImmediate(r))
  }
  for (let i = 0; i < 5; i++) {
    await turn()
    assert.equal(s.for("s1"), "next")
    s.drop(true)
  }
  assert.equal(asks, 5)
  for (let i = 0; i < 4; i++) await turn()
  assert.equal(asks, 7)
  assert.equal(s.accept(), "next")
  for (let i = 0; i < 3; i++) await turn()
  assert.equal(asks, 10)
  // An answer that comes after the next turn began is dropped.
  s.drop(false)
  s.ask("s1", () => new Promise((r) => setTimeout(() => r({ text: "late" }), 5)), () => true, () => {})
  s.drop(false)
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(s.for("s1"), "")
})

test("without the agent's list, files are found by walking the directory, hidden ones left out", async () => {
  const { walkFiles } = await import("../src/files.ts")
  const { mkdirSync } = await import("node:fs")
  const dir = mkdtempSync(join(tmpdir(), "tui-walk-"))
  for (const d of ["src", ".git", "src/.cache"]) mkdirSync(join(dir, d))
  for (const f of ["a.txt", ".env", "src/b.ts", ".git/HEAD", "src/.cache/x"]) writeFileSync(join(dir, f), "")
  assert.deepEqual((await walkFiles(dir)).sort(), ["a.txt", "src/b.ts"])
})

test("the values of /model are offered and tab completes one; a ! line that names an image is run, not sent", async () => {
  const r = await opened()
  await r.t.mockInput.typeText("/model f")
  await r.frame((f) => f.includes("model fast") && !f.includes("model strong"))
  r.t.mockInput.pressTab()
  await inputIs(r, "/model fast")
  r.t.mockInput.pressEnter()
  await r.frame(() => r.agent.got.some((o) => o.send?.method === "session/set_config_option"))
  assert.equal(r.agent.got.findLast((o) => o.send?.method === "session/set_config_option").send.params.value, "fast")

  const png = join(home, "shot.png")
  writeFileSync(png, Buffer.from("89504e470d0a1a0a", "hex"))
  await r.type("!ls " + png)
  await r.frame(() => r.agent.got.some((o) => o.send?.method === "_studio-agent/run"))
  assert.equal(r.agent.got.some((o) => o.send?.method === "session/prompt"), false)
  await r.close()
})

test("while the context is compacted a message waits in the input", async () => {
  const r = await opened()
  await r.type("/compact")
  await r.frame(() => r.agent.got.some((o) => o.send?.method === "_studio-agent/compact"))
  await r.type("next thing")
  await r.frame((f) => f.includes("wait for compacting context to finish"))
  await inputIs(r, "next thing")
  assert.equal(r.agent.got.some((o) => o.send?.method === "session/prompt"), false)
  await r.close()
})
