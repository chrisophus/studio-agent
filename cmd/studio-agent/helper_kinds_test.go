package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
)

// TestEveryHelperKindIsKnown reads the kinds main.go sends from its source and
// checks that RunHelper answers none of them with "unknown helper".
func TestEveryHelperKindIsKnown(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`HelperRequest\{Kind: "([a-z_]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(m) < 10 {
		t.Fatalf("found only %d helper requests in main.go; the pattern is stale", len(m))
	}
	seen := map[string]bool{}
	for _, g := range m {
		kind := g[1]
		if seen[kind] {
			continue
		}
		seen[kind] = true
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res := agent.RunHelper(ctx, &config.Config{}, "", agent.HelperRequest{Kind: kind, Text: "x"})
		cancel()
		if strings.Contains(res.Error, "unknown helper") {
			t.Errorf("main.go sends helper kind %q, RunHelper says: %s", kind, res.Error)
		}
	}
}
