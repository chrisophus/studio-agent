package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The real agent behind the real program: /fork of an idle session answers
// the message in the copy, /join brings a note back, and the original's next
// request has the note but not the side thread.
func TestForkAndJoinAnIdleSession(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Text: "the fork answers"},
		fakellm.Step{Text: "NOTE: bring this back"},
		fakellm.Step{Text: "the original goes on"})
	r.waitFor("ready")
	r.type_("main work\r")
	r.waitFor("first answer")
	r.waitForAfter("first answer", "ready")

	r.type_("/fork a side question\r")
	r.waitFor("forked from")
	r.waitFor("the fork answers")
	r.waitForAfter("the fork answers", "· side thread ·")
	r.waitForAfter("the fork answers", "ready")
	side := strings.Join(r.llm.Messages(1), "\n")
	if !strings.Contains(side, "main work") || !strings.Contains(side, "first answer") || !strings.Contains(side, "a side question") {
		t.Errorf("the fork's request:\n%s", side)
	}

	r.type_("/join only the gist\r")
	r.waitFor("back in")
	r.waitFor("NOTE: bring this back")
	r.waitForAfter("back in", "ready")
	if !strings.Contains(r.llm.System(2), "only the gist") {
		t.Errorf("the note request lacks what to bring: %s", r.llm.System(2))
	}

	r.type_("carry on\r")
	r.waitFor("the original goes on")
	msgs := r.llm.Messages(3)
	all := strings.Join(msgs, "\n")
	if !strings.Contains(all, "[from a side thread, session ") || !strings.Contains(all, "NOTE: bring this back") ||
		!strings.Contains(msgs[len(msgs)-1], "carry on") || strings.Contains(all, "a side question") {
		t.Errorf("the original's next request:\n%s", all)
	}
}

// /fork while the original works: the fork starts from what the original
// last saved, the original's turn ends where it ran (not on screen), and
// /join puts the original back with what it did meanwhile.
func TestForkWhileTheOriginalWorks(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Commands: []string{"touch started; while [ ! -f go ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "the fork answers"},
		fakellm.Step{Text: "the original is done"},
		fakellm.Step{Text: "NOTE: from the side"})
	r.waitFor("ready")
	r.type_("the long task\r")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(r.cwd, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command never started")
		}
	}
	r.type_("/fork a side question\r")
	r.waitFor("is working and goes on")
	r.waitFor("the fork answers")
	side := strings.Join(r.llm.Messages(1), "\n")
	if !strings.Contains(side, "the long task") || !strings.Contains(side, "a side question") || strings.Contains(side, "touch started") {
		t.Errorf("the fork's request:\n%s", side)
	}

	if err := os.WriteFile(filepath.Join(r.cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.waitFor("finished its turn")
	if strings.Contains(r.scr.text(), "the original is done") {
		t.Error("the original's reply was drawn in the side thread")
	}
	if rest := strings.Join(r.llm.Messages(2), "\n"); strings.Contains(rest, "a side question") {
		t.Errorf("the original's turn was disturbed:\n%s", rest)
	}

	r.type_("/join\r")
	r.waitFor("back in")
	r.waitFor("the original is done") // the original's own conversation is on screen again
	r.waitFor("NOTE: from the side")
	r.waitFor("is in this")
}

// forkModel is a connected model whose fake agent forks and joins.
func forkModel(t *testing.T) (*model, *cfgAgent) {
	t.Helper()
	f := &cfgAgent{offer: true, model: "strong", effort: "default"}
	m := newModel(f, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.connect()())
	m.sess.forkOK, m.sess.joinOK = true, true
	return m, f
}

func TestJoinRefusedOutsideAFork(t *testing.T) {
	m, f := forkModel(t)
	if cmd := typeLine(m, "/join bring it"); cmd != nil {
		t.Error("/join outside a fork sent something")
	}
	if got := text(m, &m.tr); !strings.Contains(got, "not a side thread") {
		t.Errorf("transcript:\n%s", got)
	}
	if len(f.calls) != 0 || m.sid != "main" {
		t.Errorf("calls %v, sid %s", f.calls, m.sid)
	}
}

func TestForkParksTheOriginalAndJoinReturns(t *testing.T) {
	m, f := forkModel(t)
	f.forkMeta = acp.Meta{"forkedWhileBusy": []byte("true")}
	f.join = `{"parentSessionId":"main","summary":"[from a side thread, session fork1]\nthe gist","costUSD":0.02,"delivered":"steer"}`
	m.Update(updateMsg{u: acp.UpdateAgentMessageText("before the fork"), sid: "main"})
	m.busy = true // the original is working

	m.Update(typeLine(m, "/fork")())
	if m.sid != "fork1" || len(m.parents) != 1 || m.parents[0].sid != "main" || !m.parents[0].busy || m.busy {
		t.Fatalf("after /fork: sid %s, parents %v, busy %v", m.sid, m.parents, m.busy)
	}
	got := text(m, &m.tr)
	if !strings.Contains(got, "before the fork") || !strings.Contains(got, "forked from main") || !strings.Contains(got, "last completed step") {
		t.Errorf("the side thread's transcript:\n%s", got)
	}
	if len(f.forks) != 1 || f.forks[0].SessionId != "main" {
		t.Errorf("fork requests: %+v", f.forks)
	}
	// The original's updates and the end of its turn stay with it.
	m.Update(updateMsg{u: acp.UpdateAgentMessageText("original goes on"), sid: "main"})
	m.Update(turnDoneMsg{sid: "main"})
	if got := text(m, &m.tr); strings.Contains(got, "original goes on") || !strings.Contains(got, "main finished its turn") {
		t.Errorf("the side thread's transcript:\n%s", got)
	}
	if m.parents[0].busy || !strings.Contains(text(m, &m.parents[0].tr), "original goes on") {
		t.Errorf("the original's transcript:\n%s", text(m, &m.parents[0].tr))
	}
	// A side thread is not cleared, and a working one is not joined.
	if cmd := typeLine(m, "/clear"); cmd != nil || !strings.Contains(text(m, &m.tr), "/join returns to the session it came from first") {
		t.Errorf("/clear in a side thread:\n%s", text(m, &m.tr))
	}
	m.busy = true
	if cmd := typeLine(m, "/join"); cmd != nil || !strings.Contains(text(m, &m.tr), "join when the turn ends") {
		t.Errorf("/join of a working side thread:\n%s", text(m, &m.tr))
	}
	m.busy = false

	m.Update(typeLine(m, "/join the gist")())
	if m.sid != "main" || len(m.parents) != 0 {
		t.Fatalf("after /join: sid %s, parents %v", m.sid, m.parents)
	}
	got = text(m, &m.tr)
	for _, want := range []string{"before the fork", "original goes on", "back in main", "-resume fork1", "as a steer", "[from a side thread, session fork1]\nthe gist"} {
		if !strings.Contains(got, want) {
			t.Errorf("the original's transcript lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "forked from main") {
		t.Errorf("the side thread's notes are in the original:\n%s", got)
	}
	last := f.params[len(f.params)-1].(map[string]any)
	if f.calls[len(f.calls)-1] != joinMethod || last["sessionId"] != acp.SessionId("fork1") || last["parentSessionId"] != acp.SessionId("main") || last["note"] != "the gist" {
		t.Errorf("join call %v %v", f.calls, last)
	}
}

func TestJoinThatFailsStaysInTheSideThread(t *testing.T) {
	m, f := forkModel(t)
	f.joinErr = acp.NewRequestError(-32602, "the session this side thread was forked from, main, is gone", nil)
	m.Update(typeLine(m, "/fork")())
	m.Update(typeLine(m, "/join")())
	if m.sid != "fork1" || len(m.parents) != 1 || m.sess.working != "" {
		t.Errorf("after a failed join: sid %s, parents %d, working %q", m.sid, len(m.parents), m.sess.working)
	}
	if got := text(m, &m.tr); !strings.Contains(got, "could not join: the session this side thread was forked from, main, is gone") {
		t.Errorf("transcript:\n%s", got)
	}
}

func TestForkAndJoinAreListed(t *testing.T) {
	m, _ := forkModel(t)
	help := m.helpView(100)
	if !strings.Contains(help, "/fork") || !strings.Contains(help, "/join") {
		t.Errorf("help:\n%s", help)
	}
	for _, name := range []string{"fork", "join"} {
		m.input.SetValue("/" + name[:2])
		cs := m.completions()
		if len(cs) == 0 || cs[0].Name != name {
			t.Errorf("completions of /%s: %v", name[:2], cs)
		}
	}
	m2 := newModel(&fakeAgent{}, options{})
	m2.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m2.Update(m2.connect()())
	if cmd := typeLine(m2, "/fork"); cmd != nil || !strings.Contains(text(m2, &m2.tr), "cannot fork") {
		t.Errorf("/fork with an agent that cannot fork:\n%s", text(m2, &m2.tr))
	}
}
