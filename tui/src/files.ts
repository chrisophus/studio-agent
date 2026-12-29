// "@" and part of a name completes a file of the session's directory. What
// goes into the message is the plain path: the agent reads the file itself.
import { opendir } from "node:fs/promises"
import { join } from "node:path"

/** Asks the agent for the files; it runs git in the session's box. */
export const filesMethod = "_studio-agent/files"
const maxFiles = 50_000
const maxMatches = 200
const fresh = 10_000

/**
 * What is typed after an "@" that starts the last word, when the cursor is at
 * the end of the text; undefined when no file is being named.
 */
export function fileTyped(text: string, atEnd: boolean): string | undefined {
  if (!atEnd) return undefined
  const word = text.slice(Math.max(text.lastIndexOf(" "), text.lastIndexOf("\t"), text.lastIndexOf("\n")) + 1)
  return word.startsWith("@") ? word.slice(1) : undefined
}

/** The text with the "@" word replaced by the path, quoted when it has a space. */
export function completeFile(text: string, typed: string, path: string): string {
  if (/[ \t]/.test(path)) path = '"' + path + '"'
  return text.slice(0, text.length - typed.length - 1) + path + " "
}

/**
 * The files under dir but the hidden ones, for when the agent has no list.
 * It runs no git: with --sandbox, commands can write the repository's
 * configuration, and a program it names would run outside the box.
 */
export async function walkFiles(dir: string, limit = 5000): Promise<string[]> {
  const until = Date.now() + limit
  const paths: string[] = []
  const walk = async (rel: string) => {
    let d
    try {
      d = await opendir(join(dir, rel))
    } catch {
      return
    }
    for await (const e of d) {
      if (paths.length >= maxFiles || Date.now() > until) break
      if (e.name.startsWith(".")) continue
      const p = rel ? rel + "/" + e.name : e.name
      if (e.isDirectory()) await walk(p)
      else paths.push(p)
    }
  }
  await walk("")
  return paths
}

/** The paths that match typed: by the start of the name, then anywhere in the name, then anywhere in the path; shorter first. */
export function rankFiles(paths: readonly string[], typed: string): string[] {
  const want = typed.toLowerCase()
  const ranked: string[][] = [[], [], []]
  for (const p of paths) {
    const low = p.toLowerCase()
    const name = low.slice(low.lastIndexOf("/") + 1)
    if (name.startsWith(want)) ranked[0]!.push(p)
    else if (name.includes(want)) ranked[1]!.push(p)
    else if (low.includes(want)) ranked[2]!.push(p)
  }
  return ranked.flatMap((ps) => ps.sort((a, b) => a.length - b.length)).slice(0, maxMatches)
}

/** The files of a directory, listed when "@" is typed and kept for a while. */
export class FileList {
  dir = ""
  at = 0
  loading = false
  paths: string[] = []
  private typed = ""
  private found: string[] | undefined

  /**
   * Lists the files of dir when the list is missing or old: from the agent,
   * or else by walking the directory. done is called when a new list is in.
   */
  load(dir: string, sid: string, call: (method: string, params: unknown) => Promise<any>, done: () => void) {
    if (!sid || this.loading || (this.dir === dir && Date.now() - this.at < fresh)) return
    this.loading = true
    const asked = withTimeout(call(filesMethod, { sessionId: sid }), 10_000)
      .then((r) => {
        if (!Array.isArray(r?.files)) throw new Error("no files")
        return r.files as string[]
      })
      .catch(() => walkFiles(dir))
    void asked.then((paths) => {
      Object.assign(this, { dir, at: Date.now(), loading: false, paths, found: undefined })
      done()
    })
  }

  /** The matches for typed, when the list is of dir. */
  matches(dir: string, typed: string): string[] {
    if (this.dir !== dir) return []
    if (this.found && this.typed === typed) return this.found
    this.typed = typed
    return (this.found = rankFiles(this.paths, typed))
  }
}

export function withTimeout<T>(p: Promise<T>, ms: number): Promise<T> {
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error("no answer in time")), ms)
    p.then(
      (v) => {
        clearTimeout(t)
        resolve(v)
      },
      (e) => {
        clearTimeout(t)
        reject(e)
      },
    )
  })
}
