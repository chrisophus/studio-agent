// The program's link against the real agent and the scripted model of the
// web client's preview (internal/preview): both are built here with go, and
// the test is skipped where go is not. No screen: the test drives the shared
// client as the UI would.
import assert from "node:assert/strict"
import { execFileSync, spawn, type ChildProcess } from "node:child_process"
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { after, before, test } from "node:test"
import { connect, type Link } from "../src/link.ts"
import { agentLog, exitLine } from "../src/agentlog.ts"
import { listSessions } from "../src/list.ts"

const repo = new URL("../..", import.meta.url).pathname
const hasGo = (() => {
  try {
    execFileSync("go", ["version"], { stdio: "ignore" })
    return true
  } catch {
    return false
  }
})()

let dir = ""
let model: ChildProcess | undefined
let agent = ""

before(async () => {
  if (!hasGo) return
  dir = mkdtempSync(join(tmpdir(), "tui-e2e-"))
  execFileSync("go", ["build", "-o", dir + "/", "./cmd/studio-agent", "./internal/preview"], { cwd: repo, stdio: ["ignore", "ignore", "inherit"] })
  agent = join(dir, "studio-agent")
  // The scripted model says where it listens on its stderr.
  model = spawn(join(dir, "preview"), ["model", "-listen", "127.0.0.1:0"], { stdio: ["ignore", "ignore", "pipe"] })
  const url = await new Promise<string>((resolve, reject) => {
    let text = ""
    model!.stderr!.on("data", (d: Buffer) => {
      text += d
      const m = /the model is at (\S+)/.exec(text)
      if (m) resolve(m[1]!)
    })
    model!.on("exit", () => reject(new Error("the scripted model ended: " + text)))
  })
  const config = { mode: "interactive", confirm: "destructive", main: "strong", suggest: false, recap: false, tiers: { strong: { api: "anthropic", base_url: url, key_env: "PREVIEW_KEY", model: "claude-opus-5-5" } } }
  writeFileSync(join(dir, "config.json"), JSON.stringify(config))
  // The agents this test starts inherit these: no config or key of the user.
  Object.assign(process.env, { STUDIO_AGENT_HOME: join(dir, "home"), STUDIO_AGENT_CONFIG: join(dir, "config.json"), PREVIEW_KEY: "k", XDG_CONFIG_HOME: join(dir, "xdg") })
})

after(() => {
  model?.kill()
  if (dir) rmSync(dir, { recursive: true, force: true })
})

async function until(link: Link, what: string, ok: () => boolean, ms = 20000) {
  for (const end = Date.now() + ms; Date.now() < end; ) {
    if (ok()) return
    if (link.over()) throw new Error(`the agent ended waiting for ${what}: ${link.over()}\n${link.stderr()}`)
    await new Promise((r) => setTimeout(r, 25))
  }
  throw new Error("timed out waiting for " + what)
}

test("a new session on the real agent: a prompt, a permission question, the reply, the exit line", { skip: !hasGo && "go is not on PATH", timeout: 120000 }, async () => {
  const toy = join(dir, "toy")
  mkdirSync(join(toy, "old-exports"), { recursive: true })
  writeFileSync(join(toy, "old-exports", "march.csv"), "a,b\n")
  const log = agentLog({ file: true })
  const link = connect({ agent, args: [], cwd: toy, spawn: log.spawn, version: "test" })
  assert.equal(await link.started, undefined)
  const c = link.client
  await until(link, "the session", () => c.isOpen)
  const sid = link.session()
  assert.match(sid, /^\d{8}-\d{6}-[0-9a-f]+$/)

  // The preview's model removes old-exports/ for this prompt: rm -r is destructive, so it asks.
  c.submit("Clear out the old export files.")
  await until(link, "the question", () => c.main.waits)
  const q = c.main.list.findLast((e) => e.kind === "perm")
  assert.ok(q && q.kind === "perm")
  assert.match(q.what, /rm -r old-exports/)
  const allow = q.choices.find((o: { kind?: string }) => o.kind === "allow_once") as { optionId: string }
  c.answer(q.key, allow.optionId)
  await until(link, "the reply", () => !c.main.busy && !c.main.waits && c.main.list.some((e) => e.kind === "agent" && e.text.includes("is gone")))
  assert.equal(existsSync(join(toy, "old-exports")), false)

  // Leaving with stop: no other client, so the agent ends and the session is to be resumed.
  const left = await link.leave(true)
  assert.equal(exitLine(sid, left, { kept: false, died: !!link.over() }), `session: ${sid} (continue with -resume ${sid})`)
  log.close()

  // -list shows it, with its title, and no agent holds it any more.
  const lines = await listSessions({ agent, args: [], cwd: toy })
  const mine = lines.find((l) => l.startsWith(sid + "  "))
  assert.ok(mine, lines.join("\n"))
  assert.doesNotMatch(mine, /running, pid/)
})
