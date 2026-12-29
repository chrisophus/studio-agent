import { RGBA } from "@opentui/core"

// The colours follow the terminal. Text with no colour of its own is the
// terminal's own text colour (OpenTUI's default is white, which a light
// terminal does not show). The rest is one of three sets: for a dark or a
// light terminal when it says which it is, and the terminal's own sixteen
// colours when it does not.
export type Mode = "dark" | "light" | null
type Color = string | RGBA
type Palette = { dim: Color; rule: Color; accent: Color; ok: Color; bad: Color; warn: Color; work: Color; keyword: Color; cursor: string; userBg: Color | undefined }

const dark: Palette = { dim: "#7f848e", rule: "#3e4451", accent: "#61afef", ok: "#98c379", bad: "#e06c75", warn: "#e5c07b", work: "#ff8700", keyword: "#c678dd", cursor: "#d7dae0", userBg: "#2c313a" }
const light: Palette = { dim: "#6b7280", rule: "#c8ccd4", accent: "#0b62c4", ok: "#1a7f37", bad: "#c62828", warn: "#8a5a00", work: "#c25400", keyword: "#8250df", cursor: "#24292f", userBg: "#e6e9ef" }
// Not known: no background of our own, since the text on it could not be chosen.
// The cursor's colour is always sent to the terminal as a plain colour (the
// terminal's own text colour would go out as white), so it is a grey that
// shows on both.
const own: Palette = { dim: RGBA.fromIndex(8), rule: RGBA.fromIndex(8), accent: RGBA.fromIndex(4), ok: RGBA.fromIndex(2), bad: RGBA.fromIndex(1), warn: RGBA.fromIndex(3), work: RGBA.fromIndex(3), keyword: RGBA.fromIndex(5), cursor: "#808080", userBg: undefined }

export function palette(mode: Mode): Palette {
  return mode === "dark" ? dark : mode === "light" ? light : own
}

/** The colours in use. setMode changes them in place; a component reads them when it draws. */
export const color: Palette & { text: RGBA } = { ...own, text: RGBA.defaultForeground() }

export function setMode(mode: Mode) {
  Object.assign(color, palette(mode))
}

export function markdownStyles() {
  return {
    default: { fg: color.text },
    "markup.heading": { fg: color.accent, bold: true },
    "markup.strong": { bold: true },
    "markup.italic": { italic: true },
    "markup.raw": { fg: color.ok },
    "markup.link": { fg: color.accent, underline: true },
    "markup.link.url": { fg: color.accent, underline: true },
    "markup.list": { fg: color.accent },
    "markup.quote": { fg: color.dim },
    comment: { fg: color.dim },
    string: { fg: color.ok },
    number: { fg: color.warn },
    keyword: { fg: color.keyword },
    function: { fg: color.accent },
  }
}
