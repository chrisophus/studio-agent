// Up and down in a one-row input walk the messages sent before, as in a
// shell. They are kept in a file so the next run has them too; the Go client
// keeps the same file, so both share it.
import { appendFileSync, mkdirSync, readFileSync } from "node:fs"
import { homedir } from "node:os"
import { dirname, join } from "node:path"

const historyMax = 500

/** Where programs keep their settings, as Go's os.UserConfigDir says. */
export function configDir(): string {
  if (process.platform === "darwin") return join(homedir(), "Library", "Application Support")
  return process.env.XDG_CONFIG_HOME || join(homedir(), ".config")
}

export function historyFile(): string {
  return join(configDir(), "studio-agent", "tui-history")
}

export class History {
  sent: string[] = []
  pos = 0 // index into sent while walking; sent.length when not
  draft = "" // what was typed before the walk began
  file: string

  constructor(file: string) {
    this.file = file
    try {
      for (const line of readFileSync(file, "utf8").split("\n")) {
        try {
          const s = JSON.parse(line)
          if (typeof s === "string" && s) this.sent.push(s)
        } catch {
          // a bad line is skipped
        }
      }
    } catch {
      // no file yet
    }
    this.sent = this.sent.slice(-historyMax)
    this.pos = this.sent.length
  }

  /** Records a sent message (not a repeat of the last) and ends the walk. */
  add(text: string) {
    this.draft = ""
    text = text.trim()
    if (text && this.sent[this.sent.length - 1] !== text) {
      this.sent = [...this.sent, text].slice(-historyMax)
      try {
        mkdirSync(dirname(this.file), { recursive: true, mode: 0o700 })
        appendFileSync(this.file, JSON.stringify(text) + "\n", { mode: 0o600 })
      } catch {
        // history is a convenience: a file that cannot be written is let be
      }
    }
    this.pos = this.sent.length
  }

  browsing() {
    return this.pos < this.sent.length
  }

  /** The input still holds the entry walked to. */
  recalled(value: string) {
    return this.browsing() && value === this.sent[this.pos]
  }

  /** What the input becomes on up or down; undefined when the key is not used. */
  walk(key: "up" | "down", value: string): string | undefined {
    if (key === "up") {
      if (!this.sent.length) return undefined
      if (this.pos === 0) return value // at the oldest: keep the key, change nothing
      if (!this.browsing()) this.draft = value
      this.pos--
      return this.sent[this.pos]
    }
    if (!this.browsing()) return undefined
    this.pos++
    if (this.pos >= this.sent.length) {
      this.pos = this.sent.length
      return this.draft
    }
    return this.sent[this.pos]
  }
}

let shared: History | undefined

/** The program's history, read once. */
export function history(): History {
  return (shared ??= new History(historyFile()))
}
