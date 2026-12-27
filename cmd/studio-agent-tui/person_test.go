package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// gitRepo is a repository with a.txt ("one") and pkg/server.go committed.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"a.txt": "one\n", "pkg/server.go": "package pkg\n"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "first"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestUndoCommand(t *testing.T) {
	repo := gitRepo(t)
	r := newRigWith(t, t.TempDir(), options{cwd: repo},
		fakellm.Step{Commands: []string{"echo two > a.txt"}}, fakellm.Step{Text: "finished"})
	r.waitConnected()
	r.type_("/undo\r")
	r.waitFor("nothing to undo")
	r.type_("change it\r")
	r.waitFor("· done ")
	r.type_("/undo\r")
	r.waitFor("undid the changes of “change it” to 1 file")
	if got, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(got) != "one\n" {
		t.Errorf("a.txt = %q", got)
	}
}

func TestResumeCommandOpensAnotherSession(t *testing.T) {
	home := t.TempDir()
	r := newRigWith(t, home, options{},
		fakellm.Step{Text: "first-reply"}, fakellm.Step{Text: "second-reply"}, fakellm.Step{Text: "third-reply"})
	r.waitConnected()
	r.type_("/resume\r")
	r.waitFor("there are no other sessions in this directory")
	r.type_("alpha question\r")
	r.waitFor("first-reply")
	r.waitFor("· done ")
	r.type_("/clear\r")
	r.waitFor("the old one is kept")
	r.type_("beta question\r")
	r.waitFor("second-reply")
	r.waitForAfter("second-reply", "· done ")
	r.type_("/resume\r")
	r.waitFor("1 of 1 · up/down choose")
	r.type_("\r")
	r.waitFor("returns to it)")
	r.waitForAfter("returns to it)", "context ") // the loaded session's usage is shown
	r.type_("gamma question\r")
	r.waitFor("third-reply")
	last := strings.Join(r.llm.Messages(2), "\n")
	if !strings.Contains(last, "alpha question") || strings.Contains(last, "beta question") {
		t.Errorf("the prompt went to the wrong session: %s", last)
	}
}

func TestResumeUnknownSessionKeepsThisOne(t *testing.T) {
	r := newRig(t, fakellm.Step{Text: "still-here"})
	r.waitConnected()
	r.type_("/resume nope\r")
	r.waitFor("there is no session nope")
	r.type_("hello\r")
	r.waitFor("still-here")
}

// A list longer than its window keeps the choice in view and one line each.
func TestSessionListWindow(t *testing.T) {
	m := newModel(nil, options{cwd: "/w"})
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 30})
	m.Update(connectedMsg{sid: "s", cwd: "/w"})
	var list []acp.SessionInfo
	for i := range 25 {
		title := strings.Repeat("long title ", 20) + string(rune('a'+i))
		list = append(list, acp.SessionInfo{SessionId: acp.SessionId("x" + string(rune('a'+i))), Title: &title})
	}
	m.Update(sessionsMsg{list: list})
	m.layout()
	for range 14 {
		m.key(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	v := m.pickView()
	if !strings.Contains(v, "15 of 25") || strings.Count(v, "\n") != m.pickHeight() {
		t.Errorf("%d lines, height %d:\n%s", strings.Count(v, "\n"), m.pickHeight(), v)
	}
}

func TestAgo(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Second: "just now", 5 * time.Minute: "5m ago", 30 * time.Hour: "30h ago", 72 * time.Hour: "3d ago"} {
		if got := ago(d); got != want {
			t.Errorf("ago(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestFileCompletion(t *testing.T) {
	r := newRigWith(t, t.TempDir(), options{cwd: gitRepo(t)}, fakellm.Step{Text: "read-it"})
	r.waitConnected()
	r.type_("look at @serv")
	r.waitFor("@pkg/server.go")
	r.type_("\t")
	r.waitFor("❯ look at pkg/server.go")
	r.type_("now\r")
	r.waitFor("read-it")
	if last := strings.Join(r.llm.Messages(0), "\n"); !strings.Contains(last, "look at pkg/server.go now") {
		t.Errorf("sent: %s", last)
	}
}

func TestFileCompletionRanksAndQuotes(t *testing.T) {
	m := newModel(nil, options{cwd: "/w"})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.filesLoaded(filesMsg{"/w", []string{"api/x.go", "docs/my api.md", "deep/down/api.go", "api.go", "b.txt"}})
	m.input.SetValue("see @API")
	var got []string
	for _, c := range m.completions() {
		got = append(got, c.Name)
	}
	if strings.Join(got, ",") != "api.go,deep/down/api.go,docs/my api.md,api/x.go" {
		t.Errorf("matches = %q", got)
	}
	for range 3 {
		m.key(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	m.key(tea.KeyPressMsg{Code: tea.KeyEnter})
	if v := m.input.Value(); v != `see "docs/my api.md" ` {
		t.Errorf("input = %q", v)
	}
	// An address is no file name, and one with no match is sent as typed.
	for _, v := range []string{"mail me@api", "@nothing-like-it"} {
		m.input.SetValue(v)
		if cs := m.completions(); len(cs) != 0 {
			t.Errorf("%q completes to %v", v, cs)
		}
	}
}

// A session this agent closed is not listed as running.
func TestClosedSessionIsNotListedAsRunning(t *testing.T) {
	r := newRig(t, fakellm.Step{Text: "first-reply"})
	r.waitConnected()
	r.type_("alpha\r")
	r.waitFor("first-reply")
	r.waitFor("· done ")
	r.type_("/clear\r")
	r.waitFor("the old one is kept")
	r.type_("/resume\r")
	r.waitFor("1 of 1 · up/down choose")
	if strings.Contains(r.scr.text(), "alpha (running)") {
		t.Error("the closed session is listed as running")
	}
}

func TestOpeningAHeldSessionSaysHowToJoinIt(t *testing.T) {
	m := newModel(nil, options{cwd: "/w"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(connectedMsg{sid: "s", cwd: "/w"})
	m.opening = &opening{sid: "x"}
	m.Update(openedMsg{old: "s", sid: "x", err: errors.New("session x is held by an agent still running (pid 7); attach to it: studio-agent attach x")})
	if m.sid != "s" || !strings.Contains(m.vp.View(), "studio-agent-tui -resume x") {
		t.Errorf("on %s:\n%s", m.sid, m.vp.View())
	}
}

// A message sent while /clear is still at work stays in the input: it is not
// sent to the session being left, whose reply would not be shown.
func TestMessageDuringClearIsKept(t *testing.T) {
	m := newModel(nil, options{cwd: "/w"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(connectedMsg{sid: "old", cwd: "/w"})
	submitText(m, "/clear") // its command is not run: the clear is under way
	submitText(m, "hello")
	if m.input.Value() != "hello" || m.busy {
		t.Fatalf("during the clear: input %q, busy %v", m.input.Value(), m.busy)
	}
	m.Update(clearMsg{old: "old", sid: "new"})
	submitText(m, "hello")
	if m.input.Value() != "" || !m.busy || m.sid != "new" {
		t.Errorf("after the clear: input %q, busy %v, session %s", m.input.Value(), m.busy, m.sid)
	}
	// A clear that fails lets messages through again too.
	m.busy = false
	submitText(m, "/clear")
	m.Update(clearMsg{old: "new", err: os.ErrPermission})
	if m.sess.working != "" {
		t.Errorf("still %q after a failed clear", m.sess.working)
	}
}
