package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// subJobSession is a session whose main loop is on main and whose sub-agents
// (the medium tier) are on sub, with timeoutS for each command.
func subJobSession(t *testing.T, main, sub *fakellm.Model, timeoutS int) *agent.Session {
	t.Helper()
	onPath(t)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	tier := func(f *fakellm.Model) llm.Model {
		return llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	}
	s, err := agent.New(&config.Config{Main: "strong", DefaultTimeoutS: timeoutS, Tiers: map[string]llm.Model{
		"strong": tier(main), "medium": tier(sub)}}, agent.Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// promptOutputs runs a prompt and returns what its commands gave the model.
func promptOutputs(t *testing.T, s *agent.Session, text string) map[string]string {
	t.Helper()
	var mu sync.Mutex
	commands, outputs := map[string]string{}, map[string]string{}
	if _, err := s.Prompt(context.Background(), text, nil, agent.Events{
		ToolStart: func(id, command string, _ int) { mu.Lock(); commands[id] = command; mu.Unlock() },
		ToolEnd:   func(id, out string, _ int, _ time.Duration) { mu.Lock(); outputs[commands[id]] = out; mu.Unlock() },
	}); err != nil {
		t.Fatal(err)
	}
	return outputs
}

// nextPromptSees waits for a job's news, sends a prompt and returns what is new
// to the model in it: the messages after its own last reply.
func nextPromptSees(t *testing.T, s *agent.Session, f *fakellm.Model) string {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !s.HasJobNotices(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the job never had news")
		}
	}
	n := f.Requests()
	promptOutputs(t, s, "anything new?")
	msgs := f.Messages(n)
	i := len(msgs)
	for i > 0 && !strings.Contains(msgs[i-1], `"role":"assistant"`) {
		i--
	}
	return strings.Join(msgs[i:], "\n")
}

// A command that reaches its timeout with a sub-agent at work in it becomes a
// job, and the sub-agent finishes there. Any other command is killed, also one
// that only names the sub command.
func TestASubAgentOutlivesItsCommandsTimeout(t *testing.T) {
	const sub, other = `echo before; studio-agent sub "look around"`, `: studio-agent sub; sleep 60`
	f := fakellm.New(t, fakellm.Step{Commands: []string{sub, other}}).Then(fakellm.Step{Text: "ok"})
	m := fakellm.New(t, fakellm.Step{Text: "the sub-agent's findings", Delay: 6 * time.Second})
	s := subJobSession(t, f, m, 3)
	out := promptOutputs(t, s, "go")
	for _, want := range []string{"before\n[timed out after 3s with a sub-agent still at work", "moved to the background as job 1", "studio-agent job wait 1"} {
		if !strings.Contains(out[sub], want) {
			t.Errorf("the sub-agent's command lacks %q:\n%s", want, out[sub])
		}
	}
	if !strings.Contains(out[other], "[timed out after 3s; the command was killed.") {
		t.Errorf("the command without a sub-agent: %s", out[other])
	}
	if news := nextPromptSees(t, s, f); !strings.Contains(news, "exited with code 0") || !strings.Contains(news, "the sub-agent's findings") || !strings.Contains(news, "[sub-agent: end") {
		t.Errorf("the news of the sub-agent's end: %s", news)
	}
}

// sub -nowait returns while the sub-agent works; its task reaches it as
// written, and its whole reply reaches the agent that started it.
func TestSubNowaitRunsAsAJob(t *testing.T) {
	const task = `-v isn't "$HOME"; rm $(x)`
	const start = "studio-agent sub -nowait -- '-v isn'\\''t \"$HOME\"; rm $(x)'"
	const noTier = `studio-agent sub -nowait -tier nope "x"`
	f := fakellm.New(t, fakellm.Step{Commands: []string{start, noTier}}).Then(fakellm.Step{Text: "ok"})
	reply := "FIRST LINE\n" + strings.Repeat("a finding, one of many\n", 150) + "LAST LINE"
	m := fakellm.New(t, fakellm.Step{Text: reply, Delay: 2 * time.Second})
	s := subJobSession(t, f, m, 60)
	began := time.Now()
	out := promptOutputs(t, s, "go")
	if s.HasJobNotices() || time.Since(began) > 30*time.Second {
		t.Error("the prompt waited for the sub-agent")
	}
	if !strings.Contains(out[start], "job 1 (sub) started") || !strings.Contains(out[start], "[exit code: 0]") {
		t.Errorf("sub -nowait: %s", out[start])
	}
	if !strings.Contains(out[noTier], `no tier "nope"`) || strings.Contains(out[noTier], "started") {
		t.Errorf("sub -nowait on an unknown tier: %s", out[noTier])
	}
	news := nextPromptSees(t, s, f)
	for _, want := range []string{"job 1 (sub)", "exited with code 0", "FIRST LINE", "LAST LINE"} {
		if !strings.Contains(news, want) {
			t.Errorf("the news lacks %q: %s", want, news)
		}
	}
	if got := strings.Join(m.Messages(0), "\n"); !strings.Contains(got, task) && !strings.Contains(got, strings.ReplaceAll(task, `"`, `\"`)) {
		t.Errorf("the sub-agent was not given the task as written: %s", got)
	}
}

func TestSubNowaitNeedsASession(t *testing.T) {
	res := agent.RunHelper(context.Background(), &config.Config{}, "", agent.HelperRequest{Kind: "sub", NoWait: true, Text: "x"})
	if !strings.Contains(res.Error, "belongs to a session") {
		t.Errorf("result: %+v", res)
	}
}

// job wait takes -timeout before the id or after it, as its usage shows it.
func TestJobWaitTakesItsTimeoutOnEitherSideOfTheID(t *testing.T) {
	const after, before, bare, two = "studio-agent job wait 1 -timeout 1", "studio-agent job wait -timeout 1 1", "studio-agent job wait -timeout 1", "studio-agent job wait 1 2"
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"studio-agent job start -- sleep 60"}},
		fakellm.Step{Commands: []string{after, before, bare, two}}).Then(fakellm.Step{Text: "ok"})
	s := subJobSession(t, f, f, 20)
	out := promptOutputs(t, s, "go")
	for _, c := range []string{after, before, bare} {
		if !strings.Contains(out[c], "nothing to report after 1s") {
			t.Errorf("%s: %s", c, out[c])
		}
	}
	if !strings.Contains(out[two], "usage: studio-agent job start") {
		t.Errorf("%s: %s", two, out[two])
	}
}
