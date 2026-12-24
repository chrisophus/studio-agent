package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

const upKey = "\x1b[A"

// waitForFile waits for a command of the script to have started.
func (r *rig) waitForFile(name string) {
	r.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(r.cwd, name)); err == nil {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s never appeared", name)
		}
	}
}

func (r *rig) touch(name string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.cwd, name), nil, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// A message sent while the agent works waits as a steer until the model reads
// it; up takes it back into the input, to edit and send again.
func TestUpTakesBackAQueuedSteer(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Commands: []string{"touch started; while [ ! -f go ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "all done"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("long work\r")
	r.waitForFile("started")
	r.type_("drop this\r")
	r.waitFor(`queued: drop this`)
	r.type_(upKey)
	time.Sleep(300 * time.Millisecond) // the agent gives it back
	r.type_(" edited\r")
	r.waitFor(`queued: drop this edited`)
	r.touch("go")
	r.waitFor("all done")
	r.waitFor("drop this edited  (steer)")
	all := strings.Join(r.llm.Messages(1), "\n")
	if n := strings.Count(all, "drop this"); n != 1 || !strings.Contains(all, "drop this edited") {
		t.Errorf("the model should have only the edited steer (%d): %s", n, all)
	}
}

// A /join waiting on a working fork can be taken back from main.
func TestUpTakesBackAQueuedJoin(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Commands: []string{"while [ ! -f go ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "the fork is done"},
		fakellm.Step{Text: "NOTE: should not be asked for"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("main work\r")
	r.waitForAfter("first answer", "· done ")
	r.type_("/fork a long side task\r")
	r.waitFor("started: forked from this conversation")
	r.type_("/join\r")
	r.waitFor("queued: /join agent 1")
	r.type_(upKey)
	r.type_(strings.Repeat("\x7f", len("/join")))
	r.touch("go")
	r.type_("/agents 1\r")
	r.waitFor("the fork is done")
	time.Sleep(300 * time.Millisecond)
	if n := r.llm.Requests(); n != 3 {
		t.Errorf("%d requests: the /join taken back still ran", n)
	}
	if strings.Contains(r.scr.text(), "agent 1 joined") {
		t.Error("the fork joined")
	}
}

// esc stops a fork with a /join waiting; the /join comes back to the input
// rather than running.
func TestEscWithAQueuedJoinPutsItBack(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Commands: []string{"touch started; while [ ! -f go ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "NOTE: what the fork did"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("main work\r")
	r.waitForAfter("first answer", "· done ")
	r.type_("/fork a long side task\r")
	r.waitFor("started: forked from this conversation")
	r.waitForFile("started")
	r.type_("/agents 1\r")
	r.type_("/join\r")
	r.waitFor("queued: /join")
	r.type_("\x1b")
	r.waitFor("the queued /join is back in the input")
	if n := r.llm.Requests(); n != 2 {
		t.Errorf("%d requests: esc ran the join", n)
	}
	r.type_("\r")
	r.waitFor("agent 1 joined; it has ended")
}

// A /fork waiting for the turn to end can be taken back with up.
func TestUpTakesBackAQueuedFork(t *testing.T) {
	m, f := forkModel(t)
	f.forkErr = "could not fork session main: it has not been saved yet"
	m.busy = true
	m.Update(typeLine(m, "/fork look elsewhere")())
	if m.queuedFork == nil || !strings.Contains(m.queueLine(), "/fork") {
		t.Fatalf("not queued: %q", m.queueLine())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.queuedFork != nil || m.input.Value() != "/fork look elsewhere" || m.queueLine() != "" {
		t.Fatalf("not taken back: queued %v, input %q", m.queuedFork != nil, m.input.Value())
	}
	if _, cmd := m.Update(turnDoneMsg{sid: "main"}); cmd != nil {
		if msg := cmd(); msg != nil {
			m.Update(msg)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.forks) != 1 {
		t.Errorf("%d forks asked: the fork taken back ran", len(f.forks))
	}
}

// Queued items stand one a line, the hint on the newest; past four the older
// ones are counted.
func TestQueueLineListsEachItem(t *testing.T) {
	m := newModel(nil, options{})
	m.width = 60
	for i, text := range []string{"one", "two", "three", "four", "five", "six"} {
		m.queue.steers = append(m.queue.steers, &pendingSteer{seq: i + 1, sid: m.sid, text: text})
	}
	got := strings.Split(m.queueLine(), "\n")
	want := []string{"queued: 2 more before these", "queued: three", "queued: four", "queued: five", "queued: six  (↑ to edit)"}
	if len(got) != len(want) {
		t.Fatalf("lines %q", got)
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("line %d: %q, want %q", i, got[i], want[i])
		}
	}
	if m.queueHeight() != 5 {
		t.Errorf("height %d", m.queueHeight())
	}
}

// Up brings back every queued message at once, one a line, above what is
// typed; esc stopping the turn does the same.
func TestUpAndEscTakeBackAllQueuedMessages(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Commands: []string{"touch started; while [ ! -f go ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "all done"},
		fakellm.Step{Commands: []string{"touch started2; while [ ! -f go2 ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "second done"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("long work\r")
	r.waitForFile("started")
	r.type_("first note\r")
	r.waitFor("queued: first note")
	r.type_("second note\r")
	r.waitFor("queued: second note")
	r.type_("draft")
	r.waitFor("draft")
	time.Sleep(300 * time.Millisecond)
	r.type_(upKey)
	r.waitForAfter("queued: second note", "first note") // the queued lines are back in the input
	time.Sleep(300 * time.Millisecond)
	r.type_("\r") // sends the three lines as one steer
	// Let the steer reach the agent before the command ends; otherwise, under
	// load, the turn finishes first and the steer starts a second turn.
	time.Sleep(time.Second)
	r.touch("go")
	r.waitForAfter("all done", "· done ")
	msgs := r.llm.Messages(1)
	last := msgs[len(msgs)-1]
	if !strings.Contains(last, `first note\nsecond note\ndraft`) {
		t.Errorf("the steer should be the queued messages and the draft, one a line: %s", last)
	}

	time.Sleep(300 * time.Millisecond)
	r.type_("more work\r")
	r.waitForFile("started2")
	r.type_("never sent\r")
	r.waitFor("queued: never sent")
	r.type_("\x1b")
	r.waitFor("stopped")
	time.Sleep(300 * time.Millisecond)
	r.type_(" after all\r")
	r.waitFor("second done")
	all := strings.Join(r.llm.Messages(3), "\n")
	if strings.Count(all, "never sent") != 1 || !strings.Contains(all, "never sent after all") {
		t.Errorf("esc should have put the queued message back in the input: %s", all)
	}
}
