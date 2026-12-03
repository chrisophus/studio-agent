package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// TestMain lets the test binary stand in for studio-agent, so commands the
// loop runs can call `studio-agent ask` and the rest.
func TestMain(m *testing.M) {
	if os.Getenv("STUDIO_AGENT_TEST_AS_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// onPath puts this test binary on PATH as studio-agent.
func onPath(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(bin, "studio-agent")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STUDIO_AGENT_TEST_AS_MAIN", "1")
	// Without the socket a helper would fall back to a config file; make
	// sure there is none to find.
	t.Setenv("STUDIO_AGENT_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
}

func TestCommandsGetNoKeysAndHelpersStillWork(t *testing.T) {
	f := fakellm.New(t,
		// The main loop's first reply: look for the keys, then use helpers.
		fakellm.Step{Commands: []string{
			`echo "test=[$TEST_KEY] decision=[$DECISION_KEY]"; echo "socket=${STUDIO_AGENT_SOCKET:+set}"`,
			`studio-agent ask -tier cheap "what is up"`,
			`studio-agent sub -tier medium "look around"`,
		}},
		// ask's call.
		fakellm.Step{Text: "the cheap answer"},
		// The sub-agent's loop: its own command, then its reply.
		fakellm.Step{Commands: []string{`echo "sub sees [$TEST_KEY]"; studio-agent ask "inner"`}},
		fakellm.Step{Text: "inner answer"},
		fakellm.Step{Text: "sub finished"},
		fakellm.Step{Text: "All done."},
	)
	onPath(t)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "secret-model-key")
	t.Setenv("DECISION_KEY", "secret-decision-key")
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	// One call at a time: the fake model's script expects ask's request
	// before the sub-agent's.
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, MaxParallel: 1, Tiers: map[string]llm.Model{
		"strong": m, "medium": m, "cheap": m},
		Decision: &config.Decision{URL: "http://127.0.0.1:1", KeyEnv: "DECISION_KEY", Model: "d", Checks: []config.Check{}}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var outputs []string
	res, err := s.Prompt(context.Background(), "go", nil, agent.Events{
		ToolEnd: func(_, out string, _ int, _ time.Duration) { mu.Lock(); outputs = append(outputs, out); mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "All done." {
		t.Fatalf("result = %+v", res)
	}
	if len(outputs) != 3 {
		t.Fatalf("outputs: %q", outputs)
	}
	all := strings.Join(outputs, "\n")
	if strings.Contains(all, "secret") {
		t.Errorf("a command saw a key:\n%s", all)
	}
	for i, want := range []string{"test=[] decision=[]\nsocket=set", "the cheap answer\n[exit code: 0]", "sub finished\n[sub-agent: end"} {
		if !strings.Contains(outputs[i], want) {
			t.Errorf("output %d lacks %q:\n%s", i, want, outputs[i])
		}
	}
	// The sub-agent's own command got no key either, and its ask worked.
	sub := f.Messages(4)
	if last := sub[len(sub)-1]; !strings.Contains(last, `sub sees []`) || !strings.Contains(last, "inner answer") {
		t.Errorf("the sub-agent's command output: %s", last)
	}
	// The helpers' cost reached the session's ledger.
	ledger, _ := os.ReadFile(filepath.Join(s.Dir, "ledger.jsonl"))
	if !strings.Contains(string(ledger), `"kind":"ask"`) || !strings.Contains(string(ledger), `"kind":"sub"`) {
		t.Errorf("ledger: %s", ledger)
	}
	if s.Cost() <= s.Meta.Cost {
		t.Errorf("cost %v does not include the helpers (loop alone %v)", s.Cost(), s.Meta.Cost)
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "helpers.sock")); !os.IsNotExist(err) && len(filepath.Join(s.Dir, "helpers.sock")) <= 103 {
		t.Errorf("the socket outlived the prompt: %v", err)
	}
}
