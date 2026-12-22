package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// listStub answers session/list and nothing else.
type listStub struct {
	conn
	resp acp.ListSessionsResponse
}

func (l listStub) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return l.resp, nil
}

func TestListMarksSessionsAnAgentStillRuns(t *testing.T) {
	a, b := "kept", "idle"
	stub := listStub{resp: acp.ListSessionsResponse{Sessions: []acp.SessionInfo{
		{SessionId: "s1", Title: &a, Meta: acp.Meta{"agent": json.RawMessage(`{"pid":4242}`)}},
		{SessionId: "s2", Title: &b},
	}}}
	var buf bytes.Buffer
	if err := listSessions(context.Background(), stub, &buf); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 || !strings.HasSuffix(lines[0], "kept (running, pid 4242)") || strings.Contains(lines[1], "running") {
		t.Errorf("list:\n%s", buf.String())
	}
}

// When another client attaches, this one says so, and the end of its
// connection that follows is not reported as the agent ending.
func TestAttachedElsewhereIsNotTheAgentEnding(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(connectedMsg{sid: "s"})
	m.Update(detachedMsg{})
	m.Update(agentGoneMsg{})
	var errs []string
	for _, e := range m.tr.entries {
		if e.kind == kindError {
			errs = append(errs, e.text)
		}
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "another client attached") {
		t.Errorf("errors shown: %q", errs)
	}
}

// Loading a session mid-turn, the TUI hears of the running turn before the
// load returns: it still counts as the session's turn.
func TestTurnHeardOfDuringTheLoadIsTheSessions(t *testing.T) {
	m := newModel(nil, options{resume: "s"})
	m.connecting = true
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(wokenMsg{sid: "s", running: true})
	m.Update(connectedMsg{sid: "s"})
	if st, _ := m.status(); st != "working" {
		t.Errorf("status = %q after a turn heard of during the load, want working", st)
	}
	m.Update(wokenMsg{sid: "s", running: false})
	if st, _ := m.status(); st == "working" {
		t.Error("still working after the turn ended")
	}
}

func errorLines(m *model) []string {
	var errs []string
	for _, e := range m.tr.entries {
		if e.kind == kindError {
			errs = append(errs, e.text)
		}
	}
	return errs
}

// An agent that dies at startup: its stderr is shown with the errors, not
// only the library's "Internal error".
func TestAgentDeathShowsItsStderr(t *testing.T) {
	const why = "studio-agent: tier medium: ANTHROPIC_BASE_URL is not set"
	m := newModel(nil, options{agentErr: func() string { return why }})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	_, cmd := m.Update(connectedMsg{err: errors.New("Internal error")})
	if cmd == nil {
		t.Fatal("no command to read the agent's stderr")
	}
	m.Update(cmd())
	_, cmd = m.Update(agentGoneMsg{})
	if cmd != nil { // the start error already carries it
		t.Error("stderr read twice")
	}
	errs := errorLines(m)
	if len(errs) != 3 || !strings.Contains(errs[1], why) || !strings.Contains(m.render(), why) {
		t.Errorf("errors shown: %q", errs)
	}
}

// The real thing: a process that writes to stderr and exits.
func TestStderrOfAnExitedAgent(t *testing.T) {
	cmd := exec.Command("sh", "-c", "echo 'boom: no key' >&2; exit 1")
	buf := &tailBuf{}
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	a := &agentStderr{buf: buf, done: make(chan struct{})}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(buf, pipe); close(a.done) }()
	gone := make(chan struct{})
	close(gone)
	if got := a.detail(gone); got != "boom: no key" {
		t.Errorf("detail = %q", got)
	}
	_ = cmd.Wait()
}

// More than the buffer holds: the end is shown, not the start.
func TestStderrDetailKeepsTheEnd(t *testing.T) {
	buf := &tailBuf{}
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(buf, "noise line %d\n", i)
	}
	fmt.Fprintln(buf, "fatal: the real cause")
	a := &agentStderr{buf: buf, done: make(chan struct{}), logPath: "/log"}
	close(a.done)
	gone := make(chan struct{})
	close(gone)
	got := a.detail(gone)
	if !strings.Contains(got, "fatal: the real cause") || !strings.Contains(got, "noise line 999") || !strings.Contains(got, "/log") || strings.Contains(got, "noise line 0\n") {
		t.Errorf("detail = %q", got)
	}
}

func TestStderrTailNamesTheLogWhenCut(t *testing.T) {
	text := "a\nb\nc\nd\n"
	if got := stderrTail(text, "/log", 2); got != "c\nd\n(cut; the whole of it is in /log)" {
		t.Errorf("tail = %q", got)
	}
	if got := stderrTail(text, "/log", 9); got != "a\nb\nc\nd" {
		t.Errorf("tail = %q", got)
	}
}
