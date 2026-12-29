// What the person types that the program acts on itself: /commands of its
// own and ! lines. Anything else goes to the agent as a message.
import type { Link } from "./link.ts"
import type { Client } from "./core.ts"
import type { OverlayState } from "./ui/Overlays.tsx"

/** What a command can reach. */
export type Ctx = {
  link: Link
  client: Client
  /** Leaves; with stop the agent is not kept for this client. */
  quit(stop: boolean): void
  /** Leaves, asking first when something still runs. */
  tryQuit(): void
  /** Puts a list, picker or panel in place of the input. */
  open(o: OverlayState): void
  /** A line above the input, for what is not part of a conversation. */
  flash(text: string): void
  /** Replaces what is typed. */
  setInput(text: string): void
}

export type Command = { name: string; hint?: string; description: string }

/** The program's own commands, for the menu and /help. */
export function ownCommands(_client: Client): Command[] {
  return [{ name: "quit", description: "leave" }, { name: "exit", description: "leave" }]
}

/**
 * Acts on text that is the program's to act on. Returns "done" when it did
 * (the input is cleared), "kept" when it refused and the input stays, and
 * "send" for a message to the agent.
 */
export function run(ctx: Ctx, text: string): "done" | "kept" | "send" {
  if ((text === "/quit" || text === "/exit") && !ctx.client.cur?.fork) {
    ctx.tryQuit()
    return "done"
  }
  return "send"
}
