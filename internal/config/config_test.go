package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/llm"
)

func load(t *testing.T, body string) *Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", p)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A missing checks list means the defaults and an empty one means none, so
// the two must stay apart after decoding.
func TestChecksAbsentEmptyAndGiven(t *testing.T) {
	if c := load(t, `{"decision": {"url": "http://x", "model": "m"}}`); c.Decision.Checks != nil {
		t.Errorf("absent checks = %#v", c.Decision.Checks)
	}
	if c := load(t, `{"decision": {"url": "http://x", "model": "m", "checks": []}}`); c.Decision.Checks == nil || len(c.Decision.Checks) != 0 {
		t.Errorf("empty checks = %#v", c.Decision.Checks)
	}
	c := load(t, `{"decision": {"url": "http://x", "model": "m", "auto_threshold": 0.9,
		"checks": [{"name": "n", "ask": "Is it?", "threshold": 0.6}]}}`)
	if len(c.Decision.Checks) != 1 || c.Decision.Checks[0] != (Check{Name: "n", Ask: "Is it?", Threshold: 0.6}) || c.Decision.AutoThreshold != 0.9 {
		t.Errorf("decision = %+v", c.Decision)
	}
}

func TestAutoTierSettings(t *testing.T) {
	c := load(t, `{"decision": {"url": "http://x", "model": "m"}}`)
	if c.Decision.StrongThreshold() != 0.7 || c.Decision.EscalateTurns() != 60 {
		t.Errorf("defaults: %v, %v", c.Decision.StrongThreshold(), c.Decision.EscalateTurns())
	}
	c = load(t, `{"decision": {"url": "http://x", "model": "m", "auto_strong_threshold": 0.9, "auto_escalate_turns": 20}}`)
	if c.Decision.StrongThreshold() != 0.9 || c.Decision.EscalateTurns() != 20 {
		t.Errorf("set: %v, %v", c.Decision.StrongThreshold(), c.Decision.EscalateTurns())
	}
}

func TestMaxParallel(t *testing.T) {
	if c := load(t, `{}`); c.MaxParallel != DefaultMaxParallel {
		t.Errorf("default max_parallel = %d", c.MaxParallel)
	}
	if c := load(t, `{"max_parallel": 1}`); c.MaxParallel != 1 {
		t.Errorf("max_parallel = %d", c.MaxParallel)
	}
}

func TestCacheTTL(t *testing.T) {
	c := load(t, `{"tiers": {"strong": {"api": "anthropic", "model": "claude-opus-5-5", "cache_ttl": "1h"}}}`)
	if c.Tiers["strong"].CacheTTL != "1h" {
		t.Errorf("strong = %+v", c.Tiers["strong"])
	}
	for _, tc := range []struct{ body, want string }{
		{`{"tiers": {"medium": {"api": "anthropic", "model": "m", "cache_ttl": "10m"}}}`, `tier medium: cache_ttl "10m" is not "5m" or "1h"`},
		{`{"tiers": {"cheap": {"api": "openai", "model": "m", "cache_ttl": "1h"}}}`, `tier cheap: cache_ttl applies only to "api": "anthropic" tiers`},
	} {
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STUDIO_AGENT_CONFIG", p)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.body, err, tc.want)
		}
	}
}

func TestSearchSetting(t *testing.T) {
	for _, api := range []string{"openai", "responses"} {
		c := load(t, `{"tiers": {"cheap": {"api": "`+api+`", "base_url": "http://r", "model": "m", "search": "openrouter"}}}`)
		if got := c.Tiers["cheap"].Search; got != llm.OpenRouterSearch {
			t.Errorf("%s: search = %q", api, got)
		}
	}
	for _, tc := range []struct{ body, want string }{
		{`{"tiers": {"cheap": {"api": "openai", "base_url": "http://r", "model": "m", "search": "exa"}}}`, `tier cheap: search "exa" is not "openrouter"`},
		{`{"tiers": {"cheap": {"api": "anthropic", "model": "m", "search": "openrouter"}}}`, `tier cheap: search "openrouter" applies only to "api": "openai" and "responses" tiers`},
	} {
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STUDIO_AGENT_CONFIG", p)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.body, err, tc.want)
		}
	}
}

func TestBaseURLEnv(t *testing.T) {
	t.Setenv("RELAY_ANTHROPIC", "http://relay.example/anthropic")
	t.Setenv("RELAY_EMPTY", "")
	c := load(t, `{"tiers": {
		"strong": {"api": "anthropic", "base_url_env": "RELAY_ANTHROPIC", "base_url": "http://fallback.example", "key_env": "RELAY_TOKEN", "model": "m"},
		"medium": {"api": "anthropic", "base_url_env": "RELAY_UNSET", "base_url": "http://fallback.example", "model": "m"},
		"cheap":  {"api": "anthropic", "base_url_env": "RELAY_EMPTY", "base_url": "http://fallback.example", "model": "m"}}}`)
	if got := c.Tiers["strong"].BaseURL; got != "http://relay.example/anthropic" {
		t.Errorf("strong base_url = %q, want the variable's value", got)
	}
	for _, tier := range []string{"medium", "cheap"} {
		if got := c.Tiers[tier].BaseURL; got != "http://fallback.example" {
			t.Errorf("%s base_url = %q, want the fallback", tier, got)
		}
	}
	// The address is not a secret: only key variables are kept from commands.
	for _, k := range c.KeyEnvs() {
		if strings.HasPrefix(k, "RELAY_") && k != "RELAY_TOKEN" {
			t.Errorf("KeyEnvs includes the address variable %s", k)
		}
	}
}

func TestBaseURLEnvUnsetWithoutFallback(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	body := `{"tiers": {"cheap": {"api": "openai", "base_url_env": "RELAY_OPENAI", "model": "gpt-6-luna"}}}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", p)
	t.Setenv("RELAY_OPENAI", "")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "tier cheap") || !strings.Contains(err.Error(), "RELAY_OPENAI") {
		t.Errorf("err = %v, want a refusal naming tier cheap and RELAY_OPENAI", err)
	}
}

// An openai tier has no default address, so base_url_env alone must be
// enough to reach it.
func TestOpenAITierWithOnlyBaseURLEnv(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],
			"usage":{"prompt_tokens":3,"completion_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("RELAY_OPENAI", srv.URL+"/openai/v1")
	t.Setenv("RELAY_TOKEN", "secret")
	c := load(t, `{"tiers": {"cheap": {"api": "openai", "base_url_env": "RELAY_OPENAI", "key_env": "RELAY_TOKEN", "model": "gpt-6-luna", "stream": "off"}}}`)
	cl, err := c.Client("cheap")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := cl.Send(context.Background(), "SYS", []json.RawMessage{cl.UserMessage("hi", nil)}, false, llm.Events{})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/openai/v1/chat/completions" || reply.Text != "ok" {
		t.Errorf("path = %q, reply = %+v", path, reply)
	}
}

func TestDecisionEndpoint(t *testing.T) {
	for _, c := range []struct{ api, url, wantAPI, wantURL string }{
		{"", "http://r", "decisions", "http://r/v1/decisions"},
		{"systemone", "http://r/", "systemone", "http://r/v1/systemone"},
		{"", "http://r/v1", "decisions", "http://r/v1/decisions"},
		{"decisions", "http://r/p/decisions", "decisions", "http://r/p/decisions"},
		{"", "http://r/p/systemone/", "systemone", "http://r/p/systemone"},
		{"systemone", "http://r/p/systemone", "systemone", "http://r/p/systemone"},
		{"", "http://r/p/decisions", "decisions", "http://r/p/decisions"},
	} {
		api, url, err := Decision{API: c.api, URL: c.url}.Endpoint()
		if err != nil || api != c.wantAPI || url != c.wantURL {
			t.Errorf("%+v = %s %s %v", c, api, url, err)
		}
	}
}

func TestDecisionLoad(t *testing.T) {
	if c := load(t, `{"decision": {"url": "http://r/p/systemone", "model": "m"}}`); c.Decision.URL != "http://r/p/systemone" {
		t.Errorf("url = %s", c.Decision.URL)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	write := func(body string) {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STUDIO_AGENT_CONFIG", p)
	}
	write(`{"decision": {"api": "decisions", "url": "http://r/p/systemone", "model": "m"}}`)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "disagrees") {
		t.Errorf("mismatch err = %v", err)
	}
	write(`{"decision": {"url_env": "DEC_URL_T", "url": "http://fallback", "model": "m"}}`)
	t.Setenv("DEC_URL_T", "")
	c, err := Load()
	if err != nil || c.Decision.URL != "http://fallback" {
		t.Fatalf("fallback: %v %+v", err, c)
	}
	t.Setenv("DEC_URL_T", "http://relay/p/systemone")
	c, err = Load()
	if err != nil || c.Decision.URL != "http://relay/p/systemone" {
		t.Fatalf("env: %v %+v", err, c)
	}
	write(`{"decision": {"url_env": "DEC_URL_T", "model": "m"}}`)
	t.Setenv("DEC_URL_T", "")
	if _, err := Load(); err == nil {
		t.Error("unset url_env without url accepted")
	}
}

func TestMainAutoLoads(t *testing.T) {
	if c := load(t, `{"main": "auto"}`); c.Main != Auto {
		t.Errorf("main = %q", c.Main)
	}
}

func TestOpenShellTurnsHidingMemoryOff(t *testing.T) {
	t.Setenv("STUDIO_AGENT_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
	t.Setenv("STUDIO_AGENT_HIDE_MEMORY", "")
	old := OpenShellDir
	defer func() { OpenShellDir = old }()

	OpenShellDir = filepath.Join(t.TempDir(), "none")
	if hide, in := HidesMemory(); !hide || in {
		t.Errorf("outside OpenShell: hide=%v in=%v", hide, in)
	}
	OpenShellDir = t.TempDir()
	if hide, in := HidesMemory(); hide || !in {
		t.Errorf("inside OpenShell: hide=%v in=%v", hide, in)
	}
	t.Setenv("STUDIO_AGENT_HIDE_MEMORY", "1")
	if hide, _ := HidesMemory(); !hide {
		t.Error("the variable should turn hiding back on inside OpenShell")
	}
}

func TestHideMemoryEnvSpellings(t *testing.T) {
	for v, want := range map[string]struct{ hide, ok bool }{
		"0": {false, true}, " false ": {false, true}, "OFF": {false, true}, "no": {false, true},
		"1": {true, true}, "True": {true, true}, "on": {true, true},
		"": {false, false}, "maybe": {false, false},
	} {
		t.Setenv("STUDIO_AGENT_HIDE_MEMORY", v)
		if hide, ok := HideMemoryEnv(); hide != want.hide || ok != want.ok {
			t.Errorf("%q: got %v, %v", v, hide, ok)
		}
	}
}

func TestHideMemoryChosen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	t.Setenv("STUDIO_AGENT_CONFIG", path)
	t.Setenv("STUDIO_AGENT_HIDE_MEMORY", "")
	if HideMemoryChosen() {
		t.Error("nothing set, but chosen")
	}
	if err := os.WriteFile(path, []byte(`{"hide_memory": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HideMemoryChosen() {
		t.Error("the file's hide_memory should count as chosen")
	}
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_HIDE_MEMORY", "no")
	if !HideMemoryChosen() {
		t.Error("the variable should count as chosen")
	}
}

func TestConfirm(t *testing.T) {
	if c := load(t, `{}`); c.Confirm != "" {
		t.Errorf("confirm defaults to %q, want off", c.Confirm)
	}
	c := load(t, `{"confirm": "destructive", "decision": {"url": "http://x", "model": "m", "confirm_threshold": 0.7}}`)
	if c.Confirm != ConfirmDestructive || c.Decision.ConfirmThreshold != 0.7 {
		t.Errorf("config = %+v, decision %+v", c, c.Decision)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"confirm": "always"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", p)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "confirm") {
		t.Errorf("err = %v", err)
	}
}

func TestMode(t *testing.T) {
	if c := load(t, `{"mode": "interactive"}`); c.Mode != "interactive" {
		t.Errorf("mode = %q", c.Mode)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"mode": "interctive"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", p)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "mode") {
		t.Errorf("err = %v", err)
	}
}

func TestMergeMCPSessionWinsOnANameClash(t *testing.T) {
	base := []MCPServer{{Name: "a", Command: "cfg-a"}, {Name: "b", Command: "cfg-b"}}
	got := MergeMCP(base, []MCPServer{{Name: "b", Command: "sess-b"}, {Name: "c", Command: "sess-c"}})
	var names []string
	for _, m := range got {
		names = append(names, m.Name+"="+m.Command)
	}
	if want := "a=cfg-a b=sess-b c=sess-c"; strings.Join(names, " ") != want {
		t.Errorf("merged %v, want %s", names, want)
	}
	if base[1].Command != "cfg-b" {
		t.Error("the config's list was changed")
	}
}

func TestMCPServerTransportIsInferred(t *testing.T) {
	for m, want := range map[string]string{`{"name":"a","command":"x"}`: "stdio", `{"name":"a","url":"http://x"}`: "http", `{"name":"a","type":"sse","url":"http://x"}`: "sse"} {
		var s MCPServer
		if err := json.Unmarshal([]byte(m), &s); err != nil || s.Transport() != want {
			t.Errorf("%s: %q %v", m, s.Transport(), err)
		}
	}
}

func TestContextLimitDefaultsOverrideAndWindow(t *testing.T) {
	c := load(t, `{}`)
	opus := c.Tiers[Strong]
	if got := c.LimitOf(opus); got != 300000 || c.WarnFraction() != 0.6 || c.CompactFraction() != 0.85 {
		t.Errorf("defaults: limit %d warn %v at %v", got, c.WarnFraction(), c.CompactFraction())
	}
	c = load(t, `{"context_limit": 150000, "compact_warn": 0.5, "compact_at": 0.8,
		"tiers": {"medium": {"model": "claude-sonnet-5-5", "context_limit": 90000},
		          "cheap": {"model": "claude-haiku-5-5", "context_limit": 2000000},
		          "strong": {"model": "some-new-model"}}}`)
	if got := c.LimitOf(c.Tiers[Strong]); got != 150000 {
		t.Errorf("unknown model, config limit: %d", got)
	}
	if got := c.LimitOf(c.Tiers[Medium]); got != 90000 {
		t.Errorf("tier limit should win: %d", got)
	}
	if got := c.LimitOf(c.Tiers[Cheap]); got != 1000000 {
		t.Errorf("limit above the model's window should be cut to it: %d", got)
	}
	if c.WarnFraction() != 0.5 || c.CompactFraction() != 0.8 {
		t.Errorf("fractions: %v %v", c.WarnFraction(), c.CompactFraction())
	}
}

func TestContextLimitRefusesNonsense(t *testing.T) {
	for _, body := range []string{`{"context_limit": -1}`, `{"compact_warn": 0.9}`, `{"compact_at": 1.5}`,
		`{"tiers": {"strong": {"model": "m", "context_limit": -5}}}`} {
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STUDIO_AGENT_CONFIG", p)
		if _, err := Load(); err == nil {
			t.Errorf("%s was accepted", body)
		}
	}
}

func TestDecisionEmptyURLRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"decision": {"model": "m"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", p)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "url") {
		t.Errorf("err = %v, want a refusal naming url", err)
	}
}

func TestLongPriceRefused(t *testing.T) {
	body := `{"tiers": {"cheap": {"api": "anthropic", "model": "m", "price": {"in": 1, "out": 2, "cache_read": 0.1, "cache_write": 1, "long": {"over": 100, "in": 5, "out": 10}}}}}`
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", p)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "price.long needs") {
		t.Errorf("err = %v", err)
	}
	good := strings.Replace(body, `"out": 10}`, `"out": 10, "cache_read": 0.5, "cache_write": 6}`, 1)
	c := load(t, good)
	if l := c.Tiers["cheap"].Price.Long; l == nil || l.Over != 100 {
		t.Errorf("long = %+v", l)
	}
}

// A decision model keyed by ANTHROPIC_API_KEY may use ANTHROPIC_AUTH_TOKEN
// instead, so commands must not get the token either.
func TestKeyEnvsHideTheTokenFromACommandWhenTheDecisionModelMayUseIt(t *testing.T) {
	c := &Config{Tiers: map[string]llm.Model{"cheap": {KeyEnv: "OTHER_KEY"}}, Decision: &Decision{KeyEnv: AnthropicKeyEnv}}
	has := func(n string) bool { return slices.Contains(c.KeyEnvs(), n) }
	if !has(AnthropicKeyEnv) || !has(AnthropicTokenEnv) || !has("OTHER_KEY") {
		t.Errorf("KeyEnvs = %v, want the key, the token and the tier's key", c.KeyEnvs())
	}
	c.Decision.KeyEnv = "DECISION_KEY"
	if has(AnthropicTokenEnv) {
		t.Errorf("KeyEnvs = %v lists the token although nothing may use it", c.KeyEnvs())
	}
}

func TestMaxCost(t *testing.T) {
	if c := load(t, `{}`); c.MaxCost != 0 {
		t.Errorf("default max_cost = %v, want off", c.MaxCost)
	}
	if c := load(t, `{"max_cost": 2.5}`); c.MaxCost != 2.5 {
		t.Errorf("max_cost = %v", c.MaxCost)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"max_cost": -1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", p)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "max_cost") {
		t.Errorf("a negative max_cost: %v", err)
	}
}

func TestAutoSubIsOffByDefault(t *testing.T) {
	if load(t, `{}`).AutoSub {
		t.Error("auto_sub is on by default")
	}
	if !load(t, `{"auto_sub": true}`).AutoSub {
		t.Error("auto_sub: true not read")
	}
}
