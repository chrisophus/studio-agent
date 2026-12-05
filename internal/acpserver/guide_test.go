package acpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func TestAutoTierAndChecksShowAsThoughts(t *testing.T) {
	strong := fakellm.New(t)
	medium := fakellm.New(t, fakellm.Step{Text: "Done, tests pass."}, fakellm.Step{Text: "No tests exist."})
	d := fakellm.NewDecisions(t, map[string]float64{"large_task": 0.1, "tests_unverified": 0.95})
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: strong.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
		"medium": {API: "anthropic", BaseURL: medium.URL(), KeyEnv: "TEST_KEY", Model: "claude-sonnet-5-5"},
	}, Decision: &config.Decision{URL: d.URL(), Model: "decision-3.0"}}
	conn, rec := connectWith(t, cfg)
	ctx := context.Background()
	tier, _ := json.Marshal("auto")
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}, Meta: acp.Meta{"tier": tier}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("fix the typo")}})
	if err != nil {
		t.Fatal(err)
	}
	var chosen string
	var flagged []string
	_ = json.Unmarshal(resp.Meta["tier"], &chosen)
	_ = json.Unmarshal(resp.Meta["checksFlagged"], &flagged)
	if chosen != "medium" || len(flagged) != 1 || flagged[0] != "tests_unverified" {
		t.Errorf("_meta tier %q, checksFlagged %v", chosen, flagged)
	}
	if medium.Requests() != 2 || strong.Requests() != 0 {
		t.Errorf("medium got %d requests, strong %d", medium.Requests(), strong.Requests())
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(rec.thought.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "[tier] medium") ||
		!strings.HasPrefix(lines[1], "[checks] tests_unverified 0.95 (flagged), partial_work 0.00") {
		t.Errorf("thoughts: %q", lines)
	}
}

func TestUsageUpdateSendsTheContextLimitAsSize(t *testing.T) {
	u := usageUpdate(agent.SessionUsage{Context: 1200, Limit: 300000})
	if u.UsageUpdate == nil || u.UsageUpdate.Size != 300000 || u.UsageUpdate.Used != 1200 {
		t.Errorf("usage update = %+v", u.UsageUpdate)
	}
}
