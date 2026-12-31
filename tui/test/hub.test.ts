import assert from "node:assert/strict"
import { test } from "node:test"
import { hubLine } from "../src/hub.ts"

const read = (line: unknown) => hubLine(JSON.stringify(line))

test("hub envelopes skip noise and malformed messages", () => {
  assert.equal(hubLine("not JSON"), undefined)
  for (const bad of [null, [], { notice: {} }, { hello: { upto: "1" } }, { msg: {} }, { seq: 1, msg: null }, { left: { viewers: "0" } }]) {
    assert.equal(read(bad), undefined)
  }
})

test("hub envelopes preserve ACP payloads and departure details", () => {
  const msg = { jsonrpc: "2.0", id: "c1", method: "session/prompt", params: { prompt: [{ type: "text", text: "hello" }] } }
  assert.deepEqual(read({ seq: 1, sent: true, msg }), { seq: 1, sent: true, msg })
  assert.deepEqual(read({ left: { stopped: false, viewers: 1, running: true } }), { left: { stopped: false, viewers: 1, running: true } })
  const error = { message: "no session", data: { sessionId: "missing" } }
  assert.deepEqual(read({ answer: "c1", msg: { error } }), { answer: "c1", error: undefined, msg: { error, result: undefined } })
})
