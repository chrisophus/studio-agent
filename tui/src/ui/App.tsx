import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react"
import { SyntaxStyle, type ScrollBoxRenderable } from "@opentui/core"
import { useKeyboard, useRenderer } from "@opentui/react"
import type { Link } from "../link.ts"
import { foldRows, type Entry } from "../core.ts"
import { shortDir } from "../text.ts"
import { callDirs, EntryView, FoldLine } from "./Entry.tsx"
import { Question } from "./Question.tsx"
import { Activity } from "./Activity.tsx"
import { QuitBox, quitStops } from "./QuitBox.tsx"
import { Composer, type ComposerHandle } from "./Composer.tsx"
import { Overlay, type OverlayState } from "./Overlays.tsx"
import { jobActive } from "./overlays/JobPanel.tsx"
import { run, type Ctx } from "../commands.ts"
import { useBackground } from "./hooks.ts"
import { color, markdownStyles, setMode, type Mode } from "./theme.ts"

export type AppProps = { link: Link; quit: (stop: boolean) => void }

/** How much text the model has written in this conversation: the working line counts what a turn adds. */
function streamed(v: { entries: readonly { kind: string; text?: string }[] } | undefined): number {
  let n = 0
  for (const e of v?.entries ?? []) if (e.kind === "agent" || e.kind === "thought") n += (e.text ?? "").length
  return n
}

export function App({ link, quit }: AppProps) {
  useSyncExternalStore(link.subscribe, link.version)
  const client = link.client
  const renderer = useRenderer()
  // The terminal says when it goes light or dark. The colours change in place,
  // and the new style makes every entry draw again with them.
  const [mode, setModeNow] = useState<Mode>(() => {
    setMode(renderer.themeMode)
    return renderer.themeMode
  })
  useEffect(() => {
    const on = (m: Mode) => {
      setMode(m)
      setModeNow(m)
    }
    renderer.on("theme_mode", on)
    return () => void renderer.off("theme_mode", on)
  }, [renderer])
  const style = useMemo(() => SyntaxStyle.fromStyles(markdownStyles(), renderer.nativeScene), [renderer, mode])
  const scroll = useRef<ScrollBoxRenderable>(null)
  const input = useRef<ComposerHandle>(null)
  const [overlay, setOverlay] = useState<OverlayState>({ kind: "none" })
  const [expanded, setExpanded] = useState(false)
  const [quitting, setQuitting] = useState(false)
  const [flash, setFlash] = useState("")

  const v = client.cur
  const entries: readonly Entry[] = v ? v.entries : []
  const rows = useMemo(() => foldRows(entries), [entries])
  const dirs = useMemo(() => callDirs(entries), [entries])
  const questions = entries.filter((e): e is Extract<Entry, { kind: "perm" }> => e.kind === "perm" && e.answer === undefined)
  const question = questions[0]
  const status = client.status
  const over = link.over()

  const toEnd = useCallback(() => scroll.current?.scrollTo(scroll.current.scrollHeight), [])
  useEffect(() => link.on("jump", toEnd), [link, toEnd])
  useEffect(() => link.on("alert", setFlash), [link])

  const tryQuit = useCallback(() => {
    if (!client.isOpen || !quitStops(client).length) quit(true)
    else setQuitting(true)
  }, [client, quit])

  const ctx: Ctx = useMemo(
    () => ({ link, client, quit, tryQuit, open: setOverlay, flash: setFlash, setInput: (text: string) => input.current?.set(text) }),
    [link, client, quit, tryQuit],
  )
  useBackground(ctx)
  // The agent has no session (the one asked for could not be opened): offer the others.
  useEffect(() => link.on("pick", () => void run(ctx, "/resume all")), [link, ctx])
  const boxed = quitting || !!question || overlay.kind !== "none"

  useKeyboard((k) => {
    if (boxed) return // the box on screen takes the keys
    const busy = !!client.cur?.busy
    if (k.ctrl && k.name === "c") {
      if (busy) client.stop()
      else tryQuit()
    } else if (k.ctrl && k.name === "d") {
      if (!(input.current?.text() ?? "")) tryQuit()
    } else if (k.name === "escape") {
      if (busy) client.stop()
    } else if (k.ctrl && k.name === "o") setExpanded((x) => !x)
    else if (k.ctrl && k.name === "b") {
      k.preventDefault() // not also the input's cursor left
      // The jobs are main's: in a sub-agent's view it only pages up.
      if (busy && client.shown === client.sid) void client.background()
      else scroll.current?.scrollBy(-0.9, "viewport")
    } else if (k.name === "pageup") scroll.current?.scrollBy(-0.9, "viewport")
    else if (k.name === "pagedown" || (k.ctrl && k.name === "f")) {
      k.preventDefault()
      scroll.current?.scrollBy(0.9, "viewport")
    }
  })

  const chips = [
    ...client.chips.filter((c) => c.session),
    ...client.jobs.filter(jobActive).map((j) => ({ label: `job ${j.id}`, on: false, busy: true })),
  ]
  const last = entries[entries.length - 1]
  const label = status.now.at(-1) ?? ""
  const details = !boxed && rows.some((r) => r.fold || r.entry?.kind === "call") ? (expanded ? "hide" : "show") : undefined
  const runningCommand = !!v?.busy && entries.some((e) => e.kind === "call" && !!e.command && e.status === "running")
  return (
    <box style={{ flexDirection: "column", height: "100%" }}>
      <scrollbox ref={scroll} stickyScroll stickyStart="bottom" style={{ flexGrow: 1, flexShrink: 1, contentOptions: { paddingLeft: 1, paddingRight: 1 } }}>
        {rows.map((r) =>
          r.entry ? (
            <EntryView key={r.entry.id} entry={r.entry} open={expanded} style={style} cwd={client.cwd} live={r.entry === last && !!v?.busy} where={dirs.get(r.entry.id)} />
          ) : expanded ? (
            r.fold.map((e) => <EntryView key={e.id} entry={e} open style={style} cwd={client.cwd} where={dirs.get(e.id)} />)
          ) : (
            <FoldLine key={"f" + r.fold[0]!.id} line={r.line} />
          ),
        )}
        {over !== "" && <text fg={color.bad} style={{ marginTop: 1 }}>{"error: " + over + (link.stderr() ? "\n" + link.stderr().split("\n").slice(-8).join("\n") : "")}</text>}
      </scrollbox>
      <Activity key={client.sid} working={status.working} waits={!!question} label={label === "working…" && runningCommand ? "running command" : label} canStop={!boxed && !!v?.busy} canBackground={!boxed && runningCommand && v?.sid === client.sid} details={details} chars={streamed(v)} name={v && v.sid !== client.sid ? v.name : ""} />
      {flash !== "" && <text fg={color.warn} style={{ paddingLeft: 1, flexShrink: 0 }}>{flash}</text>}
      {quitting ? (
        <QuitBox client={client} quit={quit} close={() => setQuitting(false)} />
      ) : question ? (
        <Question key={question.id} question={question} more={questions.length - 1} answer={(id) => client.answer(question.key, id)} stop={() => client.stop()} />
      ) : overlay.kind !== "none" ? (
        <Overlay ctx={ctx} state={overlay} close={() => setOverlay({ kind: "none" })} />
      ) : null}
      <Composer ctx={ctx} focused={!boxed} handle={input} sent={toEnd} scroll={(n) => scroll.current?.scrollBy(n)} />
      <text fg={color.dim} wrapMode="none" truncate style={{ paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
        {[status.model, shortDir(client.cwd), status.numbers.length ? "context " + status.numbers.join(" · ") : ""].filter(Boolean).join(" · ")}
      </text>
      {chips.length > 0 && (
        <text fg={color.dim} style={{ paddingLeft: 1, flexShrink: 0 }}>
          {chips.map((c, i) => (
            <span key={i} fg={c.on ? color.accent : undefined}>{(i ? " · " : "") + c.label + (c.busy ? " ●" : "")}</span>
          ))}
        </text>
      )}
    </box>
  )
}
