package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// A suggestion is the conversation's own request plus the instruction: it
// reads the cache the last call left and marks nothing new, and its cost goes
// to the ledger.
func TestSuggestReadsTheCache(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"},
		fakellm.Step{Text: "<suggestion>run the tests</suggestion>", Usage: &fakellm.Usage{CacheRead: 1000, In: 50, Out: 5}})
	s := newSession(t, f)
	if call, why := s.PrepareSuggest(); call != nil || why != "last prompt did not end with a reply" {
		t.Fatalf("before any prompt: %v %q", call, why)
	}
	for _, p := range []string{"a", "b"} {
		if _, err := s.Prompt(context.Background(), p, nil, Events{}); err != nil {
			t.Fatal(err)
		}
	}
	last := f.Requests() - 1
	call, why := s.PrepareSuggest()
	if call == nil {
		t.Fatalf("no suggestion: %s", why)
	}
	text, cost, err := call.Run(context.Background())
	if err != nil || text != "run the tests" || cost <= 0 {
		t.Fatalf("suggestion = %q, %v, %v", text, cost, err)
	}
	req := last + 1
	if f.System(req) != f.System(last) || f.Tools(req) != f.Tools(last) {
		t.Error("the suggestion must share system prompt and tools with the conversation")
	}
	msgs := f.Messages(req)
	if len(msgs) != len(f.Messages(last))+2 || !strings.Contains(msgs[len(msgs)-1], "SUGGESTION MODE") {
		t.Fatalf("messages: %v", msgs)
	}
	if n := strings.Count(f.Field(req, "messages"), "cache_control"); n != 1 || strings.Contains(msgs[len(msgs)-1], "cache_control") || strings.Contains(msgs[len(msgs)-2], "cache_control") {
		t.Errorf("want one mark, on the last call's prefix: %d", n)
	}
	if !strings.Contains(f.Field(req, "max_tokens"), "2048") {
		t.Errorf("max_tokens %s", f.Field(req, "max_tokens"))
	}
	var found bool
	for _, l := range ledgerLines(t, s) {
		found = found || l["kind"] == "suggest"
	}
	if !found {
		t.Error("no suggest line in the ledger")
	}
}

func TestSuggestSkips(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "a", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, why := s.PrepareSuggest(); why != "too early" {
		t.Errorf("after one reply: %q", why)
	}
	if _, err := s.Prompt(context.Background(), "b", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	s.Meta.LastCallAt = time.Now().Add(-3 * time.Hour)
	if _, why := s.PrepareSuggest(); why != "cache cold" {
		t.Errorf("cold: %q", why)
	}
	s.Meta.LastCallAt = time.Now()
	s.warmPrint = "changed"
	if _, why := s.PrepareSuggest(); why != "cache cold" {
		t.Errorf("history changed: %q", why)
	}
	off := false
	s.cfg.Suggest = &off
	if _, why := s.PrepareSuggest(); why != "off" {
		t.Errorf("off: %q", why)
	}
	// A cancelled prompt leaves no suggestion.
	s.cfg.Suggest = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = s.Prompt(ctx, "c", nil, Events{})
	if _, why := s.PrepareSuggest(); why != "last prompt did not end with a reply" {
		t.Errorf("after a cancel: %q", why)
	}
}

func TestSuggestionText(t *testing.T) {
	for in, want := range map[string]string{
		"run the tests":                        "run the tests",
		"<suggestion>commit this</suggestion>": "commit this",
		"Suggestion: push it":                  "push it",
		`"try it out"`:                         "try it out",
		"yes":                                  "yes",
		"/compact":                             "/compact",
		"":                                     "",
		"Nothing to suggest.":                  "",
		"silence":                              "",
		"fix":                                  "",
		"(no obvious next step)":               "",
		"Looks good, ship it":                  "",
		"I'll run the tests":                   "",
		"Let me check":                         "",
		"you should commit":                    "",
		"Run it. Then commit":                  "",
		"run **all** tests":                    "",
		"note: run it":                         "",
		"one two three four five six seven eight nine ten eleven twelve thirteen": "",
		"run the tests\nthen push": "",
	} {
		if got := suggestionText(in); got != want {
			t.Errorf("suggestionText(%q) = %q, want %q", in, got, want)
		}
	}
}

// A recap is asked like a suggestion, from the first reply on; forced, it
// goes out with the cache cold, with no cache marks.
func TestRecap(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"},
		fakellm.Step{Text: "Recap: Building the recap feature; next, wire the terminal client."},
		fakellm.Step{Text: "cold recap"})
	s := newSession(t, f)
	if _, why := s.PrepareRecap(false); why != "too early" {
		t.Fatalf("before any reply: %q", why)
	}
	if _, err := s.Prompt(context.Background(), "a", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	call, why := s.PrepareRecap(false)
	if call == nil {
		t.Fatalf("no recap: %s", why)
	}
	text, _, err := call.Run(context.Background())
	if err != nil || text != "Building the recap feature; next, wire the terminal client." {
		t.Fatalf("recap = %q, %v", text, err)
	}
	req := f.Requests() - 1
	if msgs := f.Messages(req); !strings.Contains(msgs[len(msgs)-1], "RECAP MODE") {
		t.Errorf("instruction: %s", msgs[len(msgs)-1])
	}
	if n := strings.Count(f.Field(req, "messages"), "cache_control"); n != 1 {
		t.Errorf("%d marks, want 1", n)
	}
	s.Meta.LastCallAt = time.Now().Add(-3 * time.Hour)
	if _, why := s.PrepareRecap(false); why != "cache cold" {
		t.Errorf("cold: %q", why)
	}
	off := false
	s.cfg.Recap = &off
	if _, why := s.PrepareRecap(false); why != "off" {
		t.Errorf("off: %q", why)
	}
	call, why = s.PrepareRecap(true)
	if call == nil {
		t.Fatalf("forced: %s", why)
	}
	if text, _, err := call.Run(context.Background()); err != nil || text != "cold recap" {
		t.Fatalf("forced recap = %q, %v", text, err)
	}
	if strings.Contains(f.Field(f.Requests()-1, "messages"), "cache_control") || strings.Contains(f.Field(f.Requests()-1, "system"), "cache_control") {
		t.Error("a cold recap must mark nothing")
	}
	kinds := 0
	for _, l := range ledgerLines(t, s) {
		if l["kind"] == "recap" {
			kinds++
		}
	}
	if kinds != 2 {
		t.Errorf("%d recap lines in the ledger, want 2", kinds)
	}
}

// A turn that failed after its commands ran leaves the conversation ending
// with their results: a recap is still made (the person asked for it), a
// suggestion is not.
func TestRecapAfterAFailedTurn(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"},
		fakellm.Step{Commands: []string{"echo hi"}}, fakellm.Step{Status: 400},
		fakellm.Step{Text: "Recap: Tried echo; the model call after it failed."})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "a", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "b", nil, Events{}); err == nil {
		t.Fatal("the second prompt should fail")
	}
	if _, why := s.PrepareSuggest(); why == "" {
		t.Error("a suggestion after a failed turn")
	}
	call, why := s.PrepareRecap(true)
	if call == nil {
		t.Fatalf("no forced recap after a failed turn: %s", why)
	}
	if text, _, err := call.Run(context.Background()); err != nil || text != "Tried echo; the model call after it failed." {
		t.Fatalf("recap = %q, %v", text, err)
	}
}

// A Responses tier has no cache marks, so suggestions run only once the last
// call reports cached tokens (automatic prefix caching) and skip when it does
// not or when the cache has gone cold.
func TestSuggestOnResponsesAutoCache(t *testing.T) {
	var mu sync.Mutex
	type respStep struct {
		text   string
		cached int
	}
	steps := []respStep{
		{text: "one", cached: 0},
		{text: "two", cached: 0},    // no cached tokens yet -> skip
		{text: "three", cached: 80}, // cached tokens -> suggestion runs
		{text: "run the tests", cached: 90},
	}
	var bodies []map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		n := len(bodies)
		bodies = append(bodies, body)
		mu.Unlock()
		st := steps[n]
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"status":"completed","output":[{"type":"message","id":"m%d","role":"assistant","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":100,"output_tokens":5,"input_tokens_details":{"cached_tokens":%d}}}`, n, st.text, st.cached)
	}))
	t.Cleanup(srv.Close)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "responses", BaseURL: srv.URL, KeyEnv: "TEST_KEY", Model: "gpt-6-luna", Stream: "off"},
	}}
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a", "b"} {
		if _, err := s.Prompt(context.Background(), p, nil, Events{}); err != nil {
			t.Fatal(err)
		}
	}
	if call, why := s.PrepareSuggest(); call != nil || why != "no prompt cache" {
		t.Fatalf("without cached tokens: %v %q, want no prompt cache", call, why)
	}
	if _, err := s.Prompt(context.Background(), "c", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	call, why := s.PrepareSuggest()
	if call == nil {
		t.Fatalf("with cached tokens: skipped %q", why)
	}
	text, cost, err := call.Run(context.Background())
	if err != nil || text != "run the tests" || cost <= 0 {
		t.Fatalf("suggestion = %q, %v, %v", text, cost, err)
	}
	mu.Lock()
	suggBody := bodies[len(bodies)-1]
	prevBody := bodies[len(bodies)-2]
	mu.Unlock()
	if string(suggBody["instructions"]) != string(prevBody["instructions"]) || string(suggBody["tools"]) != string(prevBody["tools"]) {
		t.Error("the suggestion must share instructions and tools with the conversation")
	}
	if string(suggBody["max_output_tokens"]) != "2048" {
		t.Errorf("max_output_tokens = %s, want 2048", suggBody["max_output_tokens"])
	}
	if !strings.Contains(string(suggBody["input"]), "SUGGESTION MODE") {
		t.Errorf("suggestion input missing prompt: %s", suggBody["input"])
	}
	// Once past the cache TTL it skips as cold even though the last call had cached tokens.
	s.Meta.LastCallAt = time.Now().Add(-10 * time.Minute)
	if call, why := s.PrepareSuggest(); call != nil || why != "cache cold" {
		t.Fatalf("cold responses cache: %v %q, want cache cold", call, why)
	}
}
