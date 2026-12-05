package agent

import (
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/llm"
)

func TestEditPayoffLine(t *testing.T) {
	price := llm.Price{CacheWrite: 5, CacheRead: 0.5}
	// 60,000 tokens before, 2,000 of new results, 17,000 after: 45,000 removed.
	// Writing 17,000 tokens costs 17000*(5-0.5)/1e6 = $0.0765 more than reading
	// them; 45,000 fewer tokens read saves $0.0225 a call: paid back in 4.
	reply := &llm.Reply{Usage: llm.Usage{CacheWrite: 17000}}
	got := editPayoff(editStat{contextBefore: 60000, resultsTokens: 2000}, reply, price)
	for _, want := range []string{"removed about 45000 tokens", "$0.076", "about 4 more model calls"} {
		if !strings.Contains(got, want) {
			t.Errorf("payoff line %q lacks %q", got, want)
		}
	}
	// An edit that removed nothing says nothing.
	grew := &llm.Reply{Usage: llm.Usage{In: 70000}}
	if got := editPayoff(editStat{contextBefore: 60000}, grew, price); got != "" {
		t.Errorf("an edit that removed nothing said %q", got)
	}
}
