package main

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/stats"
)

// statsSessions runs two sessions against a fake model: one with a command
// and a helper's ledger line, one with a single reply.
func statsSessions(t *testing.T) (a, b *agent.Session) {
	t.Helper()
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{`echo '{"kind":"ask","cost":0.5}' >> "$STUDIO_AGENT_SESSION/ledger.jsonl"`, "exit 1"}},
		fakellm.Step{Text: "first done"},
		fakellm.Step{Text: "second done"},
	)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	var sessions []*agent.Session
	for _, task := range []string{"one", "two"} {
		s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Prompt(context.Background(), task, nil, agent.Events{}); err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, s)
	}
	return sessions[0], sessions[1]
}

func TestStatsOverTwoSessions(t *testing.T) {
	a, b := statsSessions(t)

	out := captureStdout(t, func() {
		if err := cmdStats([]string{"-json"}); err != nil {
			t.Error(err)
		}
	})
	var rep stats.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(rep.Sessions) != 2 || rep.Sessions[0].ID != a.Meta.ID || rep.Sessions[1].ID != b.Meta.ID {
		t.Fatalf("sessions: %s", out)
	}
	r := rep.Sessions[0]
	if r.Tier != "strong" || *r.Prompts != 1 || *r.ModelCalls != 2 || *r.Commands != 2 ||
		math.Abs(r.Cost-a.Cost()) > 1e-9 || r.HelperCost != 0.5 || math.Abs(r.CacheReadShare-100.0/115) > 1e-9 ||
		r.OutTokens != 40 || *r.ModelSeconds <= 0 || *r.CommandSeconds <= 0 || *r.PeakContext != 135 ||
		*r.FinalContext != 135 || *r.EditsAdopted != 0 || *r.ChecksFlagged != 0 || r.LastStop != llm.StopEnd {
		t.Errorf("first session: %s", out)
	}
	if r := rep.Sessions[1]; *r.ModelCalls != 1 || *r.Commands != 0 || r.HelperCost != 0 || *r.CommandSeconds != 0 {
		t.Errorf("second session: %s", out)
	}
	tot := rep.Totals
	if tot.Sessions != 2 || *tot.Prompts != 2 || *tot.ModelCalls != 3 || *tot.Commands != 2 ||
		math.Abs(tot.Cost-(a.Cost()+b.Cost())) > 1e-9 || tot.HelperCost != 0.5 || tot.OutTokens != 60 ||
		*tot.PeakContext != 135 || tot.FinalContext != nil {
		t.Errorf("totals: %s", out)
	}

	// Text: a header, a row per session and the totals, read from the
	// sessions directory named on the command line.
	out = captureStdout(t, func() {
		if err := cmdStats([]string{filepath.Dir(a.Dir)}); err != nil {
			t.Error(err)
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "SESSION") {
		t.Fatalf("text:\n%s", out)
	}
	if f := strings.Fields(lines[1]); f[0] != a.Meta.ID || f[1] != "strong" || f[2] != "1" || f[3] != "2" || f[4] != "2" ||
		f[6] != "$0.50" || f[7] != "87%" || f[len(f)-1] != "end" {
		t.Errorf("first row: %q", lines[1])
	}
	if f := strings.Fields(lines[3]); f[0] != "total" || f[1] != "(2)" || f[2] != "2" || f[3] != "3" {
		t.Errorf("totals row: %q", lines[3])
	}

	// One session by its own directory; -since leaves out none of these.
	out = captureStdout(t, func() {
		if err := cmdStats([]string{"-json", "-since", "1h", b.Dir}); err != nil {
			t.Error(err)
		}
	})
	if err := json.Unmarshal([]byte(out), &rep); err != nil || len(rep.Sessions) != 1 || rep.Sessions[0].ID != b.Meta.ID {
		t.Errorf("one session: %s", out)
	}
}

// A session from before the event log shows what meta.json and the ledger
// give, and leaves the rest empty.
func TestStatsWithoutAnEventLog(t *testing.T) {
	a, _ := statsSessions(t)
	if err := os.Remove(filepath.Join(a.Dir, agent.EventsFile)); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := cmdStats([]string{"-json", a.Dir}); err != nil {
			t.Error(err)
		}
	})
	var rep stats.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil || len(rep.Sessions) != 1 {
		t.Fatalf("%v: %s", err, out)
	}
	r := rep.Sessions[0]
	if r.Prompts != nil || r.ModelCalls != nil || r.Commands != nil || r.ModelSeconds != nil || r.CommandSeconds != nil ||
		r.PeakContext != nil || r.EditsAdopted != nil || r.ChecksFlagged != nil || r.LastStop != "" {
		t.Errorf("event numbers should be empty: %s", out)
	}
	if math.Abs(r.Cost-a.Cost()) > 1e-9 || r.HelperCost != 0.5 || r.OutTokens != 40 || *r.FinalContext != 135 || r.Tier != "strong" {
		t.Errorf("meta and ledger numbers: %s", out)
	}
	if rep.Totals.Prompts != nil || rep.Totals.Cost != r.Cost {
		t.Errorf("totals: %+v", rep.Totals)
	}

	out = captureStdout(t, func() {
		if err := cmdStats([]string{a.Dir}); err != nil {
			t.Error(err)
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[1], a.Meta.ID+"  strong") || !strings.Contains(lines[1], "$0.50") {
		t.Errorf("text:\n%s", out)
	}
}

func TestStatsSince(t *testing.T) {
	for in, want := range map[string]float64{"24h": 24, "90m": 1.5, "7d": 168, "": 0} {
		if d, err := stats.Since(in); err != nil || d.Hours() != want {
			t.Errorf("Since(%q) = %v, %v", in, d, err)
		}
	}
	if _, err := stats.Since("soon"); err == nil {
		t.Error("Since(soon) should fail")
	}
}

// editSession runs a scripted session whose model cuts two results out of the
// transcript, then reads one of the commands again.
func editSession(t *testing.T) *agent.Session {
	t.Helper()
	edit := `python3 - <<'EOF'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[2]["content"][0]["content"] = "x"
m[2]["content"][1]["content"] = "x"
json.dump(m, open(p, "w"))
EOF`
	u := func(in, cr, cw int) *fakellm.Usage { return &fakellm.Usage{In: in, CacheRead: cr, CacheWrite: cw} }
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"seq 1 300", "seq 1 400"}, Usage: u(10, 0, 990)},
		fakellm.Step{Commands: []string{edit}, Usage: u(10, 1000, 90)},
		fakellm.Step{Commands: []string{"seq 1 300"}, Usage: u(0, 100, 200)},
		fakellm.Step{Commands: []string{"echo hi"}, Usage: u(0, 300, 20)},
		fakellm.Step{Text: "ok", Usage: u(0, 320, 10)},
	)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir(), Labels: map[string]string{"ticket": "T-7", "repo": "r"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, agent.Events{}); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestStatsPayoffRereadsAndLabels(t *testing.T) {
	s := editSession(t)
	out := captureStdout(t, func() {
		if err := cmdStats([]string{"-json", s.Dir}); err != nil {
			t.Error(err)
		}
	})
	var rep stats.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	r := rep.Sessions[0]
	events, err := agent.ReadEvents(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var res int64
	for _, e := range events {
		if e.Type == "edit" {
			res = e.ResultsTokens
		}
	}
	// Context fell from 1100, plus the results that followed the edit, to
	// 300; of the 200 tokens the call after it wrote to the cache at $5/M
	// instead of reading them at $0.20/M, the results would have been
	// written anyway; two calls came later.
	removed := 1100 + res - 300
	cost, saved := float64(max(200-res, 0))*(5-0.2)/1e6, float64(removed)*2*0.2/1e6
	if res <= 0 || *r.TokensRemoved != removed || math.Abs(*r.EditCost-cost) > 1e-12 || math.Abs(*r.EditSaved-saved) > 1e-12 ||
		math.Abs(*r.EditNet-(saved-cost)) > 1e-12 || len(r.Edits) != 1 || r.Edits[0].LaterCalls != 2 {
		t.Errorf("payoff (results %d): %s", res, out)
	}
	if *r.Rereads != 1 || r.Ticket != "T-7" || r.Labels["repo"] != "r" {
		t.Errorf("rereads and labels: %s", out)
	}
	if *rep.Totals.Rereads != 1 || *rep.Totals.TokensRemoved != removed {
		t.Errorf("totals: %+v", rep.Totals)
	}
	text := captureStdout(t, func() {
		if err := cmdStats([]string{s.Dir}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(text, "T-7") || !strings.Contains(text, "only the model calls made so far") {
		t.Errorf("text:\n%s", text)
	}
}

func TestStatsOfAnOldEditLeavesPayoffEmpty(t *testing.T) {
	s := editSession(t)
	// An event log from before edits were measured has none of the new fields.
	events, err := agent.ReadEvents(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, e := range events {
		if e.Type == "reread" {
			continue
		}
		if e.Type == "edit" {
			e.ContextBefore, e.ContextAfter = 0, 0
		}
		b, _ := json.Marshal(e)
		kept = append(kept, string(b))
	}
	if err := os.WriteFile(filepath.Join(s.Dir, agent.EventsFile), []byte(strings.Join(kept, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := stats.Collect([]string{s.Dir}, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := rep.Sessions[0]
	if *r.EditsAdopted != 1 || r.TokensRemoved != nil || r.EditNet != nil || r.Rereads != nil || r.Edits != nil {
		t.Errorf("row: %+v", r)
	}
}

func TestStatsCurve(t *testing.T) {
	s := editSession(t)
	out := captureStdout(t, func() {
		if err := cmdStats([]string{"-curve", s.Dir}); err != nil {
			t.Error(err)
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 6 {
		t.Fatalf("curve:\n%s", out)
	}
	// Turn 3 is the call after the edit: context 300, 100 of 300 input read
	// from the cache; the call that carried the edit command is turn 2.
	want := [][]string{{"1", "1000", "0%"}, {"2", "1100", "91%"}, {"3", "300", "33%", "edit"}, {"4", "320", "94%"}, {"5", "330", "97%"}}
	for i, w := range want {
		if got := strings.Fields(lines[i+1]); strings.Join(got, " ") != strings.Join(w, " ") {
			t.Errorf("line %d: %v, want %v", i+1, got, w)
		}
	}
}

func TestRunLabelFlag(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "ok"})
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"tiers": {"strong": {"api": "anthropic", "base_url": "` + f.URL() + `", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	if err := cmdRun(context.Background(), []string{"-C", t.TempDir(), "-quiet", "-label", "ticket=T-3", "-label", "repo=x/y", "go"}); err != nil {
		t.Fatal(err)
	}
	rep, err := stats.Collect([]string{filepath.Join(agent.Home(), "sessions")}, 0)
	if err != nil || len(rep.Sessions) != 1 || rep.Sessions[0].Ticket != "T-3" || rep.Sessions[0].Labels["repo"] != "x/y" {
		t.Errorf("sessions: %+v, %v", rep.Sessions, err)
	}
	if err := cmdRun(context.Background(), []string{"-label", "colour=red", "go"}); err == nil {
		t.Error("an unknown label key should fail")
	}
}

// Commands are counted by the known tool they ran, per session and in total.
func TestStatsToolUseByName(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"gorefactor --help", "gorefactor rename x y; redline run", "echo hi"}},
		fakellm.Step{Text: "done"},
	)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, agent.Events{}); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := cmdStats([]string{"-json"}); err != nil {
			t.Error(err)
		}
	})
	var rep stats.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"gorefactor": 2, "redline": 1}
	if !reflect.DeepEqual(rep.Sessions[0].ToolUse, want) || !reflect.DeepEqual(rep.Totals.ToolUse, want) {
		t.Errorf("tool use: %s", out)
	}
	out = captureStdout(t, func() { _ = cmdStats(nil) })
	if !strings.Contains(out, "Tool use by name (commands): gorefactor 2, redline 1\n") {
		t.Errorf("text lacks the tool use line:\n%s", out)
	}
}
