// The program around the screen: flags, -mcp, -list, the terminal reports,
// the agent's stderr and the lines printed at exit.
import assert from "node:assert/strict"
import { execFile } from "node:child_process"
import { createHash } from "node:crypto"
import { mkdtempSync, readFileSync, writeFileSync, chmodSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { test } from "node:test"
import { promisify } from "node:util"
import { flagNotes, parseFlags, resumeFlags, yoloNote } from "../src/flags.ts"
import { connect } from "../src/link.ts"
import { acpMCP, mcpFlags, mcpJSON, mergeMCP, parseMCP } from "../src/mcp.ts"
import { listSessions, sessionLines } from "../src/list.ts"
import { agentLog, agentLogPath, configDir, exitLine, stderrTail, Tail } from "../src/agentlog.ts"
import { StatusReporter, stateOf, watch } from "../src/status.ts"
import { fake } from "./fake.ts"

const run = promisify(execFile)
const main = new URL("../src/main.ts", import.meta.url).pathname
const node = [process.execPath, "--experimental-ffi", "--disable-warning=ExperimentalWarning", main]
const tick = () => new Promise((r) => setTimeout(r, 20))

test("-mcp: the Go client's checks and error texts", () => {
  assert.deepEqual(parseMCP(' {"name":"fs","command":"mcp-fs","args":["-r"]} '), [{ name: "fs", command: "mcp-fs", args: ["-r"] }])
  assert.deepEqual(parseMCP('[{"name":"a","command":"x"},{"name":"b","url":"http://h"}]').map((s) => s.name), ["a", "b"])
  const bad: [string, string][] = [
    ["{", "not an MCP server in the config file's shape (a JSON object or list): "],
    ['"x"', "not an MCP server in the config file's shape (a JSON object or list): "],
    ['{"name":"a","args":"x","command":"c"}', "not an MCP server in the config file's shape (a JSON object or list): "],
    ['{"command":"x"}', "an MCP server needs a name without spaces"],
    ['{"name":"a b","command":"x"}', "an MCP server needs a name without spaces"],
    ['{"name":"a"}', "MCP server a: stdio needs a command"],
    ['{"name":"a","type":"http"}', "MCP server a: http needs a url"],
    ['{"name":"a","type":"sse","url":"u"}', 'MCP server a: type "sse" is not supported (stdio or http)'],
  ]
  for (const [v, want] of bad) assert.throws(() => parseMCP(v), (e: Error) => e.message.startsWith(want), v)
  assert.throws(() => mcpFlags(["{}"]), { message: 'invalid value "{}" for flag -mcp: an MCP server needs a name without spaces' })
})

test("-mcp: later ones win by name, in place, and become ACP's shape", () => {
  const s = mcpFlags(['[{"name":"a","command":"one"},{"name":"b","url":"http://b"}]', '{"name":"a","command":"two","env":[{"name":"K","value":"v"}]}', '{"name":"c","url":"http://c","headers":[{"name":"H","value":"1"}]}'])
  assert.deepEqual(s.map((x) => x.name + ":" + (x.command ?? x.url)), ["a:two", "b:http://b", "c:http://c"])
  assert.deepEqual(mergeMCP([], [{ name: "x", command: "1" }, { name: "x", command: "2" }]), [{ name: "x", command: "1" }])
  assert.deepEqual(acpMCP(s), [
    { name: "a", command: "two", args: [], env: [{ name: "K", value: "v" }] },
    { type: "http", name: "b", url: "http://b", headers: [] },
    { type: "http", name: "c", url: "http://c", headers: [{ name: "H", value: "1" }] },
  ])
  assert.equal(mcpJSON(s[0]!), '{"name":"a","command":"two","env":[{"name":"K","value":"v"}]}')
})

test("-mcp servers go with the session the program starts", async () => {
  const agent = fake()
  const link = connect({ agent: "studio-agent", args: [], cwd: "/w", spawn: agent.spawn, mcpServers: acpMCP(mcpFlags(['{"name":"fs","command":"mcp-fs"}'])) })
  await link.started
  agent.line({ hello: { hub: "h", upto: 1, does: 1 } })
  agent.entry({ jsonrpc: "2.0", id: "hub:initialize", method: "initialize", params: {} }, true)
  agent.entry({ jsonrpc: "2.0", id: "hub:initialize", result: {} })
  for (let i = 0; i < 100 && !agent.got.some((o) => o.send?.method === "session/new"); i++) await tick()
  assert.deepEqual(agent.got.find((o) => o.send?.method === "session/new").send.params.mcpServers, [{ name: "fs", command: "mcp-fs", args: [], env: [] }])
})

test("the flags that resume a session leave -yolo and -resume out", () => {
  const f = parseFlags(["-C", "x", "-tier", "cheap", "-agent", "/bin/sa", "-yolo", "--", "--sandbox"])
  assert.deepEqual(resumeFlags(f, "/abs/x", ['{"name":"a","command":"c"}']), ["-C", "/abs/x", "-tier", "cheap", "-mcp", '{"name":"a","command":"c"}', "-agent", "/bin/sa", "--", "--sandbox"])
})

test("version, and flag errors exit 2 with the usage", async () => {
  const pkg = JSON.parse(readFileSync(new URL("../package.json", import.meta.url), "utf8"))
  assert.equal((await run(node[0]!, [...node.slice(1), "version"])).stdout, `studio-agent-tui ${pkg.version} (typescript)\n`)
  const j = JSON.parse((await run(node[0]!, [...node.slice(1), "version", "-json"])).stdout)
  assert.deepEqual([j.version, j.runtime], [pkg.version, "typescript"])
  const e = await run(node[0]!, [...node.slice(1), "-mcp", '{"name":"a"}']).catch((e) => e)
  assert.equal(e.code, 2)
  assert.match(e.stderr, /^invalid value "\{\\"name\\":\\"a\\"\}" for flag -mcp: MCP server a: stdio needs a command\nusage: studio-agent-tui/)
  const nf = await run(node[0]!, [...node.slice(1), "-agent", "/no/such/agent"]).catch((e) => e)
  assert.equal(nf.code, 1)
  assert.match(nf.stderr, /^studio-agent-tui: studio-agent was not found: .*ENOENT.* \(install it, or name it with -agent\)\n$/)
})

test("-list: initialize, session/list, one line each, from studio-agent acp", async () => {
  assert.deepEqual(sessionLines([{ sessionId: "s2", updatedAt: "2026-12-29T07:00:24Z", title: "fix it", _meta: { agent: { pid: 77 } } }, { sessionId: "s1" }]), ["s2  2026-12-29T07:00:24Z  fix it (running, pid 77)", "s1  -  "])
  // A stand-in agent: answers by id, and notes how it was started.
  const dir = mkdtempSync(join(tmpdir(), "tui-list-"))
  const bin = join(dir, "agent")
  writeFileSync(bin, `#!/usr/bin/env node
require("fs").writeFileSync(${JSON.stringify(join(dir, "argv"))}, JSON.stringify(process.argv.slice(2)))
let buf = ""
process.stdin.on("data", (d) => {
  buf += d
  for (let i; (i = buf.indexOf("\\n")) >= 0; buf = buf.slice(i + 1)) {
    const m = JSON.parse(buf.slice(0, i))
    const result = m.method === "initialize" ? { protocolVersion: 1 } : { sessions: [{ sessionId: "b", updatedAt: "t2", title: "two" }, { sessionId: "a", title: "one" }] }
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: m.id, result }) + "\\n")
  }
})
`)
  chmodSync(bin, 0o755)
  assert.deepEqual(await listSessions({ agent: bin, args: ["--sandbox"], cwd: dir }), ["b  t2  two", "a  -  one"])
  assert.deepEqual(JSON.parse(readFileSync(join(dir, "argv"), "utf8")), ["acp", "--sandbox"])
  // One that fails says why, with the end of its stderr.
  writeFileSync(bin, "#!/bin/sh\necho 'config: bad tier' >&2\nexit 3\n")
  const log = agentLog({ file: false })
  await assert.rejects(listSessions({ agent: bin, args: [], cwd: dir, spawn: log.spawn, detail: log.detail }), { message: "the agent ended before it answered\nconfig: bad tier" })
})

test("OSC 7501 and 7577: Go's bytes, on change only, and withdrawn at the end", () => {
  const out: string[] = []
  const r = new StatusReporter((s) => void out.push(s), { token: "tok", argv: ["/bin/tui", "-C", "/w"], cwd: "/w", pid: 42, now: () => 1700000000999 })
  r.set("working")
  r.set("working")
  r.set("blocked", "permission")
  r.announce("s1")
  r.announce("s1")
  r.leave()
  const b64 = (s: string) => Buffer.from(s).toString("base64")
  const body = `pid=42:time=1700000000:argv=${["/bin/tui", "-C", "/w", "-resume", "s1"].map(b64).join(",")}:cwd=${b64("/w")}`
  const sha = (s: string) => createHash("sha256").update(s).digest("hex")
  assert.deepEqual(out, [
    "\x1b]7501;state=working:app=studio-agent\x1b\\",
    "\x1b]7501;state=blocked:app=studio-agent:kind=permission\x1b\\",
    `\x1b]7577;${body}:mac=${sha(body + ":tok")}\x1b\\`,
    "\x1b]7501;state=clear:app=studio-agent\x1b\\",
    `\x1b]7577;pid=42:time=1700000000:clear=1:mac=${sha("pid=42:time=1700000000:clear=1:tok")}\x1b\\`,
  ])
})

test("the reported state follows the session: working, blocked, done, error", async () => {
  const agent = fake()
  const link = connect({ agent: "studio-agent", args: [], cwd: "/work/toy", resume: "s1", spawn: agent.spawn })
  const out: string[] = []
  const announced: string[] = []
  const r = new StatusReporter((s) => void (s.startsWith("\x1b]7577;") ? announced : out).push(s.replace(/^\x1b\]7501;state=([^:]*):app=studio-agent(:kind=\w+)?\x1b\\$/, "$1$2")), { token: "t", argv: ["tui"], cwd: "/work/toy", pid: 1, now: () => 0 })
  watch(link, r)
  await link.started
  agent.open()
  const until = async (want: string) => {
    for (let i = 0; i < 100 && out.at(-1) !== want; i++) await tick()
    assert.equal(out.at(-1), want, out.join(" "))
  }
  for (let i = 0; i < 100 && !link.client.isOpen; i++) await tick()
  await tick()
  assert.equal(out.at(-1), "idle")
  assert.equal(announced.length, 1, "the session is announced once open")
  link.client.submit("go")
  await until("working")
  agent.entry({ jsonrpc: "2.0", id: 9, method: "session/request_permission", params: { sessionId: "s1", toolCall: { toolCallId: "c", title: "rm" }, options: [{ optionId: "y", name: "Allow", kind: "allow_once" }] } })
  await until("blocked:kind=permission")
  agent.entry({ jsonrpc: "2.0", id: 9, result: { outcome: { outcome: "selected", optionId: "y" } } }, true)
  await until("working")
  agent.answer("session/prompt", { stopReason: "end_turn" })
  await until("done")
  link.client.submit("again")
  await until("working")
  agent.answer("session/prompt", undefined, { code: -32000, message: "the model failed" })
  await until("error")
  assert.deepEqual(stateOf(link, false, "error"), ["error", ""])
  agent.exit()
})

test("-C that differs is told once the resumed session is open; -yolo in each new session", async () => {
  const agent = fake()
  const link = connect({ agent: "studio-agent", args: [], cwd: "/else", resume: "s1", spawn: agent.spawn })
  flagNotes(link, parseFlags(["-C", "/else", "-resume", "s1"]), "/else")
  await link.started
  agent.open()
  for (let i = 0; i < 100 && !link.client.isOpen; i++) await tick()
  await tick()
  const notes = () => link.client.main.list.filter((e: any) => e.kind === "note").map((e: any) => e.text)
  assert.deepEqual(notes(), ["-C /else is ignored: the session keeps its own directory, /work/toy"])

  const a2 = fake()
  const l2 = connect({ agent: "studio-agent", args: [], cwd: "/w", spawn: a2.spawn, newMeta: { confirm: "off", mode: "interactive" } })
  flagNotes(l2, parseFlags(["-yolo"]), "/w")
  await l2.started
  a2.line({ hello: { hub: "h", upto: 1, does: 1 } })
  a2.entry({ jsonrpc: "2.0", id: "hub:initialize", method: "initialize", params: {} }, true)
  a2.entry({ jsonrpc: "2.0", id: "hub:initialize", result: {} })
  for (let i = 0; i < 100 && !a2.got.some((o) => o.send?.method === "session/new"); i++) await tick()
  assert.equal(a2.got.find((o) => o.send?.method === "session/new").send.params._meta.confirm, "off")
  a2.answer("session/new", { sessionId: "n1" })
  for (let i = 0; i < 100 && !l2.client.isOpen; i++) await tick()
  await tick()
  assert.deepEqual(l2.client.main.list.filter((e: any) => e.kind === "note").map((e: any) => e.text), [yoloNote])
})

test("the agent's stderr: the last 8 lines, the log file named when cut", async () => {
  assert.equal(stderrTail("a\nb\n", "/l"), "a\nb")
  const ten = Array.from({ length: 10 }, (_, i) => "line " + i).join("\n")
  assert.equal(stderrTail(ten, "/l"), ten.split("\n").slice(2).join("\n") + "\n(cut; the whole of it is in /l)")
  const t = new Tail()
  t.write(Buffer.from("x".repeat(9000) + "\nend\n"))
  assert.deepEqual([t.text(), t.dropped], ["end\n", true])
  assert.equal(configDir({ HOME: "/h" }, "linux"), "/h/.config")
  assert.equal(configDir({ HOME: "/h", XDG_CONFIG_HOME: "/x" }, "linux"), "/x")
  assert.equal(configDir({ HOME: "/h" }, "darwin"), "/h/Library/Application Support")

  // The log is the last run's: a run empties it, and keeps every agent's stderr.
  const home = mkdtempSync(join(tmpdir(), "tui-log-"))
  const env = { ...process.env, XDG_CONFIG_HOME: home, STUDIO_AGENT_HOME: join(home, "state") }
  assert.equal(agentLogPath(env), join(home, "studio-agent", "tui-agent.log"))
  writeFileSync(join(home, "x"), "")
  const log = agentLog({ file: true, env })
  const kid = log.spawn("sh", ["-c", "for i in 1 2 3 4 5 6 7 8 9 10; do echo err $i >&2; done"], { stdio: ["pipe", "pipe", "pipe"] })
  await new Promise((r) => kid.on("close", r))
  assert.equal(await log.detail(true), [3, 4, 5, 6, 7, 8, 9, 10].map((i) => "err " + i).join("\n") + `\n(cut; the whole of it is in ${log.path})`)
  log.close()
  assert.equal(readFileSync(log.path, "utf8").split("\n").length, 11)
})

test("the exit lines are the Go client's", () => {
  assert.equal(exitLine("", undefined, { kept: false, died: false }), "")
  assert.equal(exitLine("s", undefined, { kept: false, died: false }), "session: s (continue with -resume s)")
  assert.equal(exitLine("s", { pid: 9, viewers: 0 }, { kept: false, died: true }), "session: s (continue with -resume s)")
  assert.equal(exitLine("s", { pid: 9, viewers: 0 }, { kept: true, died: false }), "session: s, still running (pid 9): -resume s joins it, `studio-agent stop s` ends it")
  assert.equal(exitLine("s", { pid: 9, running: true }, { kept: false, died: false }), "session: s, the agent (pid 9) finishes what still runs and then ends: -resume s joins it until then, `studio-agent stop s` ends it now")
  assert.equal(exitLine("s", { pid: 9, viewers: 2 }, { kept: false, died: false }), "session: s, still running for 2 other client(s) (pid 9), which keeps it: -resume s joins it, `studio-agent stop s` ends it")
  assert.equal(exitLine("s", { stopped: true }, { kept: false, died: false }), "session: s (continue with -resume s)")
})

test("a bare word among the flags is refused: the agent would take it for a session", () => {
  assert.throws(() => parseFlags(["-C", "/x", "version"]), /unexpected argument "version"/)
  assert.deepEqual(parseFlags(["--", "--sandbox"]).rest, ["--sandbox"])
})
