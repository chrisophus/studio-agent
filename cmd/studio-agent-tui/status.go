package main

import (
	"io"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/mattn/go-isatty"
)

// A terminal that understands OSC 7501, the Program Status Protocol (Herdr
// reads it), is told what the agent is doing: working, blocked on a
// question, done, idle or in error. Programs that do not speak it ignore the
// sequence. See https://github.com/herdrdev/herdr-core (schema/README.md).

// statusReporter writes a status report each time the state changes.
type statusReporter struct {
	w    io.Writer
	last string
}

// newStatusReporter reports to w, or to nothing when w is not a terminal or
// STUDIO_AGENT_STATUS=0.
func newStatusReporter(f *os.File) *statusReporter {
	if os.Getenv("STUDIO_AGENT_STATUS") == "0" || !isatty.IsTerminal(f.Fd()) {
		return nil
	}
	return &statusReporter{w: f}
}

// set reports state ("idle", "working", "done", "blocked", "error", "clear")
// and, for blocked, the kind of question, unless it is already the last one.
func (r *statusReporter) set(state, kind string) {
	if r == nil || r.w == nil {
		return
	}
	s := state
	if kind != "" {
		s += ":kind=" + kind
	}
	if s == r.last {
		return
	}
	r.last = s
	_, _ = io.WriteString(r.w, "\x1b]7501;state="+state+":app=studio-agent"+kindField(kind)+"\x1b\\")
}

func kindField(kind string) string {
	if kind == "" {
		return ""
	}
	return ":kind=" + kind
}

// status is what the agent is doing now, for the terminal's report. When
// work or a question has just ended it is "done" (the terminal makes that
// "idle" once the user has looked), or "error" if the turn failed.
func (m *model) status() (state, kind string) {
	switch {
	case m.perm != nil:
		return "blocked", "permission"
	case m.busy || m.unprompted:
		return "working", ""
	case m.turnFailed:
		return "error", ""
	}
	switch m.reporter.lastState() {
	case "working", "blocked", "done":
		return "done", ""
	case "error":
		return "error", ""
	}
	return "idle", ""
}

// lastState is the state last reported, without its kind.
func (r *statusReporter) lastState() string {
	if r == nil {
		return ""
	}
	for i := 0; i < len(r.last); i++ {
		if r.last[i] == ':' {
			return r.last[:i]
		}
	}
	return r.last
}

// Update handles msg and then reports the agent's state if it changed.
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if m.quitting {
		m.reporter.set("clear", "")
	} else {
		m.reporter.set(m.status())
	}
	return next, cmd
}
