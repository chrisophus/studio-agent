package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func readEvents(t *testing.T, s *Session) []Event {
	t.Helper()
	events, err := ReadEvents(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func types(events []Event) string {
	var out []string
	for _, e := range events {
		name := e.Type
		if e.Phase != "" {
			name += " " + e.Phase
		}
		if e.Outcome != "" {
			name += " " + e.Outcome
		}
		out = append(out, name)
	}
	return strings.Join(out, ", ")
}

func TestTwoTurnPromptWritesItsEvents(t *testing.T) {
	long := strings.Repeat("x", 300)
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo hi", "exit 3", "echo " + long + " >/dev/null"}},
		fakellm.Step{Text: "Done."},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	events := readEvents(t, s)
	want := "prompt start, model, command, command, command, model, prompt end"
	if got := types(events); got != want {
		t.Fatalf("events: %s, want %s", got, want)
	}
	for _, e := range events {
		if e.Time.IsZero() || e.Time.Location().String() != "UTC" {
			t.Errorf("%s event has time %v", e.Type, e.Time)
		}
	}
	m1, m2 := events[1], events[5]
	u := llm.Usage{In: 10, CacheRead: 100, CacheWrite: 5, Out: 20}
	if m1.Tier != "strong" || m1.Model != "claude-opus-5-5" || m1.Turn != 1 || m1.Usage != u || m1.Cost <= 0 ||
		m1.Stop != llm.StopTool || m1.ToolCalls != 3 || m1.Retries != 0 || m1.Error != "" ||
		m1.Seconds <= 0 || m1.FirstByteS <= 0 || m1.FirstByteS > m1.Seconds {
		t.Errorf("first model event: %+v", m1)
	}
	if m2.Turn != 2 || m2.Stop != llm.StopEnd || m2.ToolCalls != 0 {
		t.Errorf("second model event: %+v", m2)
	}
	c1, c2, c3 := events[2], events[3], events[4]
	if c1.Turn != 1 || c1.Command != "echo hi" || c1.Exit != 0 || c1.OutputBytes != 3 || c1.Cut || c1.TimedOut || c1.Cancelled || c1.Seconds <= 0 {
		t.Errorf("first command event: %+v", c1)
	}
	if c2.Exit != 3 || c2.OutputBytes != 0 {
		t.Errorf("second command event: %+v", c2)
	}
	if len(c3.Command) != 200 || !strings.HasPrefix(c3.Command, "echo xxx") {
		t.Errorf("a long command should be cut to 200 bytes: %d bytes", len(c3.Command))
	}
	end := events[6]
	if end.Stop != llm.StopEnd || end.Seconds <= 0 || end.Usage.Out != 40 || end.Cost != s.Cost() {
		t.Errorf("prompt end event: %+v", end)
	}
}

func TestEditEvents(t *testing.T) {
	// The model drops the long output; the API takes the edited history.
	edit := `python3 - <<'EOF'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[2]["content"][0]["content"] = "(removed)"
json.dump(m, open(p, "w"))
EOF`
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"seq 1 500"}},
		fakellm.Step{Commands: []string{edit}},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
		t.Fatal(err)
	}
	events := readEvents(t, s)
	want := "prompt start, model, command, model, command, model, edit adopted, prompt end"
	if got := types(events); got != want {
		t.Fatalf("events: %s, want %s", got, want)
	}
	e := events[6]
	if e.MessagesBefore != 3 || e.MessagesAfter != 3 || e.FirstChanged != 2 || e.BytesAfter >= e.BytesBefore {
		t.Errorf("edit event: %+v", e)
	}
}

func TestRefusedAndUnusableEditEvents(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{`echo '[{"role":"user","content":"rewritten"}]' > "$STUDIO_AGENT_SESSION/transcript.json"`}},
		fakellm.Step{Status: 400, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"bad history"}}`},
		fakellm.Step{Commands: []string{`echo 'not json' > "$STUDIO_AGENT_SESSION/transcript.json"`}},
		fakellm.Step{Text: "fine"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "original task", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	events := readEvents(t, s)
	want := "prompt start, model, command, model, edit refused, model, command, edit unusable, model, prompt end"
	if got := types(events); got != want {
		t.Fatalf("events: %s, want %s", got, want)
	}
	refused, unusable := events[4], events[7]
	if refused.MessagesBefore != 1 || refused.MessagesAfter != 1 || refused.FirstChanged != 0 || refused.BytesAfter == 0 {
		t.Errorf("refused edit: %+v", refused)
	}
	if events[3].Error == "" || !strings.Contains(events[3].Error, "400") {
		t.Errorf("the refused request is a failed model call: %+v", events[3])
	}
	if unusable.BytesAfter != len("not json\n") || unusable.MessagesAfter != 0 {
		t.Errorf("unusable edit: %+v", unusable)
	}
}

func TestFailedModelCallIsRecorded(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"true"}},
		fakellm.Step{Status: 500, Body: `{"error":"down"}`},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err == nil {
		t.Fatal("the prompt should fail")
	}
	events := readEvents(t, s)
	if got, want := types(events), "prompt start, model, command, model, prompt end"; got != want {
		t.Fatalf("events: %s, want %s", got, want)
	}
	failed, end := events[3], events[4]
	if failed.Turn != 2 || !strings.Contains(failed.Error, "500") || failed.Usage != (llm.Usage{}) || failed.Stop != "" || failed.Cost != 0 {
		t.Errorf("failed model event: %+v", failed)
	}
	if end.Stop != "error" || !strings.Contains(end.Error, "500") || end.Usage.Out != 20 {
		t.Errorf("prompt end event: %+v", end)
	}
}

func TestEventLogWriteErrorNeverFailsAPrompt(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"true"}}, fakellm.Step{Text: "fine"})
	s := newSession(t, f)
	// A directory where the log should be makes every write fail.
	if err := os.Mkdir(filepath.Join(s.Dir, EventsFile), 0o700); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	res, err := s.Prompt(context.Background(), "go", nil, Events{})
	os.Stderr = stderr
	w.Close()
	if err != nil || res.Text != "fine" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	buf := make([]byte, 4096)
	n, _ := r.Read(buf)
	if got := strings.Count(string(buf[:n]), "event log"); got != 1 {
		t.Errorf("want the error reported once, got: %q", buf[:n])
	}
}

func TestEditUnsettledWhenTheNextCallFails(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"seq 1 300"}},
		fakellm.Step{Commands: []string{dropResults}},
		fakellm.Step{Status: 502, Body: "bad gateway"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err == nil {
		t.Fatal("want the 502")
	}
	events := readEvents(t, s)
	want := "prompt start, model, command, model, command, model, edit unsettled, prompt end"
	if got := types(events); got != want {
		t.Fatalf("events: %s, want %s", got, want)
	}
	if e := events[6]; e.ContextAfter != 0 || e.PriceCacheRead != 0 || e.ContextBefore == 0 {
		t.Errorf("unsettled edit: %+v", e)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "watch.json")); err == nil {
		t.Error("an unsettled edit is not watched for rereads")
	}
}
