package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// Current models return no reasoning text unless the request asks for a
// summary, so a client saw no thought while the model worked (2026-12-05).
func TestReasoningSummariesAreAskedForUnlessOff(t *testing.T) {
	for display, want := range map[string]bool{"": true, "off": false} {
		f := fakellm.New(t, fakellm.Step{Thinking: "plan", Text: "done"})
		llm.Retries = 0
		t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
		t.Setenv("TEST_KEY", "k")
		cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
			"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5", ThinkingDisplay: display},
		}}
		s, err := New(cfg, Options{Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		var thought strings.Builder
		if _, err := s.Prompt(context.Background(), "go", nil, Events{Thought: func(d string) { thought.WriteString(d) }}); err != nil {
			t.Fatal(err)
		}
		got := f.Field(0, "thinking")
		if strings.Contains(got, `"display":"summarized"`) != want || !strings.Contains(got, `"adaptive"`) {
			t.Errorf("thinking_display %q: request thinking = %s", display, got)
		}
		if !strings.Contains(thought.String(), "plan") {
			t.Errorf("thinking_display %q: the reasoning did not reach the client: %q", display, thought.String())
		}
	}
}
