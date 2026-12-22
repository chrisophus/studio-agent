package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/charmbracelet/lipgloss"
	"strings"
	"testing"
	"time"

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

// A cwd too long for the window wraps the status bar; the view must still
// be no taller than with a short cwd, or the renderer drops the transcript's
// top line.
func TestWrappedStatusBarStillFitsTheWindow(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 20})
	m.Update(connectedMsg{sid: "s"})
	m.sessionCwd = "/tmp"
	m.layout()
	want := strings.Count(m.View(), "\n") + 1
	m.sessionCwd = "/tmp/" + strings.Repeat("long-directory-name/", 6)
	m.layout()
	if got := strings.Count(m.View(), "\n") + 1; got != want || got > 20 {
		t.Errorf("view is %d lines, want %d (window 20)", got, want)
	}
}

// The status text grows while a turn runs (elapsed time, streamed tokens)
// without any event that calls layout; Update must re-measure it.
func TestStatusBarGrowingWhileWorkingStillFitsTheWindow(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	m.Update(connectedMsg{sid: "s"})
	m.busy = true
	m.busySince = time.Now()
	m.layout()
	before := m.vp.Height
	m.busySince = time.Now().Add(-10 * time.Minute)
	m.sessionCwd = strings.Repeat("d", 80)
	m.Update(workTickMsg{gen: m.workGen})
	if h := lipgloss.Height(m.statusLine()); h < 2 {
		t.Fatalf("test setup: status bar did not wrap (%d line)", h)
	}
	if got := strings.Count(m.View(), "\n") + 1; got > 20 {
		t.Errorf("view is %d lines, window is 20 (viewport was %d, now %d)", got, before, m.vp.Height)
	}
}

// The quit box draws the status bar too: a wrapped bar must not push the view
// past the window.
func TestWrappedStatusBarWithQuitBoxStillFitsTheWindow(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 20})
	m.Update(connectedMsg{sid: "s"})
	m.sessionCwd = "/tmp/" + strings.Repeat("long-directory-name/", 6)
	m.Update(jobsMsg{jobs: []string{"a"}})
	if m.quitAsk == nil {
		t.Fatal("quit box did not open")
	}
	if h := lipgloss.Height(m.statusLine()); h < 2 {
		t.Fatalf("test setup: status bar did not wrap (%d line)", h)
	}
	if got := strings.Count(m.View(), "\n") + 1; got > 20 {
		t.Errorf("view is %d lines, window is 20", got)
	}
}
