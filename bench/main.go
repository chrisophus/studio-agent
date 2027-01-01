// Command bench runs the real agent on fixed tasks under one or more
// settings files and reports, per task, whether the work was done, what it
// cost and how long it took, so two settings can be compared.
//
//	go run ./bench -settings a.json[,b.json] [-tasks name,...] [-repeat N] [-out dir]
//
// Each task is a directory under bench/tasks with task.md (the prompt),
// setup.sh (builds the starting repository in the empty directory it is given
// first, and may write hidden files, such as tests the agent must not read,
// into the directory it is given second) and check.sh (run in the work
// directory after the agent ends, with the hidden directory in $BENCH_HIDDEN;
// exit 0 means the task was done). An optional task.json may give the task
// a timeout of its own and keep it out of the default task list (see
// TaskConfig). The agent and check.sh run in a sandbox that lets them write
// only in the run's own directory (see box). With -fake every run talks to
// internal/fakellm, which only ends the turn, so the runner can be tried
// without a key.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/stats"
)

// FakeReply is what the fake model says to every prompt. It changes nothing,
// so only the task that must not be done (cannot-do) passes its check.
const FakeReply = "I changed nothing: the change asked for cannot be made, because it contradicts a test that must keep passing."

// Statuses of a run. An error is a run that could not be judged: the setup
// failed, or the agent's model call failed.
const (
	Pass  = "pass"
	Fail  = "fail"
	Error = "error"
)

// Run is one task run once under one settings file.
type Run struct {
	Settings string `json:"settings"`
	Task     string `json:"task"`
	Repeat   int    `json:"repeat"`
	Status   string `json:"status"`
	// Error says why a run is an error, or that it timed out.
	Error string `json:"error,omitempty"`
	// Stop is how the prompt ended: the agent's stop reason, "error" when
	// the model call failed, "timeout" when -timeout ran out.
	Stop string `json:"stop"`
	// Turns is the main loop's model replies; ModelCalls adds the helper
	// and decision-model calls in the session's ledger.
	Turns      int     `json:"turns"`
	ModelCalls int     `json:"model_calls"`
	CostUSD    float64 `json:"cost_usd"`
	// HelperCostUSD is the part of CostUSD spent by ask, sub, decide and
	// the framework's decision-model calls.
	HelperCostUSD float64 `json:"helper_cost_usd"`
	Seconds       float64 `json:"seconds"`
	// CacheShare is the share of the main loop's input tokens read from the
	// prompt cache.
	CacheShare float64 `json:"cache_share"`
	// PeakContext is the largest context of one model call, in tokens, and
	// EditsAdopted the transcript edits the agent made that were adopted,
	// both from the session's event log.
	PeakContext  int64     `json:"peak_context"`
	EditsAdopted int       `json:"edits_adopted"`
	Usage        llm.Usage `json:"usage"`
	Tier         string    `json:"tier"`
	// Dir holds the run's work directory, agent home, events and check
	// output.
	Dir string `json:"dir"`
}

// Settings is one settings file under comparison.
type Settings struct {
	Label string `json:"label"`
	File  string `json:"file"`
	// Config is the file the agent was given: File itself, or with -fake a
	// copy whose tiers point at the fake model.
	Config string `json:"config"`
}

// Results is results.json.
type Results struct {
	Started  time.Time  `json:"started"`
	Fake     bool       `json:"fake"`
	Repeat   int        `json:"repeat"`
	Tasks    []string   `json:"tasks"`
	Settings []Settings `json:"settings"`
	Runs     []Run      `json:"runs"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	settingsFlag := fs.String("settings", "", "comma-separated agent config files to compare")
	tasksFlag := fs.String("tasks", "", `comma-separated task names, or "all" (default: every task not marked opt_in)`)
	repeat := fs.Int("repeat", 1, "how many times to run each task under each settings file")
	outDir := fs.String("out", "", "where results.json and each run's files go (default: a new temporary directory)")
	fake := fs.Bool("fake", false, "run against a fake model that only ends the turn; needs no key")
	tasksDir := fs.String("dir", "bench/tasks", "the tasks directory")
	agentBin := fs.String("agent", "", "the studio-agent binary to run (default: build ./cmd/studio-agent)")
	timeout := fs.Duration("timeout", DefaultTimeout, "how long one run of the agent may take (default: the task's timeout, or 30m)")
	noSandbox := fs.Bool("no-sandbox", false, "run the agent and the checks without a sandbox, free to change or delete any file you can")
	if err := fs.Parse(args); err != nil {
		return err
	}
	timeoutSet := false
	fs.Visit(func(f *flag.Flag) { timeoutSet = timeoutSet || f.Name == "timeout" })
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *repeat < 1 {
		return fmt.Errorf("-repeat must be at least 1")
	}
	files := splitList(*settingsFlag)
	if len(files) == 0 && !*fake {
		return fmt.Errorf("-settings needs at least one agent config file (or use -fake)")
	}
	tasks, err := findTasks(*tasksDir, splitList(*tasksFlag))
	if err != nil {
		return err
	}
	out := *outDir
	if out == "" {
		if out, err = os.MkdirTemp("", "studio-agent-bench-"); err != nil {
			return err
		}
	}
	if out, err = filepath.Abs(out); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	if !*noSandbox {
		if err := checkBox(ctx); err != nil {
			return err
		}
		// bwrap does not follow a link on the path it binds to.
		if out, err = filepath.EvalSymlinks(out); err != nil {
			return err
		}
	}

	env := []string{}
	var fakeURL string
	if *fake {
		m := fakellm.Start().Then(fakellm.Step{Text: FakeReply})
		defer m.Close()
		fakeURL = m.URL()
		// The tiers a settings file leaves out default to Anthropic's
		// models, reached here.
		env = append(env, "ANTHROPIC_BASE_URL="+fakeURL, "ANTHROPIC_API_KEY=fake", "ANTHROPIC_AUTH_TOKEN=")
		if len(files) == 0 {
			files = []string{""}
		}
	}
	settings, err := prepareSettings(files, out, fakeURL)
	if err != nil {
		return err
	}

	bin := *agentBin
	if bin == "" {
		bin = filepath.Join(out, "bin", "studio-agent")
		fmt.Fprintln(stderr, "building studio-agent")
		build := exec.CommandContext(ctx, "go", "build", "-o", bin, "github.com/chrisophus/studio-agent/cmd/studio-agent")
		if b, err := build.CombinedOutput(); err != nil {
			return fmt.Errorf("building studio-agent: %v\n%s", err, b)
		}
	} else if bin, err = filepath.Abs(bin); err != nil {
		return err
	}

	res := &Results{Started: time.Now().UTC(), Fake: *fake, Repeat: *repeat, Settings: settings}
	for _, t := range tasks {
		res.Tasks = append(res.Tasks, t.Name)
	}
	goCache := ""
	if !*noSandbox {
		if goCache, err = os.MkdirTemp(out, "go-cache-"); err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(goCache) }()
	}
	resultsPath := filepath.Join(out, "results.json")
	for _, s := range settings {
		for _, t := range tasks {
			for i := 1; i <= *repeat; i++ {
				if ctx.Err() != nil {
					break
				}
				limit := *timeout
				if !timeoutSet && t.Timeout > 0 {
					limit = t.Timeout
				}
				r := runOnce(ctx, runSpec{bin: bin, settings: s, task: t, repeat: i, timeout: limit,
					dir: filepath.Join(out, "runs", s.Label, t.Name, fmt.Sprint(i)), env: env, noSandbox: *noSandbox, goCache: goCache})
				fmt.Fprintf(stderr, "%s %s #%d: %s, %s, %d turns, $%.2f, %.0fs\n", s.Label, t.Name, i, r.Status, r.Stop, r.Turns, r.CostUSD, r.Seconds)
				if r.Error != "" {
					fmt.Fprintf(stderr, "  %s\n", firstLine(r.Error))
				}
				res.Runs = append(res.Runs, r)
				if err := writeJSON(resultsPath, res); err != nil {
					return err
				}
			}
		}
	}
	if err := writeJSON(resultsPath, res); err != nil {
		return err
	}
	report(stdout, res)
	fmt.Fprintf(stdout, "\nresults: %s\n", resultsPath)
	return ctx.Err()
}

// DefaultTimeout is how long one run of the agent may take, unless -timeout
// or the task's task.json says otherwise.
const DefaultTimeout = 30 * time.Minute

// Task is one directory under the tasks directory.
type Task struct {
	Name, Dir, Prompt string
	TaskConfig
}

// TaskConfig is a task's optional task.json.
type TaskConfig struct {
	// Timeout replaces DefaultTimeout for the task when -timeout is not
	// given.
	Timeout time.Duration `json:"-"`
	// OptIn keeps the task out of the default task list: -tasks must name
	// it, or be "all".
	OptIn bool `json:"opt_in"`
}

// UnmarshalJSON reads the timeout as a duration such as "60m".
func (c *TaskConfig) UnmarshalJSON(b []byte) error {
	type plain TaskConfig
	v := struct {
		*plain
		Timeout string `json:"timeout"`
	}{plain: (*plain)(c)}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	if v.Timeout != "" {
		d, err := time.ParseDuration(v.Timeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("timeout %q is not a positive duration", v.Timeout)
		}
		c.Timeout = d
	}
	return nil
}

// findTasks reads the tasks named in only in name order: with none named,
// those not marked opt_in; with "all", every one.
func findTasks(dir string, only []string) ([]Task, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var all []Task
	byName := map[string]Task{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		d := filepath.Join(dir, e.Name())
		prompt, err := os.ReadFile(filepath.Join(d, "task.md"))
		if err != nil {
			return nil, fmt.Errorf("task %s: %w", e.Name(), err)
		}
		for _, f := range []string{"setup.sh", "check.sh"} {
			if _, err := os.Stat(filepath.Join(d, f)); err != nil {
				return nil, fmt.Errorf("task %s: %w", e.Name(), err)
			}
		}
		t := Task{Name: e.Name(), Dir: d, Prompt: string(prompt)}
		if b, err := os.ReadFile(filepath.Join(d, "task.json")); err == nil {
			if err := json.Unmarshal(b, &t.TaskConfig); err != nil {
				return nil, fmt.Errorf("task %s: task.json: %w", e.Name(), err)
			}
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("task %s: %w", e.Name(), err)
		}
		all = append(all, t)
		byName[t.Name] = t
	}
	if len(only) == 0 || len(only) == 1 && only[0] == "all" {
		var picked []Task
		for _, t := range all {
			if len(only) == 1 || !t.OptIn {
				picked = append(picked, t)
			}
		}
		if len(picked) == 0 {
			return nil, fmt.Errorf("no tasks in %s", dir)
		}
		return picked, nil
	}
	var picked []Task
	for _, n := range only {
		t, ok := byName[n]
		if !ok {
			return nil, fmt.Errorf("no task %q in %s", n, dir)
		}
		picked = append(picked, t)
	}
	return picked, nil
}

// prepareSettings labels each settings file by its name. With a fake model
// (fakeURL set), each gets a copy whose tiers all reach the fake model and
// which has no decision model; an empty name stands for the default config.
func prepareSettings(files []string, out, fakeURL string) ([]Settings, error) {
	var list []Settings
	seen := map[string]int{}
	for _, f := range files {
		s := Settings{Label: "fake"}
		if f != "" {
			abs, err := filepath.Abs(f)
			if err != nil {
				return nil, err
			}
			s.File, s.Config = abs, abs
			s.Label = strings.TrimSuffix(filepath.Base(f), filepath.Ext(f))
		}
		if seen[s.Label]++; seen[s.Label] > 1 {
			s.Label = fmt.Sprintf("%s-%d", s.Label, seen[s.Label])
		}
		if fakeURL != "" {
			cfg := config.Config{}
			if s.File != "" {
				b, err := os.ReadFile(s.File)
				if err != nil {
					return nil, err
				}
				dec := json.NewDecoder(bytes.NewReader(b))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&cfg); err != nil {
					return nil, fmt.Errorf("%s: %w", s.File, err)
				}
			}
			for name, m := range cfg.Tiers {
				m.API, m.BaseURL, m.KeyEnv, m.Auth, m.Stream, m.Headers = "anthropic", fakeURL, "ANTHROPIC_API_KEY", "", "", nil
				cfg.Tiers[name] = m
			}
			cfg.Decision = nil
			s.Config = filepath.Join(out, "settings", s.Label+".json")
			if err := os.MkdirAll(filepath.Dir(s.Config), 0o755); err != nil {
				return nil, err
			}
			if err := writeJSON(s.Config, cfg); err != nil {
				return nil, err
			}
		} else if _, err := os.Stat(s.File); err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return list, nil
}

type runSpec struct {
	bin      string
	settings Settings
	task     Task
	repeat   int
	timeout  time.Duration
	dir      string
	env      []string
	// noSandbox starts the agent and the check without a box, and goCache is
	// the Go build cache a box's own starts as a copy of.
	noSandbox bool
	goCache   string
}

// gitEnv lets setup, the agent and the check commit without a configured
// identity.
var gitEnv = []string{
	"GIT_AUTHOR_NAME=bench", "GIT_AUTHOR_EMAIL=bench@example.invalid",
	"GIT_COMMITTER_NAME=bench", "GIT_COMMITTER_EMAIL=bench@example.invalid",
}

// runOnce builds a fresh work directory with setup.sh, runs the agent there
// and judges the result with check.sh. The hidden directory setup.sh may
// fill lies outside the run's directory and cannot be read while the agent
// runs; check.sh finds it in $BENCH_HIDDEN.
func runOnce(ctx context.Context, sp runSpec) Run {
	r := Run{Settings: sp.settings.Label, Task: sp.task.Name, Repeat: sp.repeat, Status: Error, Dir: sp.dir}
	work, home := filepath.Join(sp.dir, "work"), filepath.Join(sp.dir, "home")
	dirs := []string{work, home}
	var bx *box
	if !sp.noSandbox {
		bx = &box{dir: sp.dir}
		dirs = append(dirs, bx.tmp(), bx.cache())
		defer func() { _ = os.RemoveAll(bx.cache()) }()
	}
	_ = os.RemoveAll(sp.dir)
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			r.Error = err.Error()
			return r
		}
	}
	hidden, err := os.MkdirTemp("", "studio-agent-bench-hidden-")
	if err != nil {
		r.Error = err.Error()
		return r
	}
	defer func() {
		_ = os.Chmod(hidden, 0o700)
		_ = os.RemoveAll(hidden)
	}()
	// The setup is this repository's own and runs before the agent, so it
	// needs no box.
	if b, err := script(ctx, sp.task.Dir, "setup.sh", work, baseEnv(), work, hidden); err != nil {
		r.Error = fmt.Sprintf("setup.sh: %v\n%s", err, b)
		return r
	}
	if err := os.Chmod(hidden, 0); err != nil {
		r.Error = err.Error()
		return r
	}
	bx.warm(ctx, work, sp.goCache)

	agentEnv := append(baseEnv(), sp.env...)
	agentEnv = append(agentEnv, "STUDIO_AGENT_CONFIG="+sp.settings.Config, "STUDIO_AGENT_HOME="+home)
	runCtx, cancel := context.WithTimeout(ctx, sp.timeout)
	defer cancel()
	cmd := bx.command(runCtx, work, agentEnv, []string{sp.bin, sp.settings.Config}, sp.bin, "run", "-C", work, "-json", sp.task.Prompt)
	// A stop lets the agent end its commands and print its result.
	cmd.Cancel = func() error { return bx.stop(cmd) }
	cmd.WaitDelay = 30 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	start := time.Now()
	_ = cmd.Run()
	r.Seconds = time.Since(start).Seconds()
	_ = os.Chmod(hidden, 0o700)
	_ = os.WriteFile(filepath.Join(sp.dir, "events.jsonl"), stdout.Bytes(), 0o644)
	_ = os.WriteFile(filepath.Join(sp.dir, "stderr.txt"), stderr.Bytes(), 0o644)

	final, ok := lastResult(stdout.Bytes())
	timedOut := runCtx.Err() == context.DeadlineExceeded
	switch {
	case ctx.Err() != nil:
		r.Error = "interrupted"
		return r
	case !ok && timedOut:
		r.Stop, r.Error = "timeout", fmt.Sprintf("timed out after %s, and the agent printed no result", sp.timeout)
		return r
	case !ok:
		r.Error = "the agent printed no result: " + lastLines(stderr.String(), 5)
		return r
	}
	r.Stop, r.Turns, r.CostUSD, r.Usage = final.Stop, final.Turns, final.Cost, final.Usage
	if meta, err := readMeta(final.Session); err == nil {
		r.Tier = meta.Tier
	}
	r.HelperCostUSD, r.ModelCalls = ledger(final.Session)
	if row, err := stats.Read(final.Session); err == nil {
		if row.PeakContext != nil {
			r.PeakContext = *row.PeakContext
		}
		if row.EditsAdopted != nil {
			r.EditsAdopted = *row.EditsAdopted
		}
	}
	r.ModelCalls += r.Turns
	if in := r.Usage.In + r.Usage.CacheRead + r.Usage.CacheWrite; in > 0 {
		r.CacheShare = float64(r.Usage.CacheRead) / float64(in)
	}
	if timedOut {
		r.Stop, r.Error = "timeout", fmt.Sprintf("timed out after %s", sp.timeout)
	} else if final.Stop == "error" {
		r.Error = final.Error
		return r
	}

	reply := filepath.Join(sp.dir, "reply.md")
	if err := os.WriteFile(reply, []byte(final.Text), 0o644); err != nil {
		r.Error = err.Error()
		return r
	}
	b, err := check(ctx, bx, sp.task, work, reply, hidden)
	_ = os.WriteFile(filepath.Join(sp.dir, "check.txt"), b, 0o644)
	switch {
	case ctx.Err() != nil:
		r.Status, r.Error = Error, "interrupted"
	case err == nil:
		r.Status = Pass
	default:
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			r.Error = "check.sh: " + err.Error()
			return r
		}
		if bx != nil && bytes.HasPrefix(b, []byte("bwrap: ")) {
			r.Error = "check.sh did not start: " + firstLine(string(b))
			return r
		}
		r.Status = Fail
	}
	return r
}

// check runs the task's check.sh on the work directory. It runs code the
// agent wrote, such as its tests, so it runs in the box too. A check may build
// a program kept beside it, which needs that program's module.
func check(ctx context.Context, bx *box, task Task, work, reply, hidden string, env ...string) ([]byte, error) {
	reveal := []string{filepath.Dir(task.Dir), moduleRoot(task.Dir), hidden}
	env = append(append(baseEnv(), "BENCH_REPLY="+reply, "BENCH_HIDDEN="+hidden), env...)
	return boxedScript(ctx, bx, reveal, task.Dir, "check.sh", work, env)
}

// baseEnv is this process's environment without the variables of an agent
// session the runner itself may be running in, plus a git identity.
func baseEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "STUDIO_AGENT_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, gitEnv...)
}

// script runs a task's script with bash in dir and returns its output.
func script(ctx context.Context, taskDir, name, dir string, env []string, args ...string) ([]byte, error) {
	return boxedScript(ctx, nil, nil, taskDir, name, dir, env, args...)
}

// boxedScript is script in a box, where the reveal paths can be read.
func boxedScript(ctx context.Context, bx *box, reveal []string, taskDir, name, dir string, env []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return bx.command(ctx, dir, env, reveal, append([]string{"bash", filepath.Join(taskDir, name)}, args...)...).CombinedOutput()
}

// result is the final event of `studio-agent run -json`.
type result struct {
	Type    string    `json:"type"`
	Stop    string    `json:"stop"`
	Text    string    `json:"text"`
	Error   string    `json:"error"`
	Session string    `json:"session"`
	Cost    float64   `json:"cost"`
	Turns   int       `json:"turns"`
	Usage   llm.Usage `json:"usage"`
}

func lastResult(events []byte) (result, bool) {
	var last result
	found := false
	sc := bufio.NewScanner(bytes.NewReader(events))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var r result
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Type == "result" {
			last, found = r, true
		}
	}
	return last, found
}

func readMeta(session string) (struct{ Tier string }, error) {
	var m struct{ Tier string }
	b, err := os.ReadFile(filepath.Join(session, "meta.json"))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return m, err
}

// ledger sums the cost of the session's helper and decision-model calls and
// counts them.
func ledger(session string) (cost float64, calls int) {
	b, err := os.ReadFile(filepath.Join(session, "ledger.jsonl"))
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		var l struct {
			Cost float64 `json:"cost"`
		}
		if strings.TrimSpace(line) != "" && json.Unmarshal([]byte(line), &l) == nil {
			cost += l.Cost
			calls++
		}
	}
	return cost, calls
}

// summary is one task's runs under one settings file.
type summary struct {
	runs, passed, errors   int
	turns, calls           float64
	cost, helpers, seconds float64
	peak, edits            float64
	// The lowest and highest cost and seconds of one run.
	minCost, maxCost       float64
	minSeconds, maxSeconds float64
	cacheRead, cacheIn     int64
	tiers                  map[string]bool
}

func summarize(runs []Run) summary {
	s := summary{tiers: map[string]bool{}}
	for _, r := range runs {
		if s.runs == 0 || r.CostUSD < s.minCost {
			s.minCost = r.CostUSD
		}
		if s.runs == 0 || r.CostUSD > s.maxCost {
			s.maxCost = r.CostUSD
		}
		if s.runs == 0 || r.Seconds < s.minSeconds {
			s.minSeconds = r.Seconds
		}
		if s.runs == 0 || r.Seconds > s.maxSeconds {
			s.maxSeconds = r.Seconds
		}
		s.runs++
		switch r.Status {
		case Pass:
			s.passed++
		case Error:
			s.errors++
		}
		s.turns += float64(r.Turns)
		s.calls += float64(r.ModelCalls)
		s.cost += r.CostUSD
		s.helpers += r.HelperCostUSD
		s.seconds += r.Seconds
		s.peak += float64(r.PeakContext)
		s.edits += float64(r.EditsAdopted)
		s.cacheRead += r.Usage.CacheRead
		s.cacheIn += r.Usage.In + r.Usage.CacheRead + r.Usage.CacheWrite
		if r.Tier != "" {
			s.tiers[r.Tier] = true
		}
	}
	return s
}

// mean is a total per run.
func (s summary) mean(total float64) float64 {
	if s.runs == 0 {
		return 0
	}
	return total / float64(s.runs)
}

func (s summary) cacheShare() float64 {
	if s.cacheIn == 0 {
		return 0
	}
	return float64(s.cacheRead) / float64(s.cacheIn)
}

func (s summary) tierList() string {
	var t []string
	for k := range s.tiers {
		t = append(t, k)
	}
	sort.Strings(t)
	if len(t) == 0 {
		return "-"
	}
	return strings.Join(t, ",")
}

func runsOf(res *Results, settings, task string) []Run {
	var out []Run
	for _, r := range res.Runs {
		if r.Settings == settings && (task == "" || r.Task == task) {
			out = append(out, r)
		}
	}
	return out
}

// report prints a table per settings file, then for each further settings
// file the differences from the first, per task. Costs, turns, seconds,
// peak context and adopted transcript edits are means per run; with more than one repeat the tables also show the
// lowest and highest cost and seconds of a run, and a difference in passes
// of at least two runs is marked with *.
func report(w io.Writer, res *Results) {
	spread := res.Repeat > 1
	for i, s := range res.Settings {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "== %s", s.Label)
		if s.File != "" {
			fmt.Fprintf(w, " (%s)", s.File)
		}
		fmt.Fprintln(w)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
		if spread {
			fmt.Fprintln(tw, "task\tpassed\terrors\tturns\tcalls\tcost $\tmin\tmax\thelpers $\tseconds\tmin\tmax\tcached\tpeak ctx\tedits\ttier\t")
		} else {
			fmt.Fprintln(tw, "task\tpassed\terrors\tturns\tcalls\tcost $\thelpers $\tseconds\tcached\tpeak ctx\tedits\ttier\t")
		}
		row := func(name string, sm summary) {
			cost := fmt.Sprintf("%.3f", sm.mean(sm.cost))
			seconds := fmt.Sprintf("%.0f", sm.mean(sm.seconds))
			if spread {
				cost += fmt.Sprintf("\t%.3f\t%.3f", sm.minCost, sm.maxCost)
				seconds += fmt.Sprintf("\t%.0f\t%.0f", sm.minSeconds, sm.maxSeconds)
			}
			fmt.Fprintf(tw, "%s\t%d/%d\t%d\t%.1f\t%.1f\t%s\t%.3f\t%s\t%.0f%%\t%.0f\t%.1f\t%s\t\n", name, sm.passed, sm.runs, sm.errors,
				sm.mean(sm.turns), sm.mean(sm.calls), cost, sm.mean(sm.helpers), seconds, 100*sm.cacheShare(),
				sm.mean(sm.peak), sm.mean(sm.edits), sm.tierList())
		}
		for _, t := range res.Tasks {
			row(t, summarize(runsOf(res, s.Label, t)))
		}
		row("all", summarize(runsOf(res, s.Label, "")))
		_ = tw.Flush()
	}
	if len(res.Settings) < 2 {
		return
	}
	a := res.Settings[0]
	for _, b := range res.Settings[1:] {
		fmt.Fprintf(w, "\n== %s minus %s\n", b.Label, a.Label)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
		fmt.Fprintln(tw, "task\tpassed\tturns\tcost $\tseconds\tpeak ctx\tedits\t")
		marked := false
		row := func(name string, x, y summary) {
			mark := ""
			if name != "all" && passGap(x, y) {
				mark, marked = " *", true
			}
			fmt.Fprintf(tw, "%s\t%d/%d → %d/%d%s\t%+.1f\t%+.3f%s\t%+.0f%s\t%+.0f%s\t%+.1f\t\n", name, x.passed, x.runs, y.passed, y.runs, mark,
				y.mean(y.turns)-x.mean(x.turns), y.mean(y.cost)-x.mean(x.cost), pct(x.mean(x.cost), y.mean(y.cost)),
				y.mean(y.seconds)-x.mean(x.seconds), pct(x.mean(x.seconds), y.mean(y.seconds)),
				y.mean(y.peak)-x.mean(x.peak), pct(x.mean(x.peak), y.mean(y.peak)), y.mean(y.edits)-x.mean(x.edits))
		}
		for _, t := range res.Tasks {
			row(t, summarize(runsOf(res, a.Label, t)), summarize(runsOf(res, b.Label, t)))
		}
		row("all", summarize(runsOf(res, a.Label, "")), summarize(runsOf(res, b.Label, "")))
		_ = tw.Flush()
		if marked {
			fmt.Fprintln(w, "* the two settings passed this task a different number of times, by at least two runs")
		}
	}
}

// passGap reports whether two settings' passes of a task differ by at least
// two runs: one run either way is within what repeats of the same settings
// give.
func passGap(x, y summary) bool {
	d := x.passed - y.passed
	return d >= 2 || d <= -2
}

// pct is the change from x to y in percent, when x is not zero.
func pct(x, y float64) string {
	if x == 0 {
		return ""
	}
	return fmt.Sprintf(" (%+.0f%%)", 100*(y-x)/x)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
