package agent

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// dropResults is a command that shortens the results of the first two calls.
const dropResults = `python3 - <<'EOF'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[2]["content"][0]["content"] = "x"
m[2]["content"][1]["content"] = "x"
json.dump(m, open(p, "w"))
EOF`

func u(in, cr, cw int) *fakellm.Usage { return &fakellm.Usage{In: in, CacheRead: cr, CacheWrite: cw} }

func TestEditEventCountsWhatWasRemoved(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"seq 1 300", "seq 1 400"}, Usage: u(10, 0, 990)},
		fakellm.Step{Commands: []string{dropResults}, Usage: u(10, 1000, 90)},
		fakellm.Step{Text: "ok", Usage: u(0, 100, 200)},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
		t.Fatal(err)
	}
	// The conversation before the edit is kept, with what the edit removed.
	saved, err := os.ReadFile(filepath.Join(s.Dir, "edits", "0002.json"))
	if err != nil || !strings.Contains(string(saved), `300\n[exit code: 0]`) {
		t.Errorf("the conversation before the edit was not saved whole: %v", err)
	}
	var e Event
	for _, ev := range readEvents(t, s) {
		if ev.Type == "edit" {
			e = ev
		}
	}
	if e.Outcome != "adopted" || e.ToolResults != 2 || e.ToolResultBytes != (1092-1+14)+(1492-1+14) /* each output ends with the exit-code line */ ||
		e.MessagesShortened != 1 || e.MessagesRemoved != 0 || e.MessagesAdded != 0 ||
		e.AssistantTexts != 0 || e.UserTexts != 0 || e.ImageRemoved ||
		e.ContextBefore != 1100 || e.ContextAfter != 300 || e.PriceCacheWrite != 5 || e.PriceCacheRead != 0.2 ||
		e.ResultsTokens <= 0 || e.ResultsTokens >= e.ContextBefore {
		t.Errorf("edit event: %+v", e)
	}
}

func TestEditRemovingMessagesAndText(t *testing.T) {
	drop := `python3 - <<'EOF'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[0]["content"] = "t"
del m[1:]
json.dump(m, open(p, "w"))
EOF`
	f := fakellm.New(t,
		fakellm.Step{Text: "some long assistant text, explaining", Commands: []string{"seq 1 300"}},
		fakellm.Step{Commands: []string{drop}},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "a long task description", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	var e Event
	for _, ev := range readEvents(t, s) {
		if ev.Type == "edit" {
			e = ev
		}
	}
	if e.MessagesRemoved != 2 || e.MessagesShortened != 1 || e.ToolResults != 1 || e.AssistantTexts != 1 ||
		e.AssistantBytes != len("some long assistant text, explaining") ||
		e.UserTexts != 1 || e.UserBytes != len("a long task description")-1 {
		t.Errorf("edit event: %+v", e)
	}
	// The log has the counts, never the content.
	for _, ev := range readEvents(t, s) {
		if strings.Contains(ev.Command, "long assistant") {
			t.Errorf("content in the log: %+v", ev)
		}
	}
}

func rereads(t *testing.T, s *Session) []Event {
	var out []Event
	for _, ev := range readEvents(t, s) {
		if ev.Type == "reread" {
			out = append(out, ev)
		}
	}
	return out
}

func TestRereadAfterAnEdit(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"seq 1 300", "seq 1 400"}},
		fakellm.Step{Commands: []string{dropResults}},
		fakellm.Step{Commands: []string{"seq 1 300"}},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
		t.Fatal(err)
	}
	r := rereads(t, s)
	if len(r) != 1 || r[0].Turn != 3 || r[0].CallsSinceEdit != 1 {
		t.Errorf("rereads: %+v", r)
	}
	// The model is not told.
	if strings.Contains(strings.Join(f.Messages(3), ""), "reread") {
		t.Error("the model was told about the re-read")
	}
}

func TestRereadSurvivesANewProcess(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"seq 1 300", "seq 1 400"}},
		fakellm.Step{Commands: []string{dropResults}},
		fakellm.Step{Text: "ok"},
		fakellm.Step{Commands: []string{"seq 1 400"}},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
		t.Fatal(err)
	}
	s2, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Prompt(context.Background(), "again", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if r := rereads(t, s2); len(r) != 1 || r[0].CallsSinceEdit != 2 {
		t.Errorf("rereads: %+v", r)
	}
}

func TestNoRereadWithoutAnEdit(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"seq 1 300"}},
		fakellm.Step{Commands: []string{"seq 1 300"}},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if r := rereads(t, s); len(r) != 0 {
		t.Errorf("rereads: %+v", r)
	}
}

func TestLabelsFromMeta(t *testing.T) {
	meta := map[string]json.RawMessage{
		"ticket":      json.RawMessage(`"T-1"`),
		"repo":        json.RawMessage(`"` + strings.Repeat("é", 200) + `"`),
		"project":     json.RawMessage(`"` + strings.Repeat("x", 201) + `"`),
		"sandbox":     json.RawMessage(`7`),
		"requester":   json.RawMessage(`"ann\nrow"`),
		"tier":        json.RawMessage(`"strong"`),
		"pullRequest": json.RawMessage(`"12"`),
	}
	got := LabelsFromMeta(meta)
	want := map[string]string{"ticket": "T-1", "repo": strings.Repeat("é", 200), "pullRequest": "12"}
	if !maps.Equal(got, want) {
		t.Errorf("labels = %v", got)
	}
	if l, err := ParseLabels([]string{"ticket=T-2", "repo=a=b"}); err != nil || l["repo"] != "a=b" || l["ticket"] != "T-2" {
		t.Errorf("ParseLabels = %v, %v", l, err)
	}
	for _, bad := range []string{"ticket", "colour=red", "ticket=" + strings.Repeat("x", 201), "ticket=a\tb"} {
		if _, err := ParseLabels([]string{bad}); err == nil {
			t.Errorf("ParseLabels(%q) should fail", bad)
		}
	}
}

func TestLabelsAreSavedAndForked(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "ok"})
	s := newSession(t, f)
	s.Meta.Labels = map[string]string{"ticket": "T-9"}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(s.cfg, s.Dir)
	if err != nil || loaded.Meta.Labels["ticket"] != "T-9" {
		t.Fatalf("loaded labels: %v, %v", loaded.Meta.Labels, err)
	}
	fork, err := Fork(s.cfg, s.Dir, false)
	if err != nil {
		t.Fatal(err)
	}
	fork.Meta.Labels["x"] = "y"
	if fork.Meta.Labels["ticket"] != "T-9" || s.Meta.Labels["x"] != "" {
		t.Errorf("fork labels: %v", fork.Meta.Labels)
	}
}
