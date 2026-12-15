package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never saw %s", what)
		}
	}
}

// A foreground command moved to the background (ctrl-b) returns to the model
// at once, keeps running past the turn's end and the command's timeout, and
// is a job whose exit is reported like any other.
func TestBackgroundedCommandKeepsRunningAsAJob(t *testing.T) {
	s := newSession(t, fakellm.New(t))
	t.Cleanup(s.Close)
	dir := t.TempDir()
	log := filepath.Join(dir, "o.log")
	ctx, cancel := context.WithCancel(context.Background())
	fg := newFgCmd()
	s.addFg(fg)
	type result struct {
		out  string
		exit int
		run  bashRun
	}
	res := make(chan result, 1)
	go func() {
		out, exit, run := runBash(ctx, "echo first; sleep 2; echo second", dir, "", nil, 1, os.Environ(), log, nil, fg, s.adoptJob)
		res <- result{out, exit, run}
	}()
	waitFor(t, "the command's first line", func() bool {
		b, _ := os.ReadFile(log)
		return strings.Contains(string(b), "first")
	})
	if n := s.BackgroundCommands(); n != 1 {
		t.Fatalf("BackgroundCommands asked %d commands, want 1", n)
	}
	var r result
	select {
	case r = <-res:
	case <-time.After(5 * time.Second):
		t.Fatal("runBash did not return after the command was backgrounded")
	}
	s.delFg(fg)
	if !r.run.Backgrounded || r.exit != 0 || !strings.Contains(r.out, "first") || !strings.Contains(r.out, "moved to the background as job 1") {
		t.Fatalf("result %+v", r)
	}
	// The turn ends and the 1s timeout passes: the job is not killed.
	cancel()
	j := s.findJob(1)
	if j == nil {
		t.Fatal("no job 1")
	}
	select {
	case <-j.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the job never ended")
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "second") {
		t.Errorf("the command was killed before it finished; log: %q", b)
	}
	if j.exit != 0 {
		t.Errorf("exit code %d, want 0", j.exit)
	}
	if notes := s.takeNotices(1); len(notes) == 0 || !strings.Contains(strings.Join(notes, "\n"), "exited with code 0") {
		t.Errorf("no exit notice: %q", notes)
	}
}

// With no free job slot the command stays in the foreground and finishes there.
func TestBackgroundWithNoJobSlotKeepsWaiting(t *testing.T) {
	s := newSession(t, fakellm.New(t))
	t.Cleanup(s.Close)
	js := s.jobSet()
	js.mu.Lock()
	js.starting = maxJobs
	js.mu.Unlock()
	dir := t.TempDir()
	fg := newFgCmd()
	s.addFg(fg)
	go func() {
		time.Sleep(300 * time.Millisecond)
		fg.background()
	}()
	out, exit, run := runBash(context.Background(), "sleep 1; echo end", dir, "", nil, 20, os.Environ(), filepath.Join(dir, "o.log"), nil, fg, s.adoptJob)
	if run.Backgrounded || exit != 0 || !strings.Contains(out, "end") {
		t.Errorf("out=%q exit=%d run=%+v", out, exit, run)
	}
}
