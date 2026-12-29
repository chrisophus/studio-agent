// The app on a fake agent, for tests: what the agent says is written by the
// test, and what the app sent is read back.
import { createElement } from "react"
import { testRender } from "@opentui/react/test-utils"
import "../src/loader.ts"
import { connect } from "../src/link.ts"
import { fake } from "./fake.ts"

const { App } = await import("../src/ui/App.tsx" as string)

/** The app on a fake agent whose session is open. */
export async function rig(o: { resume?: string; width?: number; height?: number } = { resume: "s1" }) {
  const agent = fake()
  const link = connect({ agent: "studio-agent", args: [], cwd: "/work/toy", resume: o.resume, spawn: agent.spawn })
  const quits: boolean[] = []
  const t = await testRender(createElement(App, { link, quit: (stop: boolean) => void quits.push(stop) }), { width: o.width ?? 90, height: o.height ?? 30, exitOnCtrlC: false })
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

