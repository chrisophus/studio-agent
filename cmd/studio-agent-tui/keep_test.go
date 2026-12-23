package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// k in the quit box keeps the agent running: the program quits during a
// turn, the turn goes on with no client, and a program that attaches to the
// agent (as -resume does through `studio-agent attach`) gets the turn's
// reply.
func TestKeepItRunningThenAttachGetsTheReply(t *testing.T) {
	home, err := os.MkdirTemp("", "sa") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	wait := "touch started; while [ ! -f go ]; do sleep 0.05; done; echo done-$((6*7))"
	first := newRigWith(t, home, options{}, fakellm.Step{Commands: []string{wait}}, fakellm.Step{Text: "the turn's reply"})
	first.waitFor("ready")
	first.type_("work on it\r")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(first.cwd, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command never started")
		}
	}
	first.type_("/quit\r")
	first.waitFor("k) keep it running")
	first.type_("k")
	select {
	case err := <-first.result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the program did not quit after k; the last of it:\n%s", tail(first.scr.text(), 1500))
	}
	if first.m.kept != os.Getpid() { // the agent runs in this process
		t.Fatalf("kept = %d, want the agent's pid %d", first.m.kept, os.Getpid())
	}
	sid := string(first.m.sid)
	first.hangUp()

	sock := filepath.Join(agent.AgentsDir(), strconv.Itoa(os.Getpid())+".sock")
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	second := startRig(t, c, c, options{resume: sid, cwd: first.cwd}, func() { c.Close() })
	// Wide enough that the status line, with its long temporary cwd, takes
	// one line: the layout counts it as one.
	second.p.Send(tea.WindowSizeMsg{Width: 250, Height: 30})
	second.waitFor("work on it")
	// The command is still running: it shows, though the turn has not saved it.
	second.waitFor("touch started")
	if strings.Contains(second.scr.text(), "the turn's reply") {
		t.Fatal("the reply showed before the command ended")
	}
	// The turn the first client started is shown as running, and what is
	// typed meanwhile waits as a queued steer until the model reads it.
	second.waitFor("Working… (")
	// Quitting asks, listing the running turn, and offers to keep it going.
	for _, quit := range []string{"/quit\r", "\x04"} {
		second.type_(quit)
		// The box opens when the agent has listed its jobs; the screen keeps what was drawn before, so give it a moment.
		time.Sleep(500 * time.Millisecond)
		second.waitFor("main's turn, at work now")
		second.waitFor("k) keep it running")
		second.type_("n")
	}
	second.type_("one more thing\r")
	second.waitFor("queued: one more thing")
	if err := os.WriteFile(filepath.Join(first.cwd, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The command's end applies to the call the TUI was told of.
	second.waitFor("done-42")
	second.waitFor("one more thing  (steer)")
	second.waitFor("the turn's reply")
}

type closerFunc func()

func (f closerFunc) Close() error { f(); return nil }

// Quitting with y, a message queued behind a running command: the program
// cancels the turn before it hangs up, so the agent ends at once, the command
// is gone, and the message is saved with the session.
func TestQuitCancelsTheTurnAndSavesTheQueuedMessage(t *testing.T) {
	home := t.TempDir()
	r := newRigWith(t, home, options{}, fakellm.Step{Commands: []string{"echo $$ > pid; touch started; sleep 60"}})
	r.waitFor("ready")
	r.type_("long work\r")
	r.waitForFile("started")
	r.type_("do this next\r")
	r.waitFor("queued: do this next")
	r.type_("\x04")
	r.waitFor("main's turn, at work now")
	r.type_("y")
	select {
	case err := <-r.result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("did not quit after y")
	}
	began := time.Now()
	r.m.hangUp(closerFunc(r.closeInput))
	select {
	case <-r.served:
	case <-time.After(2 * time.Second):
		t.Fatal("the agent did not end within 2 s of the program's hang-up")
	}
	t.Logf("agent ended after %v", time.Since(began))
	raw, err := os.ReadFile(filepath.Join(r.cwd, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if syscall.Kill(pid, 0) == nil {
		t.Errorf("the command (pid %d) still runs", pid)
	}
	meta, err := os.ReadFile(filepath.Join(home, "sessions", string(r.m.sid), "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(meta), "do this next") {
		t.Fatalf("the queued message is not in the saved session:\n%s", meta)
	}
}

// A resumed session runs the message that was queued when the first program
// quit: the resumed program shows it as a user message, once, before the answer.
func TestResumeShowsTheSavedQueuedMessageOnceBeforeItsAnswer(t *testing.T) {
	home := t.TempDir()
	first := newRigWith(t, home, options{}, fakellm.Step{Commands: []string{"touch started; sleep 60"}})
	first.waitFor("ready")
	first.type_("long work\r")
	first.waitForFile("started")
	first.type_("do this next\r")
	first.waitFor("queued: do this next")
	first.type_("\x04")
	first.waitFor("main's turn, at work now")
	first.type_("y")
	<-first.result
	first.m.hangUp(closerFunc(first.closeInput))
	select {
	case <-first.served:
	case <-time.After(5 * time.Second):
		t.Fatal("the first agent did not end")
	}
	sid := string(first.m.sid)

	second := newRigWith(t, home, options{resume: sid, cwd: first.cwd}, fakellm.Step{Text: "the queued answer"})
	// Wide enough that the status line, with its temporary cwd (long under
	// macOS's default TMPDIR), stays on one line: "ready" is its first word.
	second.p.Send(tea.WindowSizeMsg{Width: 250, Height: 30})
	second.waitFor("the queued answer")
	second.waitForAfter("the queued answer", "ready")
	second.type_("/quit\r")
	select {
	case <-second.result:
	case <-time.After(10 * time.Second):
		t.Fatal("the resumed program did not quit")
	}
	users, answerAt, userAt := 0, -1, -1
	for i, e := range second.m.tr.entries {
		if e.kind == kindUser && strings.Contains(e.text, "do this next") {
			users++
			userAt = i
		}
		if strings.Contains(e.text, "the queued answer") {
			answerAt = i
		}
	}
	if users != 1 || answerAt < 0 || userAt > answerAt {
		t.Fatalf("user message count %d (at %d), answer at %d; entries: %+v", users, userAt, answerAt, second.m.tr.entries)
	}
}
