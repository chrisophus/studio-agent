package main

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/agent"
)

func TestJSONPrinterReportsGuidance(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	ev := printer(true, false)
	ev.Tier(agent.TierChoice{Tier: "medium", P: 0.9, Threshold: 0.8})
	ev.Checks([]agent.CheckAnswer{{Name: "asks_user", P: 0.85, Threshold: 0.8, Flagged: true}})
	os.Stdout = stdout
	w.Close()
	out, _ := io.ReadAll(r)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("output: %s", out)
	}
	var tier struct {
		Type   string
		Choice agent.TierChoice
	}
	var checks struct {
		Type    string
		Answers []agent.CheckAnswer
	}
	if json.Unmarshal([]byte(lines[0]), &tier) != nil || tier.Type != "tier" || tier.Choice.Tier != "medium" {
		t.Errorf("tier line: %s", lines[0])
	}
	if json.Unmarshal([]byte(lines[1]), &checks) != nil || checks.Type != "checks" || !checks.Answers[0].Flagged {
		t.Errorf("checks line: %s", lines[1])
	}
}
