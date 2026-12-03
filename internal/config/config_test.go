package config

import (
	"os"
	"path/filepath"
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
