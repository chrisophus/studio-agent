import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react"
import { SyntaxStyle, type Renderable, type ScrollBoxRenderable } from "@opentui/core"
import { useKeyboard, useRenderer } from "@opentui/react"
import type { Link } from "../link.ts"
import { foldRows, type Entry } from "../core.ts"
import { shortDir } from "../text.ts"
import { callDirs, EntryView, FoldLine } from "./Entry.tsx"
import { cleanCopyBlock, copyBlocks, mergeCopy, type CopyBlock } from "../copy.ts"
import { archiveKey, CopyMode, entryKey } from "./CopyMode.tsx"
import { Question } from "./Question.tsx"
import { Activity } from "./Activity.tsx"
import { QuitBox, quitStops } from "./QuitBox.tsx"
import { Composer, type ComposerHandle } from "./Composer.tsx"
import { Overlay, type OverlayState } from "./Overlays.tsx"
import { run, type Ctx } from "../commands.ts"
import { useBackground } from "./hooks.ts"
import { color, markdownStyles, setMode, type Mode } from "./theme.ts"

type Copy = { sid: string; entries: readonly Entry[]; blocks: CopyBlock[]; loading: boolean; incomplete?: boolean; streaming: boolean; top: number; bottom: boolean }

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
  const [copy, setCopy] = useState<Copy>()
  const [folds, setFolds] = useState<ReadonlyMap<number, boolean>>(new Map())
  const [archives, setArchives] = useState<ReadonlySet<number>>(new Set())

  const v = client.cur
  const entries: readonly Entry[] = v ? v.entries : []
  const questions = entries.filter((e): e is Extract<Entry, { kind: "perm" }> => e.kind === "perm" && e.answer === undefined)
  const question = questions[0]
  const status = client.status
  const over = link.over()

  const toEnd = useCallback(() => {
    if (!copy) scroll.current?.scrollTo(scroll.current.scrollHeight)
  }, [copy])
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

  const active = !boxed && copy?.sid === v?.sid ? copy : undefined
  const copyOpen = !!active
  const shown = active?.entries ?? entries
  const rows = useMemo(() => foldRows(shown), [shown])
  const dirs = useMemo(() => callDirs(shown), [shown])
  const closeCopy = () => {
    if (active && scroll.current) scroll.current.scrollTo(active.bottom ? scroll.current.scrollHeight : active.top)
    setCopy(undefined)
  }
  useEffect(() => {
    if (!copyOpen) setCopy(undefined)
  }, [copyOpen])

  const openCopy = () => {
    if (!v) return
    const live = copyBlocks(entries)
    setFolds(new Map())
    setArchives(new Set())
    const initial = { sid: v.sid, entries, blocks: live, loading: !!client.caps.copyArchive && !over, streaming: v.busy, top: scroll.current?.scrollTop ?? 0, bottom: !scroll.current || scroll.current.scrollTop + scroll.current.viewport.height >= scroll.current.scrollHeight - 1 }
    setCopy(initial)
    if (!initial.loading) return
    // Do not move the cursor or replace a mark while the user navigates. The
    // archive is combined with the same snapshot of live entries captured on Esc.
    void client.copyArchive(v.sid).then((result) => {
      let history: CopyBlock[] = []
      for (const snapshot of result.snapshots ?? []) history = mergeCopy(history, snapshot.map((b) => cleanCopyBlock(typeof b === "string" ? { text: b } : b)).filter((b) => b.text))
      const blocks = history.length ? mergeCopy(history, live) : live
      setCopy((current) => current === initial ? { ...initial, blocks, loading: false, incomplete: result.incomplete } : current)
    }).catch(() => {
      setCopy((current) => current === initial ? { ...initial, loading: false, incomplete: true } : current)
    })
  }

  useKeyboard((k) => {
    if (boxed) return // the box on screen takes the keys
    const busy = !!client.cur?.busy
    if (k.ctrl && k.name === "c") {
      k.preventDefault()
      if (busy) client.stop()
      else if (copyOpen) closeCopy()
      else tryQuit()
    } else if (copyOpen) {
      return // copy mode takes the remaining keys
    } else if (k.ctrl && k.name === "d") {
      if (!(input.current?.text() ?? "")) tryQuit()
    } else if (k.name === "escape") {
      k.preventDefault()
      openCopy()
    } else if (k.ctrl && k.name === "o") setExpanded((x) => !x)
    else if (k.ctrl && k.name === "b") {
      k.preventDefault() // not also the input's cursor left
      // The jobs are main's: in a sub-agent's view it only pages up.
      if (busy && client.shown === client.sid) void client.background()
      else scroll.current?.scrollBy(-0.9, "viewport")
    } else if (k.name === "pageup") {
      k.preventDefault()
      scroll.current?.scrollBy(-0.9, "viewport")
    }
    else if (k.name === "pagedown" || (k.ctrl && k.name === "f")) {
      k.preventDefault()
      scroll.current?.scrollBy(0.9, "viewport")
    }
  })

  const reveal = (block: CopyBlock, i: number) => {
    if (block.entryId === undefined) setArchives((old) => new Set(old).add(i))
    else {
      const id = block.entryId
      const row = rows.find((r) => r.entry?.id === id || r.fold?.some((e) => e.id === id))
      if (row?.fold || row?.entry?.kind === "call" || row?.entry?.kind === "thought") setFolds((old) => new Map(old).set(id, true))
    }
  }
  const fold = (node: Renderable | undefined, key: string) => {
    let entry: Entry | undefined
    let group: Entry[] | undefined
    for (let n = node; n; n = n.parent as Renderable | undefined) {
      if (n.id.startsWith("entry-")) {
        // A Markdown reply's blocks are named "entry-<id>-block-<n>".
        entry = shown.find((e) => e.id === Number(/^entry-(\d+)/.exec(n!.id)?.[1]))
        if (entry) group = rows.find((r) => r.fold?.includes(entry!))?.fold
        break
      }
      if (n.id.startsWith("fold-")) {
        group = rows.find((r) => r.fold?.some((e) => e.id === Number(n!.id.slice(5))))?.fold
        break
      }
    }
    const foldable = (e: Entry) => e.folded || e.kind === "call" || e.kind === "thought"
    const all = key === "R" || key === "M"
    const ids = all ? shown.filter(foldable).map((e) => e.id) : entry && foldable(entry) ? [entry.id] : group?.map((e) => e.id) ?? []
    if (!ids.length) return
    const open = key === "o" || key === "R" || (key === "a" && !(folds.get(ids[0]!) ?? (group ? expanded : entry?.kind === "thought" || expanded)))
    setFolds((old) => {
      const next = new Map(old)
      for (const id of ids) next.set(id, open)
      return next
    })
    if (all && !entry && !group) return undefined
    const id = entry?.id ?? group?.[0]?.id
    return id === undefined ? undefined : open || !group ? [entryKey(id)] : group.map((e) => `fold-${e.id}`)
  }
  const drawEntry = (e: Entry, open: boolean, closed = false) => closed && e.kind === "thought"
    ? <FoldLine key={e.id} id={entryKey(e.id)} line="Thinking" />
    : <EntryView key={e.id} id={entryKey(e.id)} entry={e} open={open} closed={closed} style={style} cwd={client.cwd} live={e === shown.at(-1) && (active?.streaming ?? !!v?.busy)} where={dirs.get(e.id)} />
  const chips = client.chips
  const label = status.now.at(-1) ?? ""
  const details = !boxed && rows.some((r) => r.fold || r.entry?.kind === "call") ? (expanded ? "hide" : "show") : undefined
  const runningCommand = !!v?.busy && entries.some((e) => e.kind === "call" && !!e.command && e.status === "running")
  return (
    <box style={{ flexDirection: "column", height: "100%" }}>
      <scrollbox ref={scroll} id="conversation" stickyScroll={!copyOpen} stickyStart="bottom" style={{ flexGrow: 1, flexShrink: 1, contentOptions: { paddingLeft: 1, paddingRight: 1 } }}>
        {active?.blocks.map((b, i) => archives.has(i) && b.entryId === undefined
          ? <text key={archiveKey(i)} id={archiveKey(i)} fg={color.text} style={{ marginTop: 1 }}>{b.text}</text> : null)}
        {rows.flatMap((r) => {
          if (r.entry) {
            const override = active && folds.get(r.entry.id)
            return [drawEntry(r.entry, override ?? expanded, override === false)]
          }
          return foldRows(r.fold.map((e) => ((active && folds.get(e.id)) ?? expanded) ? { ...e, folded: false } : e)).map((piece) => piece.entry
            ? drawEntry(piece.entry, true)
            : <FoldLine key={"f" + piece.fold[0]!.id} id={"fold-" + piece.fold[0]!.id} line={piece.line} />)
        })}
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
      <Composer ctx={ctx} focused={!boxed && !copyOpen} handle={input} sent={toEnd} scroll={(n) => scroll.current?.scrollBy(n)} replacement={active &&
        <CopyMode scroll={scroll} blocks={active.blocks} loading={active.loading} incomplete={active.incomplete} close={closeCopy} reveal={reveal} fold={fold} />} />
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
