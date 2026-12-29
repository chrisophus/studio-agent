package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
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

// Once the program has ended the terminal holds a plain shell: the state and
// the command to resume are both taken back.
func TestLeaveTakesBackTheStateAndTheResumeCommand(t *testing.T) {
	var b bytes.Buffer
	r := &statusReporter{w: &b, resume: &resumeInfo{token: "t", argv: []string{"/bin/tui"}, pid: 1, now: time.Now}}
	r.set("idle", "")
	r.announce("s1")
	b.Reset()
	r.leave()
	if got := b.String(); !strings.HasPrefix(got, "\x1b]7501;state=clear:app=studio-agent\x1b\\") || !strings.Contains(got, ":clear=1:mac=") {
		t.Fatalf("on leaving: %q", got)
	}
	var none *statusReporter
	none.leave() // a terminal that is told nothing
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

// The terminal checks the report with a MAC of the body and its token.
func TestAnnounceTellsTheTerminalHowToResume(t *testing.T) {
	var b bytes.Buffer
	r := &statusReporter{w: &b, resume: &resumeInfo{
		token: "tok", argv: []string{"/bin/tui", "-C", "/w d"}, cwd: "/w d", pid: 42,
		now: func() time.Time { return time.Unix(1795543200, 0) },
	}}
	r.announce("s1")
	r.announce("s1")
	body := "pid=42:time=1795543200:argv=" +
		strings.Join([]string{b64("/bin/tui"), b64("-C"), b64("/w d"), b64("-resume"), b64("s1")}, ",") +
		":cwd=" + b64("/w d")
	sum := sha256.Sum256([]byte(body + ":tok"))
	want := fmt.Sprintf("\x1b]7577;%s:mac=%x\x1b\\", body, sum)
	if b.String() != want {
		t.Fatalf("got %q\nwant %q", b.String(), want)
	}
	b.Reset()
	r.announce("")
	body = "pid=42:time=1795543200:clear=1"
	sum = sha256.Sum256([]byte(body + ":tok"))
	if want := fmt.Sprintf("\x1b]7577;%s:mac=%x\x1b\\", body, sum); b.String() != want {
		t.Fatalf("clear: got %q\nwant %q", b.String(), want)
	}
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestTUIAnnouncesItsSessionOnceKnown(t *testing.T) {
	var b bytes.Buffer
	m := newModel(nil, options{})
	m.connecting = false
	m.reporter = &statusReporter{w: &b, resume: &resumeInfo{token: "t", argv: []string{"/bin/tui"}, pid: 1, now: time.Now}}
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	if strings.Contains(b.String(), "7577") {
		t.Fatalf("announced before there was a session: %q", b.String())
	}
	m.Update(connectedMsg{sid: "s9"})
	if !strings.Contains(b.String(), "7577;pid=1:") || !strings.Contains(b.String(), b64("s9")) {
		t.Fatalf("no resume command for s9: %q", b.String())
	}
}
