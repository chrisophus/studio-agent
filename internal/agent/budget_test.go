package agent

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// budgetSession is a session on opus (in $4, out $20 per million tokens) whose
// requests may ask for at most maxTokens.
func budgetSession(t *testing.T, f *fakellm.Model, model string, maxTokens int, maxCost float64) (*Session, error) {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, MaxCost: maxCost, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: model, MaxTokens: maxTokens},
	}}
	return New(cfg, Options{Cwd: t.TempDir()})
}

const addLedger = `echo '{"kind":"ask","cost":%s}' >> "$STUDIO_AGENT_SESSION/ledger.jsonl"`

func TestSpendLimitCutsMaxTokensThenStops(t *testing.T) {
	big := &fakellm.Usage{In: 10, CacheRead: 100, CacheWrite: 5, Out: 5000} // $0.100085
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}, Usage: big},
		fakellm.Step{Commands: []string{"echo b"}, Usage: big},
		fakellm.Step{Text: "never asked"})
	s, err := budgetSession(t, f, "claude-opus-5-5", 10000, 0)
	if err != nil {
		t.Fatal(err)
	}
	var streamed strings.Builder
	res, err := s.Prompt(context.Background(), "go", nil, Events{MaxCost: 0.30, Text: func(d string) { streamed.WriteString(d) }})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopCostLimit || !res.CostLimitReached || f.Requests() != 2 {
		t.Fatalf("stop %q, %d requests, want %q after 2", res.Stop, f.Requests(), StopCostLimit)
	}
	for _, want := range []string{"spend limit of $0.30", "$0.20 spent", "unfinished"} {
		if !strings.Contains(res.Text, want) {
			t.Errorf("reply %q lacks %q", res.Text, want)
		}
	}
	if !strings.Contains(streamed.String(), "spend limit") {
		t.Errorf("the driver was not shown the reply: %q", streamed.String())
	}
	// First call: the worst case ($0.20) fits, so the tier's own limit stands.
	if got := f.Field(0, "max_tokens"); got != "10000" {
		t.Errorf("first max_tokens = %s, want 10000", got)
	}
	// Second call: $0.30 - $0.100085 left, less the input at the cache write
	// price (5115 tokens at $5/M), pays for 8717 output tokens.
	n, _ := strconv.Atoi(f.Field(1, "max_tokens"))
	if n < 8700 || n > 8730 {
		t.Errorf("second max_tokens = %d, want about 8717", n)
	}
	if res.Cost < 0.19 || res.Cost > 0.21 {
		t.Errorf("prompt cost %v", res.Cost)
	}
}

func TestHelperSpendCountsTowardTheLimit(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{strings.Replace(addLedger, "%s", "0.25", 1)}}, fakellm.Step{Text: "never asked"})
	s, err := budgetSession(t, f, "claude-opus-5-5", 10000, 0)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Prompt(context.Background(), "go", nil, Events{MaxCost: 0.30})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != StopCostLimit || f.Requests() != 1 {
		t.Fatalf("stop %q after %d requests; the helper's $0.25 should leave too little", res.Stop, f.Requests())
	}
	if !strings.Contains(res.Text, "$0.25 spent") {
		t.Errorf("reply = %q", res.Text)
	}
}

func TestConfigMaxCostBindsAndPromptLimitWins(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{strings.Replace(addLedger, "%s", "0.25", 1)}}, fakellm.Step{Text: "fine"})
	s, err := budgetSession(t, f, "claude-opus-5-5", 10000, 0.30)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Prompt(context.Background(), "go", nil, Events{MaxCost: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != llm.StopEnd {
		t.Errorf("a prompt limit of $5 should win over max_cost $0.30, stop = %q", res.Stop)
	}
}

func TestStatusLineShowsMoneyLeftAndNotesOnce(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}},
		fakellm.Step{Commands: []string{strings.Replace(addLedger, "%s", "0.85", 1)}},
		fakellm.Step{Commands: []string{"echo c"}},
		fakellm.Step{Text: "done"})
	s, err := budgetSession(t, f, "claude-opus-5-5", 1000, 0)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Prompt(context.Background(), "go", nil, Events{MaxCost: 1})
	if err != nil || res.Stop != llm.StopEnd {
		t.Fatalf("%+v %v", res, err)
	}
	if m := f.Messages(1)[2]; !strings.Contains(m, " | $1.00 left") || strings.Contains(m, "spend limit is left") {
		t.Errorf("first status line: %s", m)
	}
	if m := f.Messages(2)[4]; !strings.Contains(m, " | $0.15 left") || !strings.Contains(m, "of this prompt's $1.00 spend limit is left") {
		t.Errorf("second status line lacks the money left and the note: %s", m)
	}
	if m := f.Messages(3)[6]; !strings.Contains(m, " left") || strings.Contains(m, "spend limit is left") {
		t.Errorf("the note came twice: %s", m)
	}
}

func TestNoLimitMeansNoMoneyField(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo a"}}, fakellm.Step{Text: "done"})
	s, err := budgetSession(t, f, "claude-opus-5-5", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if m := f.Messages(1)[2]; strings.Contains(m, "left") {
		t.Errorf("status line mentions a limit: %s", m)
	}
}

func TestUnpricedModelShowsUnknownCostAndRefusesALimit(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo a"}}, fakellm.Step{Text: "done"})
	s, err := budgetSession(t, f, "mystery-1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Prompt(context.Background(), "go", nil, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if m := f.Messages(1)[2]; !strings.Contains(m, " | $? | ") {
		t.Errorf("status line should show $?: %s", m)
	}
	if !res.CostUnknown || !s.CostUnknown() || s.CostText() != "$?" || !s.Usage().CostUnknown {
		t.Errorf("cost unknown: result %v session %v", res.CostUnknown, s.CostUnknown())
	}
	// A limit given for one prompt is refused without a model call.
	before := f.Requests()
	_, err = s.Prompt(context.Background(), "again", nil, Events{MaxCost: 1})
	if err == nil || !strings.Contains(err.Error(), "tiers.strong.price") || f.Requests() != before {
		t.Errorf("prompt with a limit on an unpriced model: err %v, %d new requests", err, f.Requests()-before)
	}
	// So is a configured one, when the session starts.
	if _, err := budgetSession(t, f, "mystery-1", 0, 2); err == nil || !strings.Contains(err.Error(), "tiers.strong.price") {
		t.Errorf("session with max_cost on an unpriced model: %v", err)
	}
	// A configured price makes the model priced.
	cfg := &config.Config{Main: "strong", MaxCost: 2, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "mystery-1", Price: &llm.Price{In: 1, Out: 1}},
	}}
	if _, err := New(cfg, Options{Cwd: t.TempDir()}); err != nil {
		t.Errorf("priced model refused: %v", err)
	}
}

func TestHelperOnUnpricedModelMakesCostUnknown(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "ok"})
	s, err := budgetSession(t, f, "claude-opus-5-5", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	charge(s.Dir, "ask", "mystery-1", llm.Usage{}, 0, nil, pricedExtra(llm.Model{Model: "mystery-1"}, map[string]any{"tier": "cheap"}))
	if !s.CostUnknown() || s.CostText() != "$?" {
		t.Error("an unpriced helper call should make the cost unknown")
	}
}

// A sub-agent started by a prompt with a limit gets what the prompt has left,
// and its own prompt ends there.
func TestSubAgentIsBoundByWhatTheParentHasLeft(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}, Usage: &fakellm.Usage{In: 10, Out: 8000}}, // sonnet: $0.08
		fakellm.Step{Text: "never asked"})
	s, err := budgetSession(t, f, "claude-opus-5-5", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	m := s.cfg.Tiers["strong"]
	m.MaxTokens = 8000
	s.cfg.Tiers["medium"] = m
	m.Model = "claude-sonnet-5-5"
	s.cfg.Tiers["medium"] = m
	// The parent's prompt has a $0.30 limit and has spent $0.20.
	charge(s.Dir, "ask", "x", llm.Usage{}, 0.20, nil, nil)
	s.bud = budget{limit: 0.30}
	res, err := helperSub(context.Background(), s.cfg, s.Dir, HelperRequest{Kind: "sub", Text: "work", Cwd: t.TempDir()}, s)
	if err == nil || !strings.Contains(err.Error(), StopCostLimit) {
		t.Fatalf("sub result %+v, err %v; want it to end at the limit", res, err)
	}
	if f.Requests() != 1 {
		t.Errorf("the sub made %d calls, want 1: $0.10 left cannot pay for a second", f.Requests())
	}
	// Nothing left: the sub is not started with an allowance of its own.
	charge(s.Dir, "ask", "x", llm.Usage{}, 0.30, nil, nil)
	if got := s.subLimit(); got <= 0 || got > 1e-6 {
		t.Errorf("subLimit with nothing left = %v, want a token amount above 0", got)
	}
}
