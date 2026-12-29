// The completion list above the input: commands after "/", files after "@".
import { TextAttributes } from "@opentui/core"
import { color } from "./theme.ts"

export type Item = { name: string; description?: string }

/** How many entries show at once. */
export const menuMax = 8

/** The entries that show, in a window that follows the chosen one, one line each. */
export function Menu({ items, pick, mark, width }: { items: Item[]; pick: number; mark: string; width: number }) {
  if (!items.length) return null
  const first = pick >= menuMax ? pick - menuMax + 1 : 0
  const shown = items.slice(first, first + menuMax)
  const w = Math.max(...items.map((c) => c.name.length))
  const cut = (s: string) => (s.length > width ? s.slice(0, Math.max(width - 1, 0)) + "…" : s)
  return (
    <box style={{ flexDirection: "column", flexShrink: 0, paddingLeft: 1 }}>
      {shown.map((c, i) => {
        const line = cut(mark + c.name + " ".repeat(w - c.name.length + 2) + (c.description ?? "").split("\n")[0])
        return first + i === pick ? (
          <text fg={color.text} key={first + i} attributes={TextAttributes.BOLD | TextAttributes.INVERSE} style={{ height: 1 }}>{line}</text>
        ) : (
          <text key={first + i} fg={color.dim} style={{ height: 1 }}>{line}</text>
        )
      })}
      {items.length > menuMax && <text fg={color.dim} style={{ height: 1 }}>{"… " + (items.length - menuMax) + " more"}</text>}
    </box>
  )
}
