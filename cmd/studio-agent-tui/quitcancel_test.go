package main

import (
	"bufio"
	"io"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// cancelRig is a model on session "s" whose connection writes to a pipe the
// test reads: the lines are what the app sent the agent.
func cancelRig(t *testing.T) (*model, func() []string) {
	t.Helper()
	toAgentR, toAgentW := io.Pipe()
	conn := acp.NewClientSideConnection(&client{send: func(tea.Msg) {}}, toAgentW, io.NopCloser(strings.NewReader("")))
	m := newModel(conn, options{})
	m.connecting, m.sid = false, "s"
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(toAgentR)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	return m, func() []string {
		t.Helper()
		m.hangUp(closerFunc(func() { toAgentW.Close() }))
		var out []string
		for l := range lines {
			out = append(out, l)
		}
		return out
	}
}

// Quitting does not cancel a turn another client started, which the app only
// heard of; the quit box does not list it.
func TestQuitLeavesAnotherClientsTurn(t *testing.T) {
	m, sent := cancelRig(t)
	m.Update(wokenMsg{sid: "s", running: true})
	if !m.busy {
		t.Fatal("the woken turn is not shown as running")
	}
	for _, l := range m.quitStops() {
		if strings.Contains(l, "main's turn") {
			t.Fatalf("the quit box lists another client's turn: %q", l)
		}
	}
	for _, l := range sent() {
		if strings.Contains(l, "session/cancel") {
			t.Fatalf("quitting cancelled it: %s", l)
		}
	}
}

// A turn the app started is cancelled when it quits.
func TestQuitCancelsItsOwnTurn(t *testing.T) {
	m, sent := cancelRig(t)
	m.busy = true
	stops := m.quitStops()
	if len(stops) == 0 || !strings.Contains(stops[0], "main's turn") {
		t.Fatalf("the quit box does not list the app's own turn: %v", stops)
	}
	got := strings.Join(sent(), "\n")
	if !strings.Contains(got, "session/cancel") || !strings.Contains(got, `"s"`) {
		t.Fatalf("no cancel for the app's own turn: %q", got)
	}
}
