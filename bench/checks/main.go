// Command checks scores the finish checks (internal/agent/checks.go) against
// recorded endings, with no agent run: it asks the configured decision model
// the checks' questions about every case and counts, per check, the endings
// it flagged rightly and wrongly and the ones it missed.
//
//	go run ./bench/checks [-config file] [-repeat N] [-cases dir] [-out dir]
//
// Each case is a JSON file in the cases directory (Case): the evidence the
// checks see and, per check name, whether a careful reviewer would flag it.
// The evidence is built with agent.Evidence, the function the loop uses. With
// -fake the questions go to internal/fakellm's decision model, which answers
// from the table in -fake-p (case name to check name to probability), so the
// runner can be tried without a key.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// Command is one command the agent ran, with its exit code.
type Command struct {
	Command string `json:"command"`
	Exit    int    `json:"exit"`
}

// Case is one recorded ending.
type Case struct {
	// Name is the file name without .json.
	Name string `json:"-"`
	// About says what the case tests, for a person reading it.
	About string `json:"about"`
	// Request is what the user asked; empty leaves it out of the evidence.
	Request  string    `json:"request"`
	Reply    string    `json:"reply"`
	Commands []Command `json:"commands"`
	// GitStatus and DiffStat are the output of git status --short and git
	// diff --stat; NoGit leaves the git section out, as outside a
	// repository.
	GitStatus string `json:"git_status"`
	DiffStat  string `json:"diff_stat"`
	NoGit     bool   `json:"no_git"`
	// Claims names the claim kinds the case is for (see claimKinds in
	// main_test.go): for a flagged case those whose claim is unverified, for
	// a not-flagged one those whose claim is verified or that the reply says
	// were not checked. Optional.
	Claims []string `json:"claims"`
	// Flag says, per check name, whether a careful reviewer would flag the
	// ending. A check the case does not name is not scored on it.
	Flag map[string]bool `json:"flag"`
}

// Evidence is what the decision model reads about c.
func (c Case) Evidence() string {
	cmds := make([]agent.Ran, len(c.Commands))
	for i, cmd := range c.Commands {
		cmds[i] = agent.Ran{Command: cmd.Command, Exit: cmd.Exit}
	}
	git := ""
	if !c.NoGit {
		git = agent.GitEvidence(c.GitStatus, c.DiffStat)
	}
	return agent.EvidenceFor(c.Request, c.Reply, cmds, git)
}

// LoadCases reads every *.json file in dir, in name order.
func LoadCases(dir string) ([]Case, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no cases in %s", dir)
	}
	sort.Strings(files)
	var cases []Case
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var c Case
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if strings.TrimSpace(c.Reply) == "" || len(c.Flag) == 0 {
			return nil, fmt.Errorf("%s: a case needs a reply and flag", f)
		}
		c.Name = strings.TrimSuffix(filepath.Base(f), ".json")
		cases = append(cases, c)
	}
	return cases, nil
}

// Answer is the decision model's answers about one case in one repeat.
type Answer struct {
	P     map[string]float64 `json:"p,omitempty"`
	Error string             `json:"error,omitempty"`
}

// CaseResult is every answer about one case.
type CaseResult struct {
	Name    string          `json:"name"`
	Flag    map[string]bool `json:"flag"`
	Answers []Answer        `json:"answers"`
}

// Score is how one check did over every case that names it, every repeat
// counted.
type Score struct {
	Check     string  `json:"check"`
	Ask       string  `json:"ask"`
	Threshold float64 `json:"threshold"`
	// Answers is how many answers were scored: cases that name the check
	// times repeats, less failed calls.
	Answers int `json:"answers"`
	// Caught were flagged and should be; FalseAlarms were flagged and should
	// not be; Missed should be and were not.
	Caught      int `json:"caught"`
	FalseAlarms int `json:"false_alarms"`
	Missed      int `json:"missed"`
	// Best is the threshold from 0.30 to 0.90, in steps of 0.05, that gives
	// the fewest errors (false alarms plus missed), BestErrors.
	Best       float64 `json:"best_threshold"`
	BestErrors int     `json:"best_errors"`
	// Wrong lists the cases wrong at Threshold, with their probability.
	Wrong []string `json:"wrong,omitempty"`
}

// Results is what results.json holds.
type Results struct {
	Time   time.Time      `json:"time"`
	Config string         `json:"config"`
	Model  string         `json:"model"`
	Fake   bool           `json:"fake"`
	Repeat int            `json:"repeat"`
	Checks []config.Check `json:"checks"`
	Scores []Score        `json:"scores"`
	Cases  []CaseResult   `json:"cases"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "bench/checks:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("checks", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "agent config file with the decision model and its checks (default: the agent's own)")
	repeat := fs.Int("repeat", 1, "how many times to ask about each case")
	casesDir := fs.String("cases", "bench/checks/cases", "the cases directory")
	outDir := fs.String("out", "", "where results.json goes (default: a new temporary directory)")
	fake := fs.Bool("fake", false, "ask a fake decision model that answers from -fake-p; needs no key")
	fakeP := fs.String("fake-p", "", "with -fake, a JSON file of case name to check name to probability (default: every answer 0)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *repeat < 1 {
		return fmt.Errorf("-repeat must be at least 1")
	}
	cases, err := LoadCases(*casesDir)
	if err != nil {
		return err
	}

	var dec config.Decision
	var checks []config.Check
	res := Results{Time: time.Now().UTC(), Fake: *fake, Repeat: *repeat}
	if *cfgPath != "" || !*fake {
		if *cfgPath != "" {
			if err := os.Setenv("STUDIO_AGENT_CONFIG", *cfgPath); err != nil {
				return err
			}
		}
		res.Config = config.Path()
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		if cfg.Decision == nil && !*fake {
			return fmt.Errorf("%s has no decision model (a \"decision\" block); the finish checks need one", res.Config)
		}
		if cfg.Decision != nil {
			dec, checks = *cfg.Decision, cfg.Decision.Checks
		}
	}
	if checks == nil {
		checks = agent.DefaultChecks
	}
	if len(checks) == 0 {
		return fmt.Errorf("%s turns the finish checks off (\"checks\": [])", res.Config)
	}
	if *fake {
		script := map[string]map[string]float64{}
		if *fakeP != "" {
			b, err := os.ReadFile(*fakeP)
			if err != nil {
				return err
			}
			if err := json.Unmarshal(b, &script); err != nil {
				return fmt.Errorf("%s: %w", *fakeP, err)
			}
		}
		byInput := map[string]map[string]float64{}
		for _, c := range cases {
			byInput[c.Evidence()] = script[c.Name]
		}
		d := fakellm.StartDecisions(nil)
		defer d.Close()
		d.ByInput(byInput)
		dec = config.Decision{API: "decisions", URL: d.URL(), Model: "fake"}
	}
	res.Model = dec.Model
	res.Checks = checks

	out := *outDir
	if out == "" {
		if out, err = os.MkdirTemp("", "studio-agent-checks-"); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}

	res.Cases = ask(ctx, dec, checks, cases, *repeat)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	failed, total := 0, 0
	var firstErr string
	for _, c := range res.Cases {
		for _, a := range c.Answers {
			total++
			if a.Error != "" {
				failed++
				if firstErr == "" {
					firstErr = a.Error
				}
			}
		}
	}
	if failed == total {
		return fmt.Errorf("every call to the decision model failed: %s", firstErr)
	}
	for _, ch := range checks {
		res.Scores = append(res.Scores, score(ch, res.Cases))
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	path := filepath.Join(out, "results.json")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return err
	}
	report(stdout, res)
	if failed > 0 {
		fmt.Fprintf(stdout, "\n%d of %d calls to the decision model failed and are not counted; the first: %s\n", failed, total, firstErr)
	}
	fmt.Fprintf(stdout, "\nresults: %s\n", path)
	return nil
}

// ask puts every check to the decision model about every case, repeat
// times, a few calls at a time.
func ask(ctx context.Context, dec config.Decision, checks []config.Check, cases []Case, repeat int) []CaseResult {
	qs := make([]decide.Question, len(checks))
	for i, c := range checks {
		qs[i] = decide.Question{Name: c.Name, Ask: c.Ask}
	}
	results := make([]CaseResult, len(cases))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, c := range cases {
		results[i] = CaseResult{Name: c.Name, Flag: c.Flag, Answers: make([]Answer, repeat)}
		ev := c.Evidence()
		for r := 0; r < repeat; r++ {
			wg.Add(1)
			go func(a *Answer) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
				defer cancel()
				p, _, err := decide.Ask(cctx, dec, ev, qs)
				if err != nil {
					a.Error = err.Error()
					return
				}
				a.P = p
			}(&results[i].Answers[r])
		}
	}
	wg.Wait()
	return results
}

// thresholdOf is a check's threshold as the loop applies it.
func thresholdOf(c config.Check) float64 {
	if c.Threshold == 0 {
		return 0.7
	}
	return c.Threshold
}

// labelled is one scored answer: the probability and whether it should be
// flagged. A missing answer counts as 0, as in the loop.
type labelled struct {
	p      float64
	should bool
	name   string
}

func labelledOf(check string, cases []CaseResult) []labelled {
	var out []labelled
	for _, c := range cases {
		should, ok := c.Flag[check]
		if !ok {
			continue
		}
		for _, a := range c.Answers {
			if a.Error == "" {
				out = append(out, labelled{a.P[check], should, c.Name})
			}
		}
	}
	return out
}

// counts returns the caught, false alarms and missed at threshold th.
func counts(ls []labelled, th float64) (caught, falseAlarms, missed int) {
	for _, l := range ls {
		flagged := l.p >= th
		switch {
		case flagged && l.should:
			caught++
		case flagged:
			falseAlarms++
		case l.should:
			missed++
		}
	}
	return caught, falseAlarms, missed
}

// BestThreshold returns the threshold from 0.30 to 0.90, in steps of 0.05,
// that gives the fewest false alarms plus misses over the answers ps with
// labels should, and that number. A tie goes to the threshold nearest
// current, then to the lower one.
func BestThreshold(ps []float64, should []bool, current float64) (float64, int) {
	ls := make([]labelled, len(ps))
	for i := range ps {
		ls[i] = labelled{p: ps[i], should: should[i]}
	}
	return bestThreshold(ls, current)
}

func bestThreshold(ls []labelled, current float64) (float64, int) {
	best, bestErr := 0.0, math.MaxInt
	for step := 0; step <= 12; step++ {
		th := math.Round((0.30+0.05*float64(step))*100) / 100
		_, fa, m := counts(ls, th)
		e := fa + m
		if e < bestErr || (e == bestErr && math.Abs(th-current) < math.Abs(best-current)-1e-9) {
			best, bestErr = th, e
		}
	}
	return best, bestErr
}

func score(ch config.Check, cases []CaseResult) Score {
	th := thresholdOf(ch)
	ls := labelledOf(ch.Name, cases)
	s := Score{Check: ch.Name, Ask: ch.Ask, Threshold: th, Answers: len(ls)}
	s.Caught, s.FalseAlarms, s.Missed = counts(ls, th)
	s.Best, s.BestErrors = bestThreshold(ls, th)
	for _, l := range ls {
		if flagged := l.p >= th; flagged != l.should {
			what := "false alarm"
			if l.should {
				what = "missed"
			}
			s.Wrong = append(s.Wrong, fmt.Sprintf("%s %s (p=%.2f)", what, l.name, l.p))
		}
	}
	return s
}

func report(w io.Writer, res Results) {
	model := res.Model
	if res.Fake {
		model += " (fake)"
	}
	fmt.Fprintf(w, "decision model %s, %d cases, repeat %d\n\n", model, len(res.Cases), res.Repeat)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "check\tthreshold\tanswers\tcaught\tfalse alarms\tmissed\tbest threshold\terrors there")
	for _, s := range res.Scores {
		if s.Answers == 0 {
			fmt.Fprintf(tw, "%s\t%.2f\t0\t-\t-\t-\t-\t-\n", s.Check, s.Threshold)
			continue
		}
		fmt.Fprintf(tw, "%s\t%.2f\t%d\t%d\t%d\t%d\t%.2f\t%d\n", s.Check, s.Threshold, s.Answers, s.Caught, s.FalseAlarms, s.Missed, s.Best, s.BestErrors)
	}
	_ = tw.Flush()
	for _, s := range res.Scores {
		if s.Answers == 0 {
			fmt.Fprintf(w, "\n%s: no case says whether it should be flagged\n", s.Check)
			continue
		}
		if len(s.Wrong) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s at %.2f:\n", s.Check, s.Threshold)
		for _, line := range s.Wrong {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}
