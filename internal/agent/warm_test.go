package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// While the prompt cache is warm the summary is one more message in the
// conversation's own request: same system prompt, tools and messages, so the
// model reads them from the cache, and the cache mark stays on the last
// message of the previous request so that nothing new is written.
func TestWarmSummaryContinuesTheConversation(t *testing.T) {
	cheap := fakellm.New(t, fakellm.Step{Text: "ok"})
	s, f := tierMoveSession(t, 25000, []fakellm.Step{{Text: "WARM-NOTES", Usage: &fakellm.Usage{In: 500, Out: 20}}}, cheap)
	before := len(s.messages)
	last := f.Requests() - 1
	reqs := f.Requests()
	r, err := s.SetTier(context.Background(), "cheap", true)
	if err != nil || r.Err != nil || r.By != "main" {
		t.Fatalf("result = %+v, %v", r, err)
	}
	if f.Requests() != reqs+1 {
		t.Fatalf("%d requests, want one more", f.Requests()-reqs)
	}
	if f.System(reqs) != f.System(last) || f.Tools(reqs) != f.Tools(last) {
		t.Errorf("the summary request must share system prompt and tools with the conversation's")
	}
	msgs := f.Messages(reqs)
	if len(msgs) != before+1 {
		t.Fatalf("%d messages, want the %d of the conversation plus the instruction", len(msgs), before)
	}
	if ask := msgs[len(msgs)-1]; !strings.Contains(ask, "Stop here and do not run any command") || !strings.Contains(ask, "Another model takes over") {
		t.Errorf("instruction: %s", ask)
	}
	if n := strings.Count(f.Field(reqs, "messages"), "cache_control"); n != 1 {
		t.Errorf("%d cache marks on messages, want 1 (on the prefix)", n)
	}
	if strings.Contains(msgs[len(msgs)-1], "cache_control") {
		t.Errorf("the instruction must not carry the mark")
	}
	if strings.Count(f.Field(reqs, "system"), "cache_control") != 1 {
		t.Errorf("the system prompt keeps its mark")
	}
	if !strings.Contains(string(s.messages[0]), "WARM-NOTES") {
		t.Errorf("first message after compacting: %s", s.messages[0])
	}
}

// With the cache cold there is nothing to read, so the summary is the
// stand-alone request, and it writes no cache.
func TestColdSummaryWritesNoCache(t *testing.T) {
	cheap := fakellm.New(t, fakellm.Step{Text: "ok"})
	s, f := tierMoveSession(t, 25000, []fakellm.Step{{Text: "COLD-NOTES", Usage: &fakellm.Usage{In: 500, Out: 20}}}, cheap)
	s.Meta.LastCallAt = time.Now().Add(-3 * time.Hour)
	reqs := f.Requests()
	if r, err := s.SetTier(context.Background(), "cheap", true); err != nil || r.Err != nil {
		t.Fatalf("result = %+v, %v", r, err)
	}
	if f.Requests() != reqs+1 {
		t.Fatalf("%d requests, want one more", f.Requests()-reqs)
	}
	if strings.Contains(f.Field(reqs, "messages"), "cache_control") || strings.Contains(f.Field(reqs, "system"), "cache_control") {
		t.Errorf("a stand-alone summary must not mark anything for the cache")
	}
	if f.Tools(reqs) != "" {
		t.Errorf("a stand-alone summary has no tools: %s", f.Tools(reqs))
	}
}

// The cache belongs to the exact messages the last call sent: once they
// change, a warm request would write the whole history, so it is not used.
func TestWarmSummarySkippedWhenHistoryChanged(t *testing.T) {
	cheap := fakellm.New(t, fakellm.Step{Text: "ok"})
	s, f := tierMoveSession(t, 25000, []fakellm.Step{{Text: "NOTES", Usage: &fakellm.Usage{In: 500, Out: 20}}}, cheap)
	s.warmPrint = "changed"
	reqs := f.Requests()
	if r, err := s.SetTier(context.Background(), "cheap", true); err != nil || r.Err != nil {
		t.Fatalf("result = %+v, %v", r, err)
	}
	if strings.Contains(f.Field(reqs, "messages"), "cache_control") || f.Tools(reqs) != "" {
		t.Errorf("expected the stand-alone summary")
	}
}
