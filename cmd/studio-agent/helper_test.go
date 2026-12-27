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
	if os.Getenv("STUDIO_AGENT_TEST_MCP") == "1" {
		fakeMCPServer()
		os.Exit(0)
	}
	if os.Getenv("STUDIO_AGENT_TEST_AS_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	home, err := os.MkdirTemp("", "studio-agent-test-home")
	if err != nil {
		panic(err)
	}
	withoutInstalledBinary()
	os.Setenv("HOME", home) // no skills from the developer's ~/.claude/skills
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

// onPath puts this test binary on PATH as studio-agent.
func onPath(t *testing.T) string {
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
	// Commands run in a login shell whose profile may put an installed
	// studio-agent in front; the agent puts this directory first again.
	t.Cleanup(agent.SetExecutable(func() (string, error) { return filepath.Join(bin, "studio-agent"), nil }))
	t.Setenv("STUDIO_AGENT_TEST_AS_MAIN", "1")
	// Without the socket a helper would fall back to a config file; make
	// sure there is none to find.
	t.Setenv("STUDIO_AGENT_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
	return bin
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
	// The socket is served until the session closes, not only for the prompt.
	s.Close()
	if sock := filepath.Join(agent.HelpersDir(), filepath.Base(s.Dir)+".sock"); len(sock) <= 103 {
		if _, err := os.Stat(sock); !os.IsNotExist(err) {
			t.Errorf("the socket outlived the session: %v", err)
		}
	}
}

func TestSubTierDefaultsToMediumAndStrongNeedsAReason(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{
			`studio-agent sub "no tier"`,
			`studio-agent sub -tier strong "no reason"`,
			`studio-agent sub -tier strong -why "needs the deep refactor" "with reason"`,
		}},
		fakellm.Step{Text: "default done"},
		fakellm.Step{Text: "strong done"},
		fakellm.Step{Text: "All done."},
	)
	onPath(t)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, MaxParallel: 1, Tiers: map[string]llm.Model{
		"strong": m, "medium": m, "cheap": m}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var outputs []string
	if _, err := s.Prompt(context.Background(), "go", nil, agent.Events{
		ToolEnd: func(_, out string, _ int, _ time.Duration) { mu.Lock(); outputs = append(outputs, out); mu.Unlock() },
	}); err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 3 {
		t.Fatalf("outputs: %q", outputs)
	}
	if !strings.Contains(outputs[1], "-tier strong needs -why") || !strings.Contains(outputs[1], "medium tier by default") {
		t.Errorf("strong without a reason: %s", outputs[1])
	}
	if strings.Contains(outputs[1], "sub-agent:") || !strings.Contains(outputs[2], "strong done") {
		t.Errorf("outputs: %q", outputs)
	}
	ledger, _ := os.ReadFile(filepath.Join(s.Dir, "ledger.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(ledger)), "\n")
	if len(lines) != 2 {
		t.Fatalf("ledger: %s", ledger)
	}
	if !strings.Contains(lines[0], `"tier":"medium"`) || strings.Contains(lines[0], `"why"`) {
		t.Errorf("default helper: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"tier":"strong"`) || !strings.Contains(lines[1], `"why":"needs the deep refactor"`) {
		t.Errorf("strong helper: %s", lines[1])
	}
	by := agent.LedgerTiers(s.Dir)
	if len(by) != 2 || by["medium"] <= 0 || by["strong"] <= 0 {
		t.Errorf("cost by tier: %v", by)
	}
	out := captureStdout(t, func() {
		if err := cmdStats([]string{s.Dir}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "Helper cost by tier: medium $") || !strings.Contains(out, ", strong $") {
		t.Errorf("stats:\n%s", out)
	}
}

func TestUnbindableHelperSocketStillGivesAWorkingPrompt(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{`studio-agent sub "look around"`, `echo fine`}},
		fakellm.Step{Text: "All done."},
	)
	onPath(t)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, MaxParallel: 1, Tiers: map[string]llm.Model{
		"strong": m, "medium": m, "cheap": m}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	// A non-empty directory where the socket goes: removing it and binding
	// there both fail.
	blocker := filepath.Join(agent.HelpersDir(), filepath.Base(s.Dir)+".sock")
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if len(blocker) > 103 {
		t.Skip("the socket would go to a temporary directory")
	}
	var outputs []string
	var mu sync.Mutex
	res, err := s.Prompt(context.Background(), "go", nil, agent.Events{
		ToolEnd: func(_, out string, _ int, _ time.Duration) { mu.Lock(); outputs = append(outputs, out); mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "All done." || len(outputs) != 2 {
		t.Fatalf("result %+v, outputs %q", res, outputs)
	}
	if !strings.Contains(outputs[0], "helper commands are unavailable") || !strings.Contains(outputs[0], "serving helper commands") {
		t.Errorf("sub: %s", outputs[0])
	}
	if !strings.Contains(outputs[1], "fine") {
		t.Errorf("echo: %s", outputs[1])
	}
	events, _ := os.ReadFile(filepath.Join(s.Dir, agent.EventsFile))
	if !strings.Contains(string(events), `"type":"helpers_unavailable"`) {
		t.Errorf("events: %s", events)
	}
}

// A studio-agent that the login profile puts first on PATH is not the one the
// commands run.
func TestAnInstalledStudioAgentDoesNotHideTheOneUnderTest(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{`command -v studio-agent; studio-agent ask "hi"`}},
		fakellm.Step{Text: "the answer"},
		fakellm.Step{Text: "All done."},
	)
	bin := onPath(t)
	llm.Retries = 0
	decoy := t.TempDir()
	if err := os.WriteFile(filepath.Join(decoy, "studio-agent"), []byte("#!/bin/sh\necho DECOY RAN\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	profile := "export PATH=" + decoy + ":$PATH\n"
	for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(profile), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, MaxParallel: 1, Tiers: map[string]llm.Model{
		"strong": m, "medium": m, "cheap": m}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var outputs []string
	if _, err := s.Prompt(context.Background(), "go", nil, agent.Events{
		ToolEnd: func(_, out string, _ int, _ time.Duration) { outputs = append(outputs, out) },
	}); err != nil {
		t.Fatal(err)
	}
	if len(outputs) != 1 || strings.Contains(outputs[0], "DECOY") || !strings.Contains(outputs[0], "the answer") ||
		!strings.Contains(outputs[0], filepath.Join(bin, "studio-agent")) {
		t.Errorf("outputs: %q", outputs)
	}
}
