package acpserver

import (
	"context"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// A compaction in the middle of a prompt writes a summary, a model call
// that streams nothing: the client is told, so the wait does not look like
// a stall, and told again when it ends.
func TestCompactionMidPromptIsAnnounced(t *testing.T) {
	var script []fakellm.Step
	for i := 0; i < 8; i++ {
		script = append(script, fakellm.Step{Commands: []string{"echo step"}, Usage: &fakellm.Usage{In: 100}})
	}
	script = append(script,
		fakellm.Step{Commands: []string{"echo last"}, Usage: &fakellm.Usage{In: 900}}, // 90%: compact before the next request
		fakellm.Step{Text: "Asked: run steps. Done: ran them.", Usage: &fakellm.Usage{In: 1000, Out: 50}},
		fakellm.Step{Text: "done", Usage: &fakellm.Usage{In: 200}})
	f := fakellm.New(t, script...)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, ContextLimit: 1000, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	conn, rec := connectWith(t, cfg)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("run the steps")}}); err != nil {
		t.Fatal(err)
	}
	want := "compacting context|"
	var got string
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		rec.mu.Lock()
		got = strings.Join(rec.status, "|")
		rec.mu.Unlock()
		if got == want {
			return
		}
	}
	t.Errorf("status notices %q, want %q", got, want)
}
