package main

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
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
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "SESSION") {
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
	if len(lines) != 3 || !strings.HasPrefix(lines[1], a.Meta.ID+"  strong") || !strings.Contains(lines[1], "$0.50") {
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
