package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
