package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
