package config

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
