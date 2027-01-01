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

// A driver's move to another Claude tier keeps the reasoning blocks: the API
// gives the new model those it can read and drops the others itself.
func TestSetTierKeepsReasoning(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Thinking: "plan", Commands: []string{"echo hi"}}, fakellm.Step{Thinking: "more", Text: "done"})
	cheap := fakellm.New(t, fakellm.Step{Text: "ok"})
	cfg := guidedConfig(t, strong, cheap, nil)
	cfg.Tiers["cheap"] = cfg.Tiers["medium"]
	delete(cfg.Tiers, "medium")
	s, err := New(cfg, Options{Cwd: t.TempDir(), Instructions: "HOST RULES"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(strong.Messages(1), ""), `"thinking":"plan"`) {
		t.Fatal("the first model's reasoning is not in the transcript")
	}
	if _, err := s.SetTier(context.Background(), "cheap", true); err != nil {
		t.Fatal(err)
	}
	// The published context follows the new model's limit and window.
	if got := s.Context(); got.Limit != int64(s.contextLimit()) || got.Window != int64(s.client.Model().Window()) {
		t.Errorf("context after SetTier = %+v", got)
	}
	if _, err := s.Prompt(context.Background(), "again", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cheap.Messages(0), "\n"); !strings.Contains(got, `"thinking":"plan"`) || !strings.Contains(got, "echo hi") {
		t.Errorf("cheap was sent: %s", got)
	}
	if !strings.Contains(cheap.System(0), "HOST RULES") {
		t.Error("the system prompt lost the host's instructions")
	}
}

// A reasoning block is tied to the system prompt too: a move that changes the
// prompt (a session an older agent started) drops them.
func TestSetTierDropsReasoningWhenThePromptChanges(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Thinking: "plan", Commands: []string{"echo hi"}}, fakellm.Step{Text: "done"})
	medium := fakellm.New(t, fakellm.Step{Text: "ok"})
	s, err := New(guidedConfig(t, strong, medium, nil), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	s.Meta.System = "an older agent's prompt"
	if _, err := s.SetTier(context.Background(), "medium", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "again", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(medium.Messages(0), "\n"); strings.Contains(got, `"thinking"`) || !strings.Contains(got, "echo hi") {
		t.Errorf("medium was sent: %s", got)
	}
}
