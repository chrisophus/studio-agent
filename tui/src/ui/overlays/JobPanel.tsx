// One background job: what it is, how it runs, and the end of its output,
// looked at again every second while open.
import { useEffect, useState } from "react"
import type { RGBA } from "@opentui/core"
import { useKeyboard, useTerminalDimensions } from "@opentui/react"
import { errText, secs, type Client } from "../../core.ts"
import { clean } from "../../text.ts"
import { color } from "../theme.ts"

export type Job = { id: number | string; name?: string; command?: string; watch?: string; state?: string; exit?: number; seconds?: number; draining?: boolean; log?: string; output?: string }

/** A shell that exited can still have a process holding its output open. */
export const jobActive = (j: Job): boolean => j.state === "running" || !!j.draining

/** The job's state in a few words. */
export function jobState(j: Job): string {
  let s = j.state === "exited" ? `exited ${j.exit ?? 0}` : (j.state ?? "")
  if (j.draining) s += ", a process it started still runs"
  return s
}

const refresh = 1000

export function JobPanel({ client, id, back, close }: { client: Client; id: number | string; back?: () => void; close: () => void }) {
  const { height } = useTerminalDimensions()
  const [job, setJob] = useState<Job | undefined>(() => client.jobs.find((j) => String(j.id) === String(id)))
  const [gone, setGone] = useState(false)
  const [error, setError] = useState("")
  const [said, setSaid] = useState("")
  useEffect(() => {
    let on = true
    let timer: ReturnType<typeof setTimeout> | undefined
    const look = async () => {
      try {
        const j = (await client.job(id)) as Job | undefined
        if (!on) return
        setError("")
        if (j) setJob(j)
        setGone(!j)
      } catch (e) {
        if (on) setError(errText(e))
      }
      // One second after each answer, so a slow agent is not asked twice at once.
      if (on) timer = setTimeout(look, refresh)
    }
    void look()
    return () => {
      on = false
      clearTimeout(timer)
    }
  }, [client, id])

  const runs = !!job && jobActive(job)
  useKeyboard((k) => {
    if (k.name === "left" && back) back()
    else if (k.name === "escape" || k.name === "return" || k.name === "space" || (k.ctrl && k.name === "c")) close()
    else if (k.name === "x" && runs) {
      client.stopJob(id).then(
        () => setSaid(`stopped job ${id}; the agent is told with your next message`),
        (e) => setSaid(`could not stop job ${id}: ${errText(e)}`),
      )
    }
  })

  const room = Math.min(Math.max(Math.floor(height / 2) - 8, 3), 20)
  const lines = clean(job?.output ?? "").trimEnd().split("\n")
  const has = lines.join("") !== ""
  const shown = lines.slice(-room)
  const field = (name: string, value: string, fg?: string | RGBA) => (
    <text fg={color.text} wrapMode="none" truncate>
      <span fg={color.dim}>{name.padEnd(9)}</span>
      <span fg={fg}>{value}</span>
    </text>
  )
  const stateColor = job?.state === "running" ? color.ok : job?.state === "exited" && job.exit ? color.bad : undefined
  return (
    <box style={{ border: true, borderStyle: "rounded", borderColor: color.warn, paddingLeft: 1, paddingRight: 1, flexShrink: 0 }}>
      <text fg={color.accent}><b>Job details</b></text>
      {field("Job:", String(id) + (job?.name ? ` (${job.name})` : ""))}
      {field("Status:", job ? jobState(job) : "", stateColor)}
      {field("Runtime:", job?.seconds !== undefined ? secs(job.seconds) : "")}
      {field("Command:", clean(job?.command ?? "").split("\n")[0] ?? "")}
      {job?.watch ? field("Watch:", clean(job.watch)) : null}
      {field("Log:", job?.log ?? "")}
      <box style={{ border: true, borderColor: color.rule, height: room + 2, paddingLeft: 1 }}>
        <text fg={color.dim} wrapMode="none" truncate>{has ? shown.join("\n") : ""}</text>
      </box>
      <text fg={color.dim}>{!has ? "no output yet" : shown.length < lines.length ? `Showing the last ${shown.length} of ${lines.length} lines (the whole output is in the log)` : `Showing ${lines.length} line${lines.length === 1 ? "" : "s"}`}</text>
      {gone && <text fg={color.bad}>{`the agent no longer has job ${id}`}</text>}
      {error !== "" && <text fg={color.bad}>{error}</text>}
      {said !== "" && <text fg={said.startsWith("could not") ? color.bad : color.ok}>{said}</text>}
      <text fg={color.dim} style={{ marginTop: 1 }}>{(back ? "← to go back · " : "") + "esc/enter/space to close" + (runs ? " · x to stop" : "")}</text>
    </box>
  )
}
