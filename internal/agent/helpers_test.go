package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func TestCheckSubTier(t *testing.T) {
	for _, c := range []struct {
		tier, why string
		fails     bool
	}{
		{"", "", false},
		{"medium", "", false},
		{"cheap", "", false},
		{"strong", "", true},
		{"strong", "  ", true},
		{"Strong", "", true},
		{"auto", "", true},
		{"AUTO", "", true},
		{"strong", "needs deep reasoning", false},
		{"auto", "needs deep reasoning", false},
	} {
		err := CheckSubTier(c.tier, c.why)
		if (err != nil) != c.fails {
			t.Errorf("CheckSubTier(%q, %q) = %v, want failure %v", c.tier, c.why, err, c.fails)
		}
	}
}

func searchConfig(cheap, medium, strong llm.Model) *config.Config {
	return &config.Config{Main: "strong", Tiers: map[string]llm.Model{"cheap": cheap, "medium": medium, "strong": strong}}
}

func TestSearchRequestAndLedger(t *testing.T) {
	llm.Retries = 0
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, fakellm.Step{Text: "1. Go\n   https://go.dev\n   The Go site.",
		Usage: &fakellm.Usage{In: 100, Out: 50, Searches: 2}})
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-haiku-5-5"}
	dir := t.TempDir()
	res := RunHelper(context.Background(), searchConfig(m, llm.Model{API: "openai"}, llm.Model{API: "openai"}), dir,
		HelperRequest{Kind: "search", Text: "golang", N: 3})
	if res.Error != "" || !strings.Contains(res.Stdout, "https://go.dev") {
		t.Fatalf("result = %+v", res)
	}
	tools := f.Tools(0)
	if !strings.Contains(tools, `"web_search_20260318"`) || !strings.Contains(tools, `"max_uses":3`) {
		t.Errorf("tools = %s", tools)
	}
	if sys := f.System(0); !strings.Contains(sys, "The current date is ") || !strings.Contains(sys, time.Now().Format("2006")) {
		t.Errorf("the search is not told today's date: %s", sys)
	}
	msg := strings.Join(f.Messages(0), "\n")
	if !strings.Contains(msg, "golang") || !strings.Contains(msg, "at most 3") {
		t.Errorf("messages = %s", msg)
	}
	ledger, _ := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
	for _, want := range []string{`"kind":"search"`, `"tier":"cheap"`, `"searches":2`, `"model":"claude-haiku-5-5"`} {
		if !strings.Contains(string(ledger), want) {
			t.Errorf("ledger lacks %s: %s", want, ledger)
		}
	}
	// Two searches at $0.01 plus 100 in and 50 out tokens at haiku prices.
	if got, want := LedgerCost(dir), 0.02+(100*0.10+50*0.50)/1e6; got < want-1e-9 || got > want+1e-9 {
		t.Errorf("ledger cost = %v, want %v", got, want)
	}
}

func TestSearchFallsBackToTheNextAnthropicTier(t *testing.T) {
	llm.Retries = 0
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, fakellm.Step{Text: "result"})
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-sonnet-5-5"}
	dir := t.TempDir()
	cfg := searchConfig(llm.Model{API: "openai"}, m, m)
	if got := SearchTier(cfg); got != "medium" {
		t.Fatalf("SearchTier = %q", got)
	}
	if res := RunHelper(context.Background(), cfg, dir, HelperRequest{Kind: "search", Text: "q"}); res.Error != "" {
		t.Fatal(res.Error)
	}
	ledger, _ := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
	if !strings.Contains(string(ledger), `"tier":"medium"`) {
		t.Errorf("ledger: %s", ledger)
	}
	cfg = searchConfig(llm.Model{API: "openai"}, llm.Model{API: "openai"}, m)
	if got := SearchTier(cfg); got != "strong" {
		t.Errorf("SearchTier = %q, want strong", got)
	}
}

const blockedBody = `{"type":"error","error":{"type":"permission_error","message":"Tool type is blocked for model 'claude-haiku-5-5'","litellm_error_type":"auth_error"}}`

func TestSearchFallsBackWhenTheToolIsBlocked(t *testing.T) {
	llm.Retries = 0
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, fakellm.Step{Status: 403, Body: blockedBody}, fakellm.Step{Text: "from medium"})
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-sonnet-5-5"}
	dir := t.TempDir()
	res := RunHelper(context.Background(), searchConfig(m, m, m), dir, HelperRequest{Kind: "search", Text: "q"})
	if res.Error != "" || !strings.Contains(res.Stdout, "from medium") || !strings.Contains(res.Stderr, "medium tier") {
		t.Fatalf("result = %+v", res)
	}
	ledger, _ := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
	if !strings.Contains(string(ledger), `"tier":"medium"`) {
		t.Errorf("ledger: %s", ledger)
	}
}

func TestSearchReportsEveryBlockedTier(t *testing.T) {
	llm.Retries = 0
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, fakellm.Step{Status: 403, Body: blockedBody}, fakellm.Step{Status: 403, Body: blockedBody}, fakellm.Step{Status: 403, Body: blockedBody})
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-sonnet-5-5"}
	res := RunHelper(context.Background(), searchConfig(m, m, m), t.TempDir(), HelperRequest{Kind: "search", Text: "q"})
	for _, tier := range []string{"cheap", "medium", "strong"} {
		if !strings.Contains(res.Error, "the "+tier+" tier") {
			t.Errorf("error lacks %s: %q", tier, res.Error)
		}
	}
	if f.Requests() != 3 {
		t.Errorf("requests = %d", f.Requests())
	}
}

func TestSearchDoesNotFallBackOnOtherErrors(t *testing.T) {
	llm.Retries = 0
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, fakellm.Step{Status: 500, Body: `{"type":"error","error":{"type":"api_error","message":"boom"}}`}, fakellm.Step{Text: "x"})
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-sonnet-5-5"}
	res := RunHelper(context.Background(), searchConfig(m, m, m), t.TempDir(), HelperRequest{Kind: "search", Text: "q"})
	if !strings.Contains(res.Error, "500") || f.Requests() != 1 {
		t.Errorf("error = %q after %d requests", res.Error, f.Requests())
	}
}

func TestSearchNeedsAnAnthropicTier(t *testing.T) {
	o := llm.Model{API: "openai", Model: "x"}
	cfg := searchConfig(o, o, o)
	if SearchTier(cfg) != "" {
		t.Error("an OpenAI-only config can search")
	}
	dir := t.TempDir()
	res := RunHelper(context.Background(), cfg, dir, HelperRequest{Kind: "search", Text: "q"})
	if !strings.Contains(res.Error, "search needs a tier that can search") {
		t.Errorf("error = %q", res.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "ledger.jsonl")); err == nil {
		t.Error("a failed search wrote a ledger line")
	}
}

func TestSearchIsListedOnlyWhenATierCanRun(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	with := systemPrompt("", "t.json", "img", "studio-agent", nil, false, true, nil)
	without := systemPrompt("", "t.json", "img", "studio-agent", nil, false, false, nil)
	if !strings.Contains(with, "studio-agent search ") || strings.Contains(without, "studio-agent search") {
		t.Errorf("with:\n%s\nwithout:\n%s", with, without)
	}
}

// An "api": "openai" tier set to "search": "openrouter" searches with
// OpenRouter's web_search server tool, and the ledger charges $0.007 a
// search there.
func TestSearchThroughOpenRouter(t *testing.T) {
	llm.Retries = 0
	t.Setenv("TEST_KEY", "k")
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"1. Go\n   https://go.dev\n   The Go site."}}],
			"usage":{"prompt_tokens":100,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":0},
			         "server_tool_use_details":{"web_search_requests":2,"tool_calls_requested":2,"tool_calls_executed":2}}}`)
	}))
	defer srv.Close()
	m := llm.Model{API: "openai", BaseURL: srv.URL, KeyEnv: "TEST_KEY", Model: "deepseek/deepseek-v4.1-flash-1214",
		Stream: "off", Search: llm.OpenRouterSearch, Price: &llm.Price{In: 0.10, Out: 0.50}}
	cfg := searchConfig(m, llm.Model{API: "openai"}, llm.Model{API: "openai"})
	if got := SearchTier(cfg); got != "cheap" {
		t.Fatalf("SearchTier = %q", got)
	}
	dir := t.TempDir()
	res := RunHelper(context.Background(), cfg, dir, HelperRequest{Kind: "search", Text: "golang", N: 3})
	if res.Error != "" || !strings.Contains(res.Stdout, "https://go.dev") {
		t.Fatalf("result = %+v", res)
	}
	tools, _ := json.Marshal(body["tools"])
	if !strings.Contains(string(tools), `"openrouter:web_search"`) || !strings.Contains(string(tools), `"max_uses":3`) {
		t.Errorf("tools = %s", tools)
	}
	msgs, _ := json.Marshal(body["messages"])
	if !strings.Contains(string(msgs), "golang") || !strings.Contains(string(msgs), "at most 3") {
		t.Errorf("messages = %s", msgs)
	}
	ledger, _ := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
	for _, want := range []string{`"kind":"search"`, `"tier":"cheap"`, `"searches":2`} {
		if !strings.Contains(string(ledger), want) {
			t.Errorf("ledger lacks %s: %s", want, ledger)
		}
	}
	// Two searches at $0.007 plus 100 in and 50 out tokens.
	if got, want := LedgerCost(dir), 2*0.007+(100*0.10+50*0.50)/1e6; got < want-1e-9 || got > want+1e-9 {
		t.Errorf("ledger cost = %v, want %v", got, want)
	}
}

func TestOpenAITierSearchesOnlyWhenSetToOpenRouter(t *testing.T) {
	m := llm.Model{API: "openai", Model: "x"}
	if m.CanSearch() {
		t.Error("a plain openai tier can search")
	}
	if !(llm.Model{API: "openai", Search: llm.OpenRouterSearch}).CanSearch() {
		t.Error("an openrouter search tier cannot search")
	}
	if got := (llm.Model{API: "openai", Search: llm.OpenRouterSearch}).FeePerSearch(); got != 0.007 {
		t.Errorf("openrouter fee = %v", got)
	}
	if got := (llm.Model{API: "anthropic"}).FeePerSearch(); got != llm.SearchFee {
		t.Errorf("anthropic fee = %v", got)
	}
}

func TestForkOfASubAgentRefusesUnasked(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t)
	cfg := &config.Config{Main: "strong", Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := New(cfg, Options{Cwd: t.TempDir(), Parent: "some-parent"})
	if err != nil {
		t.Fatal(err)
	}
	fork, err := Fork(cfg, s.Dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !fork.refuseUnasked {
		t.Error("a fork of a sub-agent would ask the driver about a flagged command")
	}
}

// subSpy keeps the sub-agent a session starts.
type subSpy struct{ sub *Session }

func (h *subSpy) SubStart(ctx context.Context, _, sub *Session, _, _ string) (context.Context, Events, func(string, string, error) bool) {
	h.sub = sub
	return ctx, Events{}, func(string, string, error) bool { return false }
}

// A session whose gate was turned off has sub-agents without one, though the
// config turns it on; any other session's sub-agents keep the config's gate.
func TestSubAgentGateFollowsAParentTurnedOff(t *testing.T) {
	for _, c := range []struct {
		confirm string
		gated   bool
	}{{ConfirmOff, false}, {"", true}, {config.ConfirmDestructive, true}} {
		t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
		t.Setenv("TEST_KEY", "k")
		f := fakellm.New(t, fakellm.Step{Status: 400, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"no"}}`})
		m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
		cfg := &config.Config{Main: "strong", Confirm: config.ConfirmDestructive, Tiers: map[string]llm.Model{"strong": m, "medium": m}}
		cwd := t.TempDir()
		parent, err := New(cfg, Options{Cwd: cwd, Confirm: c.confirm})
		if err != nil {
			t.Fatal(err)
		}
		spy := &subSpy{}
		parent.SetSubHost(spy)
		// The model call fails; the sub-agent has been made by then.
		_, _ = helperSub(context.Background(), cfg, parent.Dir, HelperRequest{Kind: "sub", Text: "task", Cwd: cwd}, parent)
		if spy.sub == nil {
			t.Fatalf("confirm %q: no sub-agent was started", c.confirm)
		}
		if got := spy.sub.confirmOn(); got != c.gated {
			t.Errorf("confirm %q: sub-agent gated = %v, want %v", c.confirm, got, c.gated)
		}
		spy.sub.Close()
		parent.Close()
	}
}

// A helper that hits a spent usage limit reports the sentence naming it, and
// does not retry.
func TestHelperReportsAUsageLimit(t *testing.T) {
	llm.Retries = 3
	t.Cleanup(func() { llm.Retries = 0 })
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, fakellm.Step{Status: 400, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC."}}`})
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-haiku-5-5", Tier: "cheap"}
	res := RunHelper(context.Background(), searchConfig(m, m, m), t.TempDir(), HelperRequest{Kind: "ask", Text: "q"})
	if !strings.HasPrefix(res.Error, "The cheap tier (claude-haiku-5-5) has reached its usage limit") ||
		!strings.Contains(res.Error, "access returns on 2027-01-01 at 00:00 UTC.") || f.Requests() != 1 {
		t.Errorf("error = %q after %d requests", res.Error, f.Requests())
	}
}

func TestRunHelperSessionOnlyKinds(t *testing.T) {
	for _, req := range []HelperRequest{
		{Kind: "browser"}, {Kind: "about"}, {Kind: "send"}, {Kind: "sessions"},
		{Kind: "mcp_list"}, {Kind: "mcp_call"}, {Kind: "job_start"}, {Kind: "job_list"},
		{Kind: "job_stop"}, {Kind: "job_wait"}, {Kind: "sub", NoWait: true},
	} {
		res := RunHelper(context.Background(), &config.Config{}, "", req)
		if !strings.Contains(res.Error, "belongs to a session") {
			t.Errorf("%s: error = %q, want \"belongs to a session\"", req.Kind, res.Error)
		}
	}
	res := RunHelper(context.Background(), &config.Config{}, "", HelperRequest{Kind: "nonsense"})
	if !strings.Contains(res.Error, `unknown helper "nonsense"`) {
		t.Errorf("unknown kind: error = %q", res.Error)
	}
}
