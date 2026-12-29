// A file dragged into the terminal arrives as text: its path, which the
// terminal quotes ('...' or "..."), escapes (a\ b), leaves bare, or writes as
// a file:// URL. An image so dropped is sent with the message, so the model
// sees it, not just its name.
import { readFileSync, statSync } from "node:fs"
import { homedir } from "node:os"
import { basename, extname, isAbsolute, join } from "node:path"
import { fileURLToPath } from "node:url"

/**
 * The model takes images up to about 5 MB. The Go client scales a bigger one
 * down; that needs an image library this program does not have, so a bigger
 * one is not sent.
 */
export const maxImageBytes = 3_750_000

const imageTypes: Record<string, string> = { ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp" }

// Quoted strings, file URLs, and paths that start at / or ~/ and run to an unescaped space.
const pathRE = /'([^']+)'|"([^"]+)"|(file:\/\/\S+)|((?:~\/|\/)(?:\\.|[^\s'"\\])+)/g

/** The image files that text names, each once, in order. */
export function droppedImages(text: string): string[] {
  const out: string[] = []
  for (const m of text.matchAll(pathRE)) {
    let p: string
    if (m[1]) p = m[1]
    else if (m[2]) p = m[2]
    else if (m[3]) {
      try {
        p = fileURLToPath(m[3])
      } catch {
        continue
      }
    } else p = m[4]!.replace(/\\(.)/g, "$1").replace(/[.,;:!?)]+$/, "")
    if (p.startsWith("~/")) p = join(homedir(), p.slice(2))
    if (!imageTypes[extname(p).toLowerCase()]) continue
    const real = existing(p)
    if (real && !out.includes(real)) out.push(real)
  }
  return out
}

// p if it is a file; failing that, p with the narrow no-break space macOS
// puts before AM or PM in screenshot names, which a path typed or copied by
// hand has as a plain space.
function existing(p: string): string {
  if (!isAbsolute(p)) return ""
  for (const c of [p, p.replaceAll(" AM.", "\u202fAM.").replaceAll(" PM.", "\u202fPM.")]) {
    try {
      if (statSync(c).isFile()) return c
    } catch {
      // not there
    }
  }
  return ""
}

export type Image = { mimeType: string; data: string }

/** Reads the images to send: what was read, and a line to say for each one that was not. */
export function loadImages(paths: string[]): { images: Image[]; attached: string[]; notes: string[]; failed: string[] } {
  const r = { images: [] as Image[], attached: [] as string[], notes: [] as string[], failed: [] as string[] }
  for (const p of paths) {
    try {
      if (statSync(p).size > maxImageBytes) {
        r.notes.push("image not attached: " + basename(p) + " is too large")
        continue
      }
      r.images.push({ mimeType: imageTypes[extname(p).toLowerCase()]!, data: readFileSync(p).toString("base64") })
      r.attached.push(basename(p))
    } catch (e) {
      r.failed.push("[the client could not attach " + p + ": " + (e as Error).message + "]")
    }
  }
  return r
}
