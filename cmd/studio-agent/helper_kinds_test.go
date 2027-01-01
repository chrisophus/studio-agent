package main

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
)

// sessionlessKinds are the helper kinds RunHelper answers with no session
// (agent.SessionOnlyKinds lists the others).
var sessionlessKinds = []string{"ask", "search", "sub", "decide"}

// TestEveryHelperKindIsKnown reads the kinds main.go sends from its source and
// checks that each is declared either session-only (RunHelper says it "belongs
// to a session") or sessionless (it does not), and that none is unknown.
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
		sessionOnly := slices.Contains(agent.SessionOnlyKinds, kind)
		if !sessionOnly && !slices.Contains(sessionlessKinds, kind) {
			t.Errorf("main.go sends helper kind %q, which is in neither agent.SessionOnlyKinds nor sessionlessKinds: declare it in one", kind)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res := agent.RunHelper(ctx, &config.Config{}, "", agent.HelperRequest{Kind: kind, Text: "x"})
		cancel()
		if strings.Contains(res.Error, "unknown helper") {
			t.Errorf("main.go sends helper kind %q, RunHelper says: %s", kind, res.Error)
		}
		if got := strings.Contains(res.Error, "belongs to a session"); got != sessionOnly {
			t.Errorf("helper kind %q: session-only = %v, but RunHelper outside a session says %q", kind, sessionOnly, res.Error)
		}
	}
	for _, k := range sessionlessKinds {
		if !seen[k] {
			t.Errorf("sessionlessKinds lists %q, which main.go does not send", k)
		}
	}
}
