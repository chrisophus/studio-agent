// The suggestion shown in the empty input, as in Claude Code: tab or right
// takes it, typing hides it until the input is empty again.
import { withTimeout } from "./files.ts"

/** Asks the agent for the message the user would likely type next; it answers {text}, empty with no good guess. */
export const suggestMethod = "_studio-agent/suggest"

// How many suggestions in a row may go unused before they are asked for only
// every other turn; using one asks every turn again.
const backoff = 5

export class Suggester {
  text = ""
  sid = ""
  gen = 0 // which request is current; a newer one or a new turn drops older answers
  ignored = 0 // shown and not used, in a row
  skip = false

  /**
   * Asks after a main turn that ended with the model's reply. shown is told
   * the answer, when show() still says it fits.
   */
  ask(sid: string, call: (method: string, params: unknown) => Promise<any>, show: () => boolean, shown: () => void) {
    const gen = ++this.gen
    if (this.ignored >= backoff) {
      this.skip = !this.skip
      if (this.skip) return
    }
    withTimeout(call(suggestMethod, { sessionId: sid }), 60_000).then(
      (r) => {
        const text = typeof r?.text === "string" ? r.text.trim() : ""
        if (gen !== this.gen || !text || !show()) return
        this.text = text
        this.sid = sid
        shown()
      },
      () => {},
    )
  }

  /** The suggestion for the session, or "". */
  for(sid: string) {
    return this.text && this.sid === sid ? this.text : ""
  }

  /** The suggestion is taken: it goes into the input. */
  accept(): string {
    const text = this.text
    this.text = ""
    this.ignored = 0
    this.skip = false
    return text
  }

  /** Takes the suggestion away, and any answer on its way; unused counts it as not used. */
  drop(unused: boolean) {
    this.gen++
    if (!this.text) return
    if (unused) this.ignored++
    this.text = ""
  }
}
