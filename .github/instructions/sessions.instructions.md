---
description: Opening, resuming, loading and holding a session
applyTo: "internal/agent/held.go,internal/agent/agent.go,internal/acpserver/**,cmd/studio-agent/**,cmd/studio-agent-tui/resume.go"
---
A session that a live agent holds is refused by every entry point that opens
it to write, through `agent.LoadForWrite`. The error names the holder's pid and
the command that attaches to it (`studio-agent attach <id>`). Only read-only
callers may use `agent.Load`, and each is on the allow-list in
`internal/agent/load_guard_test.go` with a reason.

Read docs/design.md, section "Keeping the agent running". Check every caller
of the shared function, `cmd/` included, not only the one the diff touches.
A new entry point that opens a session for writing goes in the table in
`cmd/studio-agent/held_entries_test.go`.
