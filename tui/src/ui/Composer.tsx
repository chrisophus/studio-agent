// The input: what is typed, and what happens on enter.
import { useCallback, useEffect, useRef } from "react"
import type { TextareaRenderable } from "@opentui/core"
import { run, type Ctx } from "../commands.ts"
import { color } from "./theme.ts"

const inputKeys = [
  { name: "return", action: "submit" as const },
  { name: "return", shift: true, action: "newline" as const },
  { name: "return", meta: true, action: "newline" as const },
  { name: "j", ctrl: true, action: "newline" as const },
]

/** The handle App uses to reach the input. */
export type ComposerHandle = { text(): string; set(text: string): void }

export function Composer({ ctx, focused, handle, sent }: { ctx: Ctx; focused: boolean; handle: { current: ComposerHandle | null }; sent: () => void }) {
  const { link, client } = ctx
  const input = useRef<TextareaRenderable>(null)
  handle.current = {
    text: () => input.current?.plainText ?? "",
    set: (text) => {
      input.current?.setText(text)
      input.current?.gotoBufferEnd()
      link.draft = text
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
  const submit = useCallback(() => {
    const text = input.current?.plainText.trim() ?? ""
    if (!text) return
    const did = run(ctx, text)
    if (did === "kept") return
    if (did === "send") {
      if (!client.takes) {
        // The message is kept: enter again sends it.
        ctx.flash(link.over() ? "the agent has ended: your message was not sent" : client.cur?.over ? "this fork has ended; /main goes back" : "still connecting; your message is kept, press enter again in a moment")
        return
      }
      client.submit(text)
    }
    ctx.flash("")
    input.current?.clear()
    link.draft = ""
    sent()
  }, [ctx, client, link, sent])
  return (
    <box style={{ border: ["top", "bottom"], borderColor: color.rule, flexShrink: 0, maxHeight: 12 }} visible={focused}>
      <textarea
        ref={input}
        focused={focused}
        initialValue={link.draft}
        placeholder={client.placeholder + (client.takes ? " (enter sends, shift+enter or alt+enter adds a line)" : "")}
        keyBindings={inputKeys}
        onSubmit={submit}
        onContentChange={() => void (link.draft = input.current?.plainText ?? "")}
        wrapMode="word"
      />
    </box>
  )
}
