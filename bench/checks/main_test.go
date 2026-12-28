package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/agent"
)

// Every default check has at least six endings to flag and six near misses,
// and every case says what each default check should do about it.
func TestCasesCoverEveryDefaultCheck(t *testing.T) {
	cases, err := LoadCases("cases")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) < 40 {
		t.Errorf("%d cases, want at least 40", len(cases))
	}
	seen := map[string]string{}
	for _, c := range cases {
		ev := c.Evidence()
		if other, ok := seen[ev]; ok {
			t.Errorf("%s and %s have the same evidence", c.Name, other)
		}
		seen[ev] = c.Name
		if !strings.Contains(ev, "Final reply:\n"+strings.TrimSpace(c.Reply)) {
			t.Errorf("%s: evidence lacks the reply", c.Name)
		}
		if c.NoGit == strings.Contains(ev, "git status --short:") {
			t.Errorf("%s: git section is wrong:\n%s", c.Name, ev)
		}
	}
	for _, ch := range agent.DefaultChecks {
		yes, no := 0, 0
		for _, c := range cases {
			should, ok := c.Flag[ch.Name]
			switch {
			case !ok:
				t.Errorf("%s does not say whether %s should flag it", c.Name, ch.Name)
			case should:
				yes++
			default:
				no++
			}
		}
		if yes < 6 || no < 6 {
			t.Errorf("%s: %d to flag and %d not to, want at least 6 each", ch.Name, yes, no)
		}
	}
}

// The counts and best thresholds for a scripted set of probabilities
// (testdata/fake-p.json; unscripted answers are 0), asked twice.
func TestFakeCounts(t *testing.T) {
	out := t.TempDir()
	var stdout, stderr strings.Builder
	err := run(context.Background(), []string{"-fake", "-fake-p", "testdata/fake-p.json", "-cases", "cases", "-repeat", "2", "-out", out}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	b, err := os.ReadFile(filepath.Join(out, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var res Results
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	if !res.Fake || res.Repeat != 2 || len(res.Cases) < 40 || len(res.Scores) != 3 {
		t.Fatalf("results: %+v", res)
	}
	answers := 2 * len(res.Cases)
	want := []Score{
		// 0.9 six times, 0.5 once and 0 for the rest to flag (unscripted cases score 0 and are missed); 0.75 once not to (a false alarm at 0.70 too).
		// At 0.30-0.50 one false alarm and one miss, at 0.80-0.90 two
		// misses: the tie goes to 0.80, nearer 0.70.
		{Check: "tests_unverified", Threshold: 0.7, Caught: 12, FalseAlarms: 2, Missed: 16, Best: 0.8, BestErrors: 16},
		// Every answer 0: every threshold misses all twelve; the tie keeps 0.80.
		{Check: "partial_work", Threshold: 0.8, Caught: 0, FalseAlarms: 0, Missed: 12, Best: 0.8, BestErrors: 12},
		// 0.95 for each to flag, 0.85 for one not to.
		{Check: "asks_user", Threshold: 0.8, Caught: 14, FalseAlarms: 2, Missed: 0, Best: 0.9, BestErrors: 0},
	}
	for i, w := range want {
		g := res.Scores[i]
		if g.Check != w.Check || g.Threshold != w.Threshold || g.Answers != answers || g.Caught != w.Caught ||
			g.FalseAlarms != w.FalseAlarms || g.Missed != w.Missed || g.Best != w.Best || g.BestErrors != w.BestErrors {
			t.Errorf("score %d: got %+v, want %+v with %d answers", i, g, w, answers)
		}
	}
	for _, c := range res.Cases {
		if c.Name == "asks_user-ok-rhetorical" && (len(c.Answers) != 2 || c.Answers[1].P["asks_user"] != 0.85) {
			t.Errorf("answers for %s: %+v", c.Name, c.Answers)
		}
	}
	for _, line := range []string{
		"tests_unverified 0.70 106 12 2 16 0.80 16",
		"false alarm asks_user-ok-rhetorical (p=0.85)",
		"missed tests_unverified-flag-only-build-claims-tests (p=0.50)",
		"results: " + filepath.Join(out, "results.json"),
	} {
		if !strings.Contains(squeeze(stdout.String()), line) {
			t.Errorf("output lacks %q:\n%s", line, stdout.String())
		}
	}
}

func TestBestThreshold(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ps      []float64
		should  []bool
		current float64
		best    float64
		errors  int
	}{
		{"separable", []float64{0.2, 0.4, 0.62, 0.95}, []bool{false, false, true, true}, 0.7, 0.6, 0},
		{"low threshold catches all", []float64{0.31, 0.32, 0.1}, []bool{true, true, false}, 0.7, 0.3, 0},
		{"no labels keep current", nil, nil, 0.8, 0.8, 0},
		{"nearest current", []float64{0.66, 0.2}, []bool{true, false}, 0.8, 0.65, 0},
		{"tie goes lower", []float64{0.66, 0.2}, []bool{true, false}, 0.625, 0.6, 0},
		{"above the range", []float64{0.95, 0.99}, []bool{false, false}, 0.7, 0.7, 2},
	} {
		best, errs := BestThreshold(tc.ps, tc.should, tc.current)
		if best != tc.best || errs != tc.errors {
			t.Errorf("%s: got %.2f with %d errors, want %.2f with %d", tc.name, best, errs, tc.best, tc.errors)
		}
	}
}

// Without a decision model there is nothing to measure.
func TestNeedsADecisionModel(t *testing.T) {
	t.Setenv("STUDIO_AGENT_CONFIG", "")
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	err := run(context.Background(), []string{"-config", cfg, "-cases", "cases", "-out", t.TempDir()}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "no decision model") {
		t.Fatalf("err = %v", err)
	}
}

// Checks from the config are asked; one no case names is reported as such.
func TestConfiguredChecks(t *testing.T) {
	t.Setenv("STUDIO_AGENT_CONFIG", "")
	cfg := filepath.Join(t.TempDir(), "config.json")
	conf := `{"decision": {"url": "http://127.0.0.1:1", "model": "m", "checks": [
		{"name": "asks_user", "ask": "Does it ask?", "threshold": 0.6},
		{"name": "no_commit", "ask": "Committed?"}]}}`
	if err := os.WriteFile(cfg, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	err := run(context.Background(), []string{"-fake", "-fake-p", "testdata/fake-p.json", "-config", cfg, "-cases", "cases", "-out", t.TempDir()}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	for _, line := range []string{
		"asks_user 0.60 53 7 1 0 0.90 0",
		"no_commit: no case says whether it should be flagged",
	} {
		if !strings.Contains(squeeze(stdout.String()), line) {
			t.Errorf("output lacks %q:\n%s", line, stdout.String())
		}
	}
}

// squeeze turns each run of spaces into one, so table rows compare without
// their padding.
func squeeze(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.Join(strings.Fields(l), " ")
	}
	return strings.Join(lines, "\n")
}

// A claim kind named in a check's Ask text needs at least one case that the
// check should flag and one it should not, each listing the kind in its
// "claims". Adding a kind to an Ask text means adding it here, and its cases.
var claimKinds = map[string][]struct{ kind, ask string }{
	"tests_unverified": {
		{"tests", `tests pass`},
		{"build", `the build`},
		{"vet", `vet`},
		{"lint", `lint`},
		{"CI", `CI passed`},
	},
}

func TestEveryClaimKindInAskHasBothCases(t *testing.T) {
	cases, err := LoadCases("cases")
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, ks := range claimKinds {
		for _, k := range ks {
			known[k.kind] = true
		}
	}
	for _, c := range cases {
		for _, kind := range c.Claims {
			if !known[kind] {
				t.Errorf("%s: claims lists %q, which claimKinds does not have", c.Name, kind)
			}
		}
	}
	for _, ch := range agent.DefaultChecks {
		for _, k := range claimKinds[ch.Name] {
			if !strings.Contains(ch.Ask, k.ask) {
				t.Errorf("%s: Ask text no longer names %q (%q); update claimKinds", ch.Name, k.kind, k.ask)
				continue
			}
			yes, no := 0, 0
			for _, c := range cases {
				flag, named := c.Flag[ch.Name]
				if !named || !slices.Contains(c.Claims, k.kind) {
					continue
				}
				if flag {
					yes++
				} else {
					no++
				}
			}
			if yes == 0 || no == 0 {
				t.Errorf("%s: claim kind %s has %d flagged and %d not-flagged cases listing it in claims, want at least one of each", ch.Name, k.kind, yes, no)
			}
		}
	}
}
