// The input: what is typed, the completion list above it, and what happens on
// enter and on the keys that walk history or take a queued message back.
import { useCallback, useEffect, useRef, useState } from "react"
import type { KeyEvent, TextareaRenderable } from "@opentui/core"
import { useTerminalDimensions } from "@opentui/react"
import { ownCommands, run, type Ctx } from "../commands.ts"
import type { Client } from "../core.ts"
import { history } from "../history.ts"
import { completeFile, fileTyped, FileList } from "../files.ts"
import { droppedImages, loadImages } from "../images.ts"
import { Suggester } from "../suggest.ts"
import { Menu, type Item } from "./Menu.tsx"
import { color } from "./theme.ts"

const inputKeys = [
  { name: "return", action: "submit" as const },
  { name: "return", shift: true, action: "newline" as const },
  { name: "return", meta: true, action: "newline" as const },
  { name: "j", ctrl: true, action: "newline" as const },
]

/** The handle App uses to reach the input. */
export type ComposerHandle = { text(): string; set(text: string): void }

/** The program's commands and the agent's skills that match what follows "/": those that start with it first. */
export function slashItems(client: Client, typed: string): Item[] {
  const want = typed.toLowerCase()
  const all: Item[] = [...ownCommands(client), ...client.skills.map((s) => ({ name: s.name, description: s.description }))]
  const starts = all.filter((c) => c.name.toLowerCase().startsWith(want))
  return [...starts, ...all.filter((c) => !c.name.toLowerCase().startsWith(want) && c.name.toLowerCase().includes(want))]
}

export function Composer({ ctx, focused, handle, sent, scroll }: { ctx: Ctx; focused: boolean; handle: { current: ComposerHandle | null }; sent: () => void; scroll?: (lines: number) => void }) {
  const { link, client } = ctx
  const input = useRef<TextareaRenderable>(null)
  const dims = useTerminalDimensions()
  const files = useRef(new FileList()).current
  const sugg = useRef(new Suggester()).current
  const asked = useRef(new Set<string>()).current // steers already asked back
  const [, redraw] = useState(0)
  const [state, setState] = useState({ text: link.draft, atEnd: true, rows: 1 })
  const [pick, setPick] = useState(-1)
  const maxRows = Math.max(1, Math.min(10, Math.floor(dims.height / 3)))

  // What the textarea holds now, read again after each change.
  const sync = useCallback(() => {
    const ta = input.current
    if (!ta) return
    const text = ta.plainText
    const atEnd = ta.editBuffer.cellOffsetToStringIndex(ta.cursorOffset) >= text.length
    const rows = Math.max(1, ta.editorView.getTotalVirtualLineCount())
    setState((s) => (s.text === text && s.atEnd === atEnd && s.rows === rows ? s : { text, atEnd, rows }))
  }, [])

  handle.current = {
    text: () => input.current?.plainText ?? "",
    set: (text) => {
      input.current?.setText(text)
      input.current?.gotoBufferEnd()
      link.draft = text
      sync()
    },
  }
  useEffect(() => void input.current?.gotoBufferEnd(), []) // after a reload, go on typing at the end
  useEffect(
    () =>
      link.on("restore", (text) => {
        const have = input.current?.plainText ?? ""
        handle.current?.set(have ? text + "\n" + have : text)
      }),
    [link, handle],
  )

  // A main turn that ended with the model's reply may bring a suggestion of
  // what to type next. A turn that starts or another session drops it.
  useEffect(() => {
    let busy = false
    let sid = ""
    return link.subscribe(() => {
      const c = link.client
      const main = c.sid ? c.views.get(c.sid) : undefined
      const now = !!main?.busy
      const was = busy
      busy = now
      if (c.sid !== sid) {
        sid = c.sid
        sugg.drop(false)
        redraw((n) => n + 1)
        return
      }
      if (!c.live || !main) return // a log being read again holds old turns
      if (now && !was) {
        sugg.drop(false)
        redraw((n) => n + 1)
      } else if (!now && was) {
        const last = main.entries[main.entries.length - 1]
        const empty = () => !(input.current?.plainText ?? "")
        // A note last says the turn was stopped or failed.
        if (!c.caps.suggest || c.shown !== c.sid || !empty() || last?.kind === "note") {
          sugg.gen++
          return
        }
        sugg.ask(
          c.sid,
          c.hooks.call,
          () => c.sid === sid && !main.busy && c.shown === c.sid && empty(),
          () => redraw((n) => n + 1),
        )
      }
    })
  }, [link, sugg])

  // The completion list for what is typed: files after "@", commands after "/".
  const menu = (text: string, atEnd: boolean): { items: Item[]; mark: string; typed?: string } => {
    const typed = fileTyped(text, atEnd)
    if (typed !== undefined) return { items: files.matches(client.cwd, typed).map((name) => ({ name })), mark: "@", typed }
    if (/^\/\S*$/.test(text)) return { items: slashItems(client, text.slice(1)), mark: "/" }
    // The values of /model and /effort, by what is typed of one.
    const arg = /^\/(model|effort) (\S*)$/.exec(text)
    const main = client.sid ? client.views.get(client.sid) : undefined
    const opt = arg && main?.options.find((o: { id: string }) => o.id === arg[1])
    if (arg && opt) {
      const items = (opt.options ?? [])
        .filter((o: { value: string; name: string }) => (o.value + " " + o.name).toLowerCase().includes(arg[2]!.toLowerCase()))
        .map((o: { value: string; name: string }) => ({ name: arg[1] + " " + o.value, description: o.name === o.value ? "" : o.name }))
      // Nothing more to offer once the one value is typed out.
      if (items.length === 1 && items[0]!.name === text.slice(1)) return { items: [], mark: "/" }
      return { items, mark: "/" }
    }
    return { items: [], mark: "/" }
  }
  const shown = menu(state.text, state.atEnd)
  useEffect(() => {
    if (shown.typed !== undefined) files.load(client.cwd, client.sid, client.hooks.call, () => redraw((n) => n + 1))
  })

  const complete = (name: string, typed: string | undefined, space: boolean) => {
    const text = input.current?.plainText ?? ""
    let next = typed !== undefined ? completeFile(text, typed, name) : "/" + name
    if (space && !next.endsWith(" ")) next += " "
    handle.current?.set(next)
    setPick(-1)
  }

  const onKey = (k: KeyEvent) => {
    const ta = input.current
    if (!focused || !ta) return
    const text = ta.plainText
    const atEnd = ta.editBuffer.cellOffsetToStringIndex(ta.cursorOffset) >= text.length
    const m = menu(text, atEnd)
    const plain = !k.ctrl && !k.meta && !k.shift && !k.super
    const sug = client.shown === client.sid ? sugg.for(client.sid) : ""
    const take = () => k.preventDefault()

    if (plain && (k.name === "tab" || k.name === "right") && !text && sug) {
      take()
      handle.current?.set(sugg.accept())
      return
    }
    if (plain && k.name === "return" && pick >= 0 && pick < m.items.length) {
      take()
      complete(m.items[pick]!.name, m.typed, true)
      return
    }
    if (plain && (k.name === "tab" || k.name === "up" || k.name === "down")) {
      if (m.items.length) {
        take()
        choose(k.name, m, text)
        return
      }
      if (k.name === "tab") return take()
      // Up on the input's first row takes back every message that waits for the model.
      const v = client.cur
      if (k.name === "up" && ta.logicalCursor.row === 0 && v) {
        const queued = v.entries.filter((e) => e.kind === "user" && e.steer === "queued" && e.steerId && !asked.has(e.steerId))
        if (queued.length) {
          take()
          // Newest first: each comes back above what the input holds, so the oldest ends on top.
          for (const e of queued.reverse()) {
            const id = (e as { steerId: string }).steerId
            asked.add(id)
            client.unsteer(v.sid, id)
          }
          return
        }
      }
      // With one row typed the arrows have no cursor to move: they walk the
      // messages sent before, and down from an empty input opens the agents.
      const hist = history()
      if (hist.recalled(text) || (!text.includes("\n") && ta.editorView.getTotalVirtualLineCount() <= 1)) {
        take()
        const next = hist.walk(k.name, text)
        if (next !== undefined) handle.current?.set(next)
        // Only with something to list: else each press would add a note that there is none.
        else if (k.name === "down" && !text && (client.jobs.length || client.subs.some((s) => !client.views.get(s.sessionId)?.over))) run(ctx, "/agents")
        // Arrows the input has no use for move the conversation by a line.
        else scroll?.(k.name === "up" ? -1 : 1)
        return
      }
    }
    // At the edge of a line, ctrl+u and ctrl+k take the line break too, so
    // pressing on clears a pasted block.
    if (k.ctrl && !k.meta && k.name === "u") {
      const c = ta.logicalCursor
      if (c.col === 0 && c.row > 0) {
        take()
        ta.deleteCharBackward()
      }
    } else if (k.ctrl && !k.meta && k.name === "k") {
      const c = ta.logicalCursor
      if (c.row < ta.lineCount - 1 && ta.editBuffer.getEOL().col === c.col) {
        take()
        ta.deleteChar()
      }
    }
    if (pick !== -1) setPick(-1)
  }

  // tab, up and down while the list shows.
  const choose = (key: string, m: { items: Item[]; typed?: string }, text: string) => {
    const n = m.items.length
    if (key === "up") return setPick(pick <= 0 ? n - 1 : pick - 1)
    if (key === "down") return setPick((pick + 1) % n)
    if (pick >= 0 && pick < n) return complete(m.items[pick]!.name, m.typed, false)
    if (m.typed !== undefined) return complete(m.items[0]!.name, m.typed, false)
    let prefix = m.items[0]!.name
    for (const c of m.items.slice(1)) while (!c.name.startsWith(prefix)) prefix = prefix.slice(0, -1)
    // Matches can be anywhere in a name, so the common prefix may not extend
    // what is typed; then the typed text stays.
    if (n === 1 || prefix.toLowerCase().startsWith(text.slice(1).toLowerCase())) handle.current?.set("/" + prefix)
    setPick(-1)
  }

  const submit = useCallback(() => {
    const text = input.current?.plainText.trim() ?? ""
    if (!text) return
    ctx.flash("") // what the command says replaces what was said before
    const did = run(ctx, text)
    if (did === "kept") return
    if (did === "send") {
      // A step of the client's own (compacting, undoing) has the session: the message waits here.
      const at = client.cur
      if (client.takes && at && !at.busy && at.phase) return void ctx.flash("wait for " + at.phase + " to finish")
      if (!client.takes) {
        // The message is kept: enter again sends it.
        ctx.flash(link.over() ? "the agent has ended: your message was not sent" : client.cur?.over ? "this fork has ended; /main goes back" : "still connecting; your message is kept, press enter again in a moment")
        return
      }
      const im = loadImages(/^[/!]/.test(text) ? [] : droppedImages(text)) // a command's paths are its arguments
      // The text goes as typed: the paths stay in it.
      client.submit([text, ...im.failed].join("\n\n"), im.images)
      for (const name of im.attached) client.cur?.note("image attached: " + name)
      for (const note of im.notes) client.cur?.note(note)
    }
    history().add(text)
    sugg.drop(!text.startsWith("/"))
    input.current?.clear()
    link.draft = ""
    sync()
    sent()
  }, [ctx, client, link, sent, sugg, sync])

  const sug = client.shown === client.sid ? sugg.for(client.sid) : ""
  return (
    <box style={{ flexDirection: "column", flexShrink: 0 }} visible={focused}>
      <Menu items={shown.items} pick={pick} mark={shown.mark} width={Math.max(dims.width - 2, 20)} />
      <box style={{ border: ["top", "bottom"], borderColor: color.rule, flexShrink: 0 }}>
        <textarea
          ref={input}
          focused={focused}
          initialValue={link.draft}
          placeholder={sug ? sug + "   (tab to use)" : client.placeholder + (client.takes ? " (enter sends, shift+enter or alt+enter adds a line)" : "")}
          keyBindings={inputKeys}
          onSubmit={submit}
          onKeyDown={onKey}
          onContentChange={() => {
            link.draft = input.current?.plainText ?? ""
            setPick(-1)
            sync()
          }}
          onCursorChange={sync}
          wrapMode="word"
          textColor={color.text}
          focusedTextColor={color.text}
          cursorColor={color.cursor}
          placeholderColor={color.dim}
          style={{ height: Math.min(state.rows, maxRows) }}
        />
      </box>
    </box>
  )
}
