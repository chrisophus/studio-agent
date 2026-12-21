package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// Each model event says how much of its request was the last one's, so a
// call that read nothing from the cache can be put down to the API or to a
// change in the request.
func TestModelEventComparesTheRequestWithTheLast(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo one"}},
		fakellm.Step{Commands: []string{"echo two"}},
		fakellm.Step{Text: "Done."})
	s, err := New(guidedConfig(t, f, nil, nil), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	events, err := ReadEvents(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []RequestPrefix
	for _, e := range events {
		if e.Type == "model" && e.Prefix != nil {
			got = append(got, *e.Prefix)
		}
	}
	if len(got) != 3 {
		t.Fatalf("%d model events with a prefix, want 3", len(got))
	}
	if got[0].Last != 0 || got[0].Kept != 0 || got[0].SameSystem {
		t.Errorf("first call: %+v", got[0])
	}
	for i, p := range got[1:] {
		if !p.SameSystem || p.Kept != p.Last || p.Messages <= p.Last || p.System != got[0].System {
			t.Errorf("call %d only added to the last request but reads %+v", i+2, p)
		}
	}
	// A change to an earlier message shows as kept short of last.
	s.messages[1] = json.RawMessage(`{"role":"assistant","content":"changed"}`)
	if p := s.fingerprint(); p.Kept != 1 || p.Last != got[2].Messages || !p.SameSystem {
		t.Errorf("after a change at message 1: %+v", p)
	}
	s.Meta.System += " more"
	if p := s.fingerprint(); p.SameSystem {
		t.Errorf("a changed system prompt reads as the same: %+v", p)
	}
}
