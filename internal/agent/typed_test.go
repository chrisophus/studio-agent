package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// A command the person typed runs with no model call, streams as a command
// does, is logged as the person's, and reaches the model with the next prompt.
func TestRunTypedNoModelCallAndModelSeesItNextTurn(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "ok"})
	s := newSession(t, f)
	var started, ended []string
	ev := Events{
		ToolStart: func(id, command string, _ int) { started = append(started, command) },
		ToolEnd:   func(id, out string, exit int, _ time.Duration) { ended = append(ended, out) },
	}
	r := s.RunTyped(context.Background(), "echo hi", ev)
	if r.Exit != 0 || !strings.Contains(r.Output, "hi") {
		t.Fatalf("result: %+v", r)
	}
	if f.Requests() != 0 {
		t.Errorf("the typed command made %d model calls", f.Requests())
	}
	if len(started) != 1 || started[0] != "echo hi" || len(ended) != 1 || !strings.Contains(ended[0], "hi") {
		t.Errorf("tool events: started %q, ended %q", started, ended)
	}
	var cmd *Event
	for _, e := range readEvents(t, s) {
		if e.Type == "command" {
			cmd = &e
		}
	}
	if cmd == nil || cmd.By != "person" || cmd.Command != "echo hi" || cmd.Seconds <= 0 {
		t.Fatalf("command event: %+v", cmd)
	}
	if _, err := s.Prompt(context.Background(), "what did that print?", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	last := f.Messages(0)
	got := last[len(last)-1]
	if !strings.Contains(got, "what did that print?") || !strings.Contains(got, "$ echo hi") || !strings.Contains(got, `\nhi`) {
		t.Errorf("the model's first request lacks the command and its output: %s", got)
	}
}

// A typed command skips the gate but not the sandbox.
func TestRunTypedRunsInTheSandbox(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	if r := s.RunTyped(context.Background(), "ls", Events{}); r.Exit != 0 || !strings.Contains(r.Output, "a.txt") {
		t.Errorf("ls in the box: %+v", r)
	}
	if r := s.RunTyped(context.Background(), "echo x > /usr/typed.txt", Events{}); r.Exit == 0 {
		t.Errorf("a typed command wrote outside the box: %+v", r)
	}
	if r := s.RunTyped(context.Background(), "echo x > "+filepath.Join(home, "x.txt"), Events{}); r.Exit != 0 {
		t.Fatalf("write to the scratch home: %+v", r)
	}
}
