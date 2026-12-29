/** Text a command printed, without escape sequences and control characters. */
export const clean = (s: string) =>
  s
    // eslint-disable-next-line no-control-regex
    .replace(/\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|[@-Z\\-_])/g, "")
    .replace(/\r\n/g, "\n")
    .replace(/\t/g, "    ")
    // eslint-disable-next-line no-control-regex
    .replace(/[\x00-\x09\x0b-\x1f\x7f-\x9f]/g, "")

/** A directory as the status line names it: ~ for home, and its end when long. */
export function shortDir(dir: string, home = process.env.HOME ?? ""): string {
  let d = home && (dir === home || dir.startsWith(home + "/")) ? "~" + dir.slice(home.length) : dir
  const runes = [...d]
  if (runes.length > 40) d = "…" + runes.slice(-39).join("")
  return d
}

/**
 * A command that starts with "cd <dir> && " (or "; ") split into the
 * directory and the rest; dir is "" when it does not.
 */
export function splitCd(command: string): { dir: string; rest: string } {
  if (!command.startsWith("cd ")) return { dir: "", rest: command }
  const t = command.slice(3)
  for (const sep of [" && ", "; "]) {
    const at = t.indexOf(sep)
    if (at < 0) continue
    const d = t.slice(0, at)
    const r = t.slice(at + sep.length)
    if (d !== "" && !/[&;|]/.test(d) && r.trim() !== "") return { dir: d.replace(/^["']+|["']+$/g, ""), rest: r }
  }
  return { dir: "", rest: command }
}
