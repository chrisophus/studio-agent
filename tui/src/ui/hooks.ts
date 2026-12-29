// What goes on without a key being pressed: timers and the like.
import { useEffect, useRef } from "react"
import { useKeyboard } from "@opentui/react"
import type { Ctx } from "../commands.ts"

/**
 * When a recap is asked for: the person has been away (no key) this long,
 * looked at first this long after the main turn ended, then every poll until
 * until. Tests make them short.
 */
export const recapTiming = { away: 180_000, poll: 30_000, until: 270_000 }

/** Runs for as long as the app is on screen. */
export function useBackground(ctx: Ctx) {
  const { link } = ctx
  const lastKey = useRef(Date.now())
  // A recap that came while the person was away, shown when they are back.
  const kept = useRef<{ sid: string; text: string } | undefined>(undefined)
  const shownOnce = useRef(false)

  const showRecap = (text: string) => {
    const c = link.client
    let note = "recap: " + text
    if (!shownOnce.current) note += '  ("recap": false in the config turns these off)'
    shownOnce.current = true
    c.main.note(note)
    c.hooks.changed()
    c.hooks.jump()
  }

  useKeyboard(() => {
    lastKey.current = Date.now()
    const k = kept.current
    kept.current = undefined
    const c = link.client
    if (k && k.sid === c.sid && !c.main.busy) showRecap(k.text)
  })

  // /context, from the core, opens the report.
  useEffect(() => link.on("context", () => ctx.open({ kind: "context" })), [link, ctx])

  useEffect(() => {
    let sid = ""
    let wasBusy = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let gen = 0 // a turn that starts, or another session, drops what was under way
    const drop = () => {
      gen++
      clearTimeout(timer)
      timer = undefined
      kept.current = undefined
    }
    const ask = async (my: number, s: string) => {
      const c = link.client
      try {
        const r = await c.hooks.call("_studio-agent/recap", { sessionId: s, force: false })
        if (my !== gen || c.sid !== s || !r?.text || c.main.busy) return
        // A key since it was asked: they are back already.
        if (Date.now() - lastKey.current < recapTiming.away) showRecap(r.text)
        else kept.current = { sid: s, text: r.text }
      } catch {
        // Not asked for: nothing to say when it fails.
      }
    }
    const watch = (ended: number) => {
      const my = gen
      const s = sid
      const look = () => {
        if (my !== gen) return
        const now = Date.now()
        if (now - Math.max(lastKey.current, ended) >= recapTiming.away) return void ask(my, s)
        if (now - ended + recapTiming.poll <= recapTiming.until) timer = setTimeout(look, recapTiming.poll)
      }
      timer = setTimeout(look, recapTiming.away)
    }
    return link.subscribe(() => {
      const c = link.client
      const main = c.views.get(c.sid)
      const busy = !!main?.busy
      if (c.sid !== sid) {
        sid = c.sid
        wasBusy = busy
        drop()
        return
      }
      if (busy && !wasBusy) drop()
      if (!busy && wasBusy && c.caps.recap && main) {
        const last = main.entries[main.entries.length - 1]
        if (!(last?.kind === "note" && last.error)) watch(Date.now())
      }
      wasBusy = busy
    })
  }, [link])
}
