package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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

	// resume, when set, tells the terminal how to start this session again
	// if the terminal is lost (see announce).
	resume *resumeInfo
	sid    string // the session last announced
}

// resumeInfo is what the terminal needs to bring the TUI back: the token it
// authenticates reports with, and the command line that continues a session.
type resumeInfo struct {
	token string
	argv  []string // the command and its flags, without -resume
	cwd   string
	pid   int
	now   func() time.Time
}

// newResumeInfo describes how to restart this program. It is nil when the
// terminal gave no OSC7577_TOKEN, or the program's own path is unknown.
func newResumeInfo(flags []string, cwd string) *resumeInfo {
	token := os.Getenv("OSC7577_TOKEN")
	exe, err := os.Executable()
	if token == "" || err != nil {
		return nil
	}
	return &resumeInfo{token: token, argv: append([]string{exe}, flags...), cwd: cwd, pid: os.Getpid(), now: time.Now}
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

// announce tells the terminal (OSC 7577, the program resume protocol) to
// start this program again with -resume sid if the terminal is lost, such as
// after a reboot or a core restart, when the terminal is kept (hc keep).
// An empty sid withdraws the command. Nothing is written if sid is the one
// already announced.
func (r *statusReporter) announce(sid string) {
	if r == nil || r.w == nil || r.resume == nil || sid == r.sid {
		return
	}
	r.sid = sid
	c := r.resume
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	body := fmt.Sprintf("pid=%d:time=%d:", c.pid, c.now().Unix())
	if sid == "" {
		body += "clear=1"
	} else {
		argv := append(append([]string{}, c.argv...), "-resume", sid)
		for i := range argv {
			argv[i] = enc(argv[i])
		}
		body += "argv=" + strings.Join(argv, ",")
		if c.cwd != "" {
			body += ":cwd=" + enc(c.cwd)
		}
	}
	mac := sha256.Sum256([]byte(body + ":" + c.token))
	_, _ = fmt.Fprintf(r.w, "\x1b]7577;%s:mac=%x\x1b\\", body, mac)
}

// leave takes back what was reported, once the program has ended: without it
// the terminal goes on showing the agent, idle, in what is a plain shell.
func (r *statusReporter) leave() {
	r.set("clear", "")
	r.announce("")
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
	m.fitInput()
	// the status text changes with time and streamed tokens, not only on
	// events that call layout: re-measure it so a wrap does not push the
	// transcript's top line off screen
	if h := lipgloss.Height(m.statusLine()); h != m.statusH && m.width != 0 {
		m.layout()
	}
	m.reporter.set(m.status())
	m.reporter.announce(string(m.sid))
	return next, cmd
}
