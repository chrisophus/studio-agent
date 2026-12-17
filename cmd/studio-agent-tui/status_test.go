package main

import (
	"bytes"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

func TestStatusReporterWritesOnlyChanges(t *testing.T) {
	var b bytes.Buffer
	r := &statusReporter{w: &b}
	r.set("working", "")
	r.set("working", "")
	r.set("blocked", "permission")
	r.set("done", "")
	want := "\x1b]7501;state=working:app=studio-agent\x1b\\" +
		"\x1b]7501;state=blocked:app=studio-agent:kind=permission\x1b\\" +
		"\x1b]7501;state=done:app=studio-agent\x1b\\"
	if b.String() != want {
		t.Fatalf("got %q\nwant %q", b.String(), want)
	}
}

func states(b *bytes.Buffer) string {
	return strings.NewReplacer("\x1b]7501;state=", "", ":app=studio-agent", "", "\x1b\\", ";").Replace(b.String())
}

func chunk(text string) tea.Msg {
	return updateMsg{sid: "s1", u: acp.UpdateAgentMessageText(text)}
}

func TestTUIReportsAWokenTurnFromStartToEnd(t *testing.T) {
	var b bytes.Buffer
	m := newModel(nil, options{})
	m.connecting, m.sid = false, "s1"
	m.reporter = &statusReporter{w: &b}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.Update(wokenMsg{sid: "s1", running: true})
	m.Update(chunk("a job finished"))
	m.Update(wokenMsg{sid: "s1", running: false})
	if got := states(&b); got != "idle;working;done;" {
		t.Fatalf("reports = %q, want idle, working, done", got)
	}
}

func TestTUIReportsAQuestionAsBlocked(t *testing.T) {
	var b bytes.Buffer
	m := newModel(nil, options{})
	m.connecting, m.sid = false, "s1"
	m.reporter = &statusReporter{w: &b}
	m.busy = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.Update(permMsg{req: acp.RequestPermissionRequest{SessionId: "s1"}})
	m.Update(turnDoneMsg{})
	if got := states(&b); got != "working;blocked:kind=permission;done;" {
		t.Fatalf("reports = %q", got)
	}
}
