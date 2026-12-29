// What takes the place of the input for a while: lists, pickers, panels.
import type { Ctx } from "../commands.ts"

/** Which one is open, and what it shows. */
export type OverlayState = { kind: "none" }

export function Overlay(_props: { ctx: Ctx; state: OverlayState; close: () => void }) {
  return null
}
