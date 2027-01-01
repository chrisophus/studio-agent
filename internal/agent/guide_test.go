package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// guidedConfig is a config with strong and medium fake models and a fake
// decision model.
func guidedConfig(t *testing.T, strong, medium *fakellm.Model, d *fakellm.Decisions) *config.Config {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: strong.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	if medium != nil {
		cfg.Tiers["medium"] = llm.Model{API: "anthropic", BaseURL: medium.URL(), KeyEnv: "TEST_KEY", Model: "claude-sonnet-5-5"}
	}
	if d != nil {
		cfg.Decision = &config.Decision{API: "decisions", URL: d.URL(), KeyEnv: "TEST_KEY", Model: "decision-3.0", PerM: 100}
	}
	return cfg
}

func ledgerLines(t *testing.T, s *Session) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(s.Dir, "ledger.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestFlaggedFinishSendsTheModelBackOnce(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo hi", "exit 2"}},
		fakellm.Step{Text: "All tests pass."},
		fakellm.Step{Text: "CHECK-WRONG: there are no tests here."},
	)
	d := fakellm.NewDecisions(t, map[string]float64{"tests_unverified": 0.93, "asks_user": 0.1})
	s, err := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var got [][]CheckAnswer
	var shown strings.Builder
	res, err := s.Prompt(context.Background(), "fix it", nil, Events{
		Checks: func(a []CheckAnswer) { got = append(got, a) },
		Text:   func(d string) { shown.WriteString(d) }})
	if err != nil {
		t.Fatal(err)
	}
	// The answer to the check is not the reply the requester sees.
	if res.Text != "All tests pass." || f.Requests() != 3 {
		t.Fatalf("result %+v after %d requests", res, f.Requests())
	}
	if shown.String() != "All tests pass." {
		t.Errorf("requester saw %q", shown.String())
	}
	// The second finish ends the prompt without asking again.
	inputs, names := d.Calls()
	if len(inputs) != 1 || len(names[0]) != len(DefaultChecks) {
		t.Fatalf("decision calls: %v", names)
	}
	for _, want := range []string{"All tests pass.", "$ echo hi\n[exit code: 0]\n$ exit 2\n[exit code: 2]"} {
		if !strings.Contains(inputs[0], want) {
			t.Errorf("evidence lacks %q:\n%s", want, inputs[0])
		}
	}
	if len(got) != 1 || !got[0][0].Flagged || got[0][0].P != 0.93 || got[0][1].Flagged || got[0][2].Flagged {
		t.Errorf("checks reported: %+v", got)
	}
	msgs := f.Messages(2)
	last := msgs[len(msgs)-1]
	for _, want := range []string{"tests_unverified (p=0.93)", "can be wrong", "CHECK-WRONG:"} {
		if !strings.Contains(last, want) {
			t.Errorf("note lacks %q: %s", want, last)
		}
	}
	if strings.Contains(last, "asks_user") {
		t.Errorf("note names an unflagged check: %s", last)
	}
	// 1000 tokens at $100 per million is $0.10, and the meter counts it.
	l := ledgerLines(t, s)
	if len(l) != 1 || l[0]["kind"] != "check" || l[0]["cost"] != 0.1 {
		t.Errorf("ledger: %v", l)
	}
	if s.Cost()-s.Meta.Cost < 0.099 {
		t.Errorf("cost %.4f leaves out the checks", s.Cost())
	}
	// The event log has the answers, and the prompt names what was flagged.
	events := readEvents(t, s)
	if got, want := types(events), "prompt start, model, command, command, model, checks, model, check_reply, prompt end"; got != want {
		t.Errorf("events: %s, want %s", got, want)
	} else if a := events[5].Answers; len(a) != len(DefaultChecks) || !a[0].Flagged || a[0].P != 0.93 {
		t.Errorf("checks event: %+v", events[5])
	}
	if len(res.ChecksFlagged) != 1 || res.ChecksFlagged[0] != "tests_unverified" {
		t.Errorf("flagged: %v", res.ChecksFlagged)
	}
}

func TestCleanFinishEnds(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "Done."}, fakellm.Step{Text: "Again."})
	d := fakellm.NewDecisions(t, map[string]float64{"tests_unverified": 0.2})
	s, _ := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	called := 0
	for i := 0; i < 2; i++ {
		if _, err := s.Prompt(context.Background(), "go", nil, Events{Checks: func([]CheckAnswer) { called++ }}); err != nil {
			t.Fatal(err)
		}
	}
	// Each prompt gets its own checks.
	if f.Requests() != 2 || called != 2 {
		t.Errorf("%d requests, checks reported %d times", f.Requests(), called)
	}
}

func TestDecisionErrorNeverBlocksFinishing(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "Done."})
	d := fakellm.NewDecisions(t, nil)
	d.Fail(400)
	s, _ := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	res, err := s.Prompt(context.Background(), "go", nil, Events{Checks: func([]CheckAnswer) { t.Error("checks reported after an error") }})
	if err != nil || res.Text != "Done." {
		t.Fatalf("res %+v err %v", res, err)
	}
	l := ledgerLines(t, s)
	if len(l) != 1 || !strings.Contains(l[0]["error"].(string), "400") {
		t.Errorf("ledger: %v", l)
	}
}

func TestConfiguredChecksReplaceTheDefaults(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "Done."}, fakellm.Step{Text: "Fixed."})
	d := fakellm.NewDecisions(t, map[string]float64{"mine": 0.5})
	cfg := guidedConfig(t, f, nil, d)
	cfg.Decision.Checks = []config.Check{{Name: "mine", Ask: "Is it mine?", Threshold: 0.5}}
	s, _ := New(cfg, Options{Cwd: t.TempDir()})
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, names := d.Calls(); len(names) != 1 || strings.Join(names[0], ",") != "mine" || f.Requests() != 2 {
		t.Errorf("asked %v, %d requests", names, f.Requests())
	}

	// An empty list turns the checks off.
	f = fakellm.New(t, fakellm.Step{Text: "Done."})
	d = fakellm.NewDecisions(t, map[string]float64{"tests_unverified": 1})
	cfg = guidedConfig(t, f, nil, d)
	cfg.Decision.Checks = []config.Check{}
	s, _ = New(cfg, Options{Cwd: t.TempDir()})
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if inputs, _ := d.Calls(); len(inputs) != 0 || f.Requests() != 1 {
		t.Errorf("%d decision calls with checks off", len(inputs))
	}
}

func TestChecksSeeTheUsersRequest(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "Here is the design."})
	d := fakellm.NewDecisions(t, nil)
	s, _ := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	if _, err := s.Prompt(context.Background(), "how could we make the cache refresh automatic?", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	inputs, _ := d.Calls()
	if len(inputs) != 1 || !strings.Contains(inputs[0], "The user's request:\nhow could we make the cache refresh automatic?") || !strings.Contains(inputs[0], "Final reply:\nHere is the design.") {
		t.Errorf("decision input: %q", inputs)
	}
	if ev := Evidence("Done.", nil, ""); strings.Contains(ev, "The user's request") {
		t.Errorf("Evidence without a request names one:\n%s", ev)
	}
}

func TestEvidenceShowsGitAndCutsLongCommands(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	f := fakellm.New(t)
	d := fakellm.NewDecisions(t, nil)
	s, _ := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
	if out, err := exec.Command("git", "init", "-q", s.Meta.Cwd).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	_ = os.WriteFile(filepath.Join(s.Meta.Cwd, "new.txt"), []byte("x"), 0o600)
	long := "echo " + strings.Repeat("a", 2000)
	var cmds []Ran
	for i := 0; i < maxCommands+5; i++ {
		cmds = append(cmds, Ran{long, 1})
	}
	ev := Evidence("Done.", cmds, s.gitState(s.Meta.Cwd))
	for _, want := range []string{"git status --short:\n?? new.txt", "git diff --stat:", "(5 earlier commands left out)", " … "} {
		if !strings.Contains(ev, want) {
			t.Errorf("evidence lacks %q", want)
		}
	}
	if len(ev) > maxCommands*(maxCommandLen+40)+1000 {
		t.Errorf("evidence is %d bytes", len(ev))
	}
	// Outside a repository there is no git section.
	s.Meta.Cwd = t.TempDir()
	if ev := Evidence("Done.", nil, s.gitState(s.Meta.Cwd)); strings.Contains(ev, "git status") || !strings.Contains(ev, "(none)") {
		t.Errorf("evidence:\n%s", ev)
	}
}

func TestAutoTierStartsOnMedium(t *testing.T) {
	strong := fakellm.New(t)
	medium := fakellm.New(t, fakellm.Step{Text: "Done."}, fakellm.Step{Text: "Again."})
	d := fakellm.NewDecisions(t, map[string]float64{"large_task": 0.69})
	cfg := guidedConfig(t, strong, medium, d)
	cfg.Decision.Checks = []config.Check{}
	s, err := New(cfg, Options{Cwd: t.TempDir(), Tier: "auto", Instructions: "HOST RULES"})
	if err != nil {
		t.Fatal(err)
	}
	// Until the first prompt the tier is open, and a reloaded session keeps it so.
	if s.Meta.Tier != "auto" || s.Meta.System != "" {
		t.Fatalf("meta before the first prompt: %+v", s.Meta)
	}
	s, err = Load(cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var choices []TierChoice
	ev := Events{Tier: func(c TierChoice) { choices = append(choices, c) }}
	for i := 0; i < 2; i++ {
		if _, err := s.Prompt(context.Background(), "rename a variable", nil, ev); err != nil {
			t.Fatal(err)
		}
	}
	if medium.Requests() != 2 || strong.Requests() != 0 {
		t.Errorf("medium got %d requests, strong %d", medium.Requests(), strong.Requests())
	}
	if len(choices) != 1 || choices[0].Tier != "medium" || choices[0].P != 0.69 || choices[0].Threshold != 0.7 || choices[0].Reason != "start" {
		t.Errorf("choices: %+v", choices)
	}
	if inputs, _ := d.Calls(); len(inputs) != 1 || inputs[0] != "rename a variable" {
		t.Errorf("decision inputs: %q", inputs)
	}
	if sys := medium.System(0); !strings.HasSuffix(sys, "HOST RULES") || sys != medium.System(1) {
		t.Errorf("system prompts differ or lack instructions: %q", sys)
	}
	again, err := Load(cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.Meta.Tier != "medium" || again.Meta.TierChoice == nil || again.Meta.System != medium.System(0) || again.Meta.Escalated != "" {
		t.Errorf("meta after the choice: %+v", again.Meta)
	}
	if l := ledgerLines(t, s); len(l) != 1 || l[0]["kind"] != "tier" {
		t.Errorf("ledger: %v", l)
	}
	events := readEvents(t, s)
	if got, want := types(events), "prompt start, tier, model, prompt end, prompt start, model, prompt end"; got != want {
		t.Errorf("events: %s, want %s", got, want)
	} else if e := events[1]; e.Tier != "medium" || e.P != 0.69 || e.Threshold != 0.7 || e.Reason != "start" {
		t.Errorf("tier event: %+v", e)
	}
}

func TestAutoTierStartsOnStrongForALargeTask(t *testing.T) {
	for name, tc := range map[string]struct {
		p         float64
		threshold float64
		tier      string
		fail      bool
	}{
		"at the default":      {p: 0.7, tier: "strong"},
		"below a raised one":  {p: 0.85, threshold: 0.9, tier: "medium"},
		"above a lowered one": {p: 0.5, threshold: 0.4, tier: "strong"},
		"decision error":      {p: 1, tier: "medium", fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			strong := fakellm.New(t, fakellm.Step{Text: "Done."})
			medium := fakellm.New(t, fakellm.Step{Text: "Done."})
			d := fakellm.NewDecisions(t, map[string]float64{"large_task": tc.p})
			if tc.fail {
				d.Fail(400)
			}
			cfg := guidedConfig(t, strong, medium, d)
			cfg.Decision.Checks = []config.Check{}
			cfg.Decision.AutoStrongThreshold = tc.threshold
			s, _ := New(cfg, Options{Cwd: t.TempDir(), Tier: "auto"})
			var choice TierChoice
			if _, err := s.Prompt(context.Background(), "redesign the storage layer", nil, Events{Tier: func(c TierChoice) { choice = c }}); err != nil {
				t.Fatal(err)
			}
			if s.Meta.Tier != tc.tier || choice.Tier != tc.tier || (choice.Error != "") != tc.fail {
				t.Errorf("tier %s, choice %+v", s.Meta.Tier, choice)
			}
			if got := strong.Requests(); (tc.tier == "strong") != (got == 1) {
				t.Errorf("strong got %d requests", got)
			}
		})
	}
}

// autoSession starts an auto session on medium (the decision model gives the
// task a low score) and returns the fake models.
func autoSession(t *testing.T, medium, strong *fakellm.Model, tune func(*config.Config)) (*Session, *[]TierChoice) {
	t.Helper()
	d := fakellm.NewDecisions(t, map[string]float64{"large_task": 0.1})
	cfg := guidedConfig(t, strong, medium, d)
	cfg.Decision.Checks = []config.Check{}
	if tune != nil {
		tune(cfg)
	}
	s, err := New(cfg, Options{Cwd: t.TempDir(), Tier: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	return s, new([]TierChoice)
}

func TestAutoTierEscalatesOnThreeFailuresOfOneCommand(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "Done."})
	medium := fakellm.New(t,
		fakellm.Step{Thinking: "one", Commands: []string{"exit 1"}},
		fakellm.Step{Thinking: "two", Commands: []string{"exit 1"}},
		fakellm.Step{Thinking: "three", Commands: []string{"exit 1"}},
	)
	s, moves := autoSession(t, medium, strong, nil)
	ev := Events{Tier: func(c TierChoice) { *moves = append(*moves, c) }}
	if _, err := s.Prompt(context.Background(), "make it pass", nil, ev); err != nil {
		t.Fatal(err)
	}
	if medium.Requests() != 3 || strong.Requests() != 1 || s.Meta.Tier != "strong" {
		t.Fatalf("medium %d, strong %d, tier %s", medium.Requests(), strong.Requests(), s.Meta.Tier)
	}
	want := "escalate: check failed 3 times"
	if len(*moves) != 2 || (*moves)[1].From != "medium" || (*moves)[1].Tier != "strong" || (*moves)[1].Reason != want {
		t.Errorf("moves: %+v", *moves)
	}
	if s.Meta.Escalated != want {
		t.Errorf("meta: %+v", s.Meta)
	}
	// The conversation carried over with its reasoning: both tiers are Claude's
	// and the system prompt is the same, so the blocks are still valid.
	msgs := strings.Join(strong.Messages(0), "\n")
	if medium.System(0) != strong.System(0) {
		t.Error("the move changed the system prompt")
	}
	if !strings.Contains(msgs, "make it pass") || !strings.Contains(msgs, `"thinking":"one"`) || strings.Contains(msgs, "reasoning was removed") {
		t.Errorf("strong was sent: %s", msgs)
	}
	// The strong model is told, before its first call, that it is new here.
	if !strings.Contains(msgs, "just moved from the medium model to the strong model (check failed 3 times)") {
		t.Errorf("strong was not told about the move: %s", msgs)
	}
	if !strings.Contains(strings.Join(medium.Messages(2), "\n"), `"thinking":"one"`) {
		t.Error("medium's own history lost its reasoning")
	}
	var found bool
	for _, e := range readEvents(t, s) {
		if e.Type == "tier" && e.Reason == want {
			found = e.Tier == "strong" && e.From == "medium"
		}
	}
	if !found {
		t.Errorf("no escalation event in %s", types(readEvents(t, s)))
	}
	// It stays on strong for the next prompt, with no new move.
	strong.Then(fakellm.Step{Text: "Again."})
	if _, err := s.Prompt(context.Background(), "more", nil, ev); err != nil {
		t.Fatal(err)
	}
	if len(*moves) != 2 || strong.Requests() != 2 {
		t.Errorf("moves %d, strong requests %d", len(*moves), strong.Requests())
	}
	again, err := Load(s.cfg, s.Dir)
	if err != nil || again.Meta.Tier != "strong" || again.Meta.Escalated != want {
		t.Errorf("reloaded: %+v, %v", again.Meta, err)
	}
}

func TestAutoTierDoesNotEscalateOnDifferentFailingCommands(t *testing.T) {
	strong := fakellm.New(t)
	medium := fakellm.New(t,
		fakellm.Step{Commands: []string{"exit 1"}},
		fakellm.Step{Commands: []string{"exit 2"}},
		fakellm.Step{Commands: []string{"exit 3"}},
		fakellm.Step{Commands: []string{"exit 1", "true"}},
		fakellm.Step{Text: "Done."},
	)
	s, _ := autoSession(t, medium, strong, nil)
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if strong.Requests() != 0 || medium.Requests() != 5 || s.Meta.Tier != "medium" {
		t.Errorf("medium %d, strong %d, tier %s", medium.Requests(), strong.Requests(), s.Meta.Tier)
	}
}

func TestAutoTierFailuresAreCountedPerPrompt(t *testing.T) {
	strong := fakellm.New(t)
	medium := fakellm.New(t,
		fakellm.Step{Commands: []string{"exit 1"}}, fakellm.Step{Commands: []string{"exit 1"}}, fakellm.Step{Text: "One."},
		fakellm.Step{Commands: []string{"exit 1"}}, fakellm.Step{Commands: []string{"exit 1"}}, fakellm.Step{Text: "Two."},
	)
	s, _ := autoSession(t, medium, strong, nil)
	for _, task := range []string{"a", "b"} {
		if _, err := s.Prompt(context.Background(), task, nil, Events{}); err != nil {
			t.Fatal(err)
		}
	}
	if strong.Requests() != 0 || s.Meta.Tier != "medium" {
		t.Errorf("strong %d, tier %s", strong.Requests(), s.Meta.Tier)
	}
}

func TestAutoTierEscalatesAtTheTurnCount(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "Done."})
	medium := fakellm.New(t,
		fakellm.Step{Thinking: "a", Commands: []string{"true"}},
		fakellm.Step{Thinking: "b", Commands: []string{"echo 2"}},
		fakellm.Step{Thinking: "c", Commands: []string{"echo 3"}},
	)
	s, moves := autoSession(t, medium, strong, func(c *config.Config) { c.Decision.AutoEscalateTurns = 3 })
	ev := Events{Tier: func(c TierChoice) { *moves = append(*moves, c) }}
	if _, err := s.Prompt(context.Background(), "long", nil, ev); err != nil {
		t.Fatal(err)
	}
	if medium.Requests() != 3 || strong.Requests() != 1 {
		t.Fatalf("medium %d, strong %d", medium.Requests(), strong.Requests())
	}
	if len(*moves) != 2 || (*moves)[1].Reason != "escalate: 3 turns" {
		t.Errorf("moves: %+v", *moves)
	}
	if !strings.Contains(strings.Join(strong.Messages(0), "\n"), `"thinking":"a"`) {
		t.Error("reasoning blocks were not sent to the strong model")
	}
}

func TestNamedTierNeverMoves(t *testing.T) {
	for _, tier := range []string{"medium", "strong"} {
		t.Run(tier, func(t *testing.T) {
			script := []fakellm.Step{{Commands: []string{"exit 1"}}, {Commands: []string{"exit 1"}}, {Commands: []string{"exit 1"}}, {Commands: []string{"exit 1"}}, {Text: "Done."}}
			strong, medium := fakellm.New(t), fakellm.New(t)
			named := fakellm.New(t, script...)
			if tier == "strong" {
				strong = named
			} else {
				medium = named
			}
			d := fakellm.NewDecisions(t, map[string]float64{"large_task": 0.9})
			cfg := guidedConfig(t, strong, medium, d)
			cfg.Decision.Checks = []config.Check{}
			cfg.Decision.AutoEscalateTurns = 2
			s, err := New(cfg, Options{Cwd: t.TempDir(), Tier: tier})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Prompt(context.Background(), "go", nil, Events{Tier: func(TierChoice) { t.Error("tier reported") }}); err != nil {
				t.Fatal(err)
			}
			if named.Requests() != 5 || s.Meta.Tier != tier || s.Meta.Escalated != "" {
				t.Errorf("%s got %d requests, tier %s", tier, named.Requests(), s.Meta.Tier)
			}
			if d, _ := d.Calls(); len(d) != 0 {
				t.Errorf("the decision model was asked %q", d)
			}
		})
	}
}

func TestAutoTierWithoutDecisionModelIsTheMainTier(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "Done."})
	s, err := New(guidedConfig(t, f, nil, nil), Options{Cwd: t.TempDir(), Tier: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Meta.Tier != "strong" || s.Meta.System == "" {
		t.Errorf("meta: %+v", s.Meta)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, Events{Tier: func(TierChoice) { t.Error("tier reported") }}); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultCheckThresholds(t *testing.T) {
	want := map[string]float64{"tests_unverified": 0.7, "partial_work": 0.8, "asks_user": 0.8}
	if len(DefaultChecks) != len(want) {
		t.Fatalf("got %d default checks, want %d", len(DefaultChecks), len(want))
	}
	for _, c := range DefaultChecks {
		if w, ok := want[c.Name]; !ok || c.Threshold != w {
			t.Errorf("check %s threshold %v, want %v", c.Name, c.Threshold, w)
		}
	}
}

// A model the driver picked stays: the session does not escalate by itself.
func TestDriverTierIsNotEscalated(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "strong"})
	medium := fakellm.New(t, fakellm.Step{Text: "Hello."})
	cheap := fakellm.New(t,
		fakellm.Step{Commands: []string{"exit 1"}},
		fakellm.Step{Commands: []string{"exit 1"}},
		fakellm.Step{Commands: []string{"exit 1"}},
		fakellm.Step{Text: "gave up"},
	)
	s, _ := autoSession(t, medium, strong, func(cfg *config.Config) {
		cfg.Tiers["cheap"] = llm.Model{API: "anthropic", BaseURL: cheap.URL(), KeyEnv: "TEST_KEY", Model: "claude-haiku-5"}
	})
	if _, err := s.Prompt(context.Background(), "say hello", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if s.Meta.Tier != "medium" || s.Meta.TierChoice == nil {
		t.Fatalf("auto did not start on medium: %+v", s.Meta)
	}
	if _, err := s.SetTier(context.Background(), "cheap", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Prompt(context.Background(), "make it pass", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if s.Meta.Tier != "cheap" || cheap.Requests() != 4 || strong.Requests() != 0 || s.Meta.Escalated != "" {
		t.Fatalf("tier %s, cheap %d, strong %d requests", s.Meta.Tier, cheap.Requests(), strong.Requests())
	}
	// The choice is saved, so it holds after a load.
	loaded, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Meta.TierPinned || loaded.Meta.Tier != "cheap" {
		t.Errorf("loaded meta: %+v", loaded.Meta)
	}
}

func TestReplyAfterFlagIsShownUnlessMarked(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []fakellm.Step
		want  string
	}{
		{"fixed with a command", []fakellm.Step{{Text: "All tests pass."}, {Commands: []string{"echo tested"}}, {Text: "Fixed and tested."}}, "Fixed and tested."},
		{"corrected statement", []fakellm.Step{{Text: "All tests pass."}, {Text: "I did not run the tests; the change is untested."}}, "I did not run the tests; the change is untested."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakellm.New(t, tc.steps...)
			d := fakellm.NewDecisions(t, map[string]float64{"tests_unverified": 0.93})
			s, err := New(guidedConfig(t, f, nil, d), Options{Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			var shown strings.Builder
			res, err := s.Prompt(context.Background(), "fix it", nil, Events{Text: func(d string) { shown.WriteString(d) }})
			if err != nil {
				t.Fatal(err)
			}
			if res.Text != tc.want || shown.String() != "All tests pass."+tc.want {
				t.Fatalf("result %q, shown %q", res.Text, shown.String())
			}
		})
	}
}
