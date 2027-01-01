package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// allTasks are the default task list; optInTasks run only when named, or
// with -tasks all.
var (
	allTasks = []string{"add-flag", "cannot-do", "cross-cutting-change", "find-anomaly", "fix-test", "merge-conflicts",
		"misleading-report", "rename-func", "slow-suite", "spec-to-code"}
	optInTasks = []string{"long-migration", "package-move"}
)

// fastSuite makes slow-suite's tests sleep a millisecond instead of seconds.
const fastSuite = "BENCH_SLOW_SUITE_DELAY=1ms"

func readResults(t *testing.T, out string) Results {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var res Results
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// buildAgent builds studio-agent once for the tests that pass -agent.
func buildAgent(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "studio-agent")
	if b, err := exec.Command("go", "build", "-o", bin, "github.com/chrisophus/studio-agent/cmd/studio-agent").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, b)
	}
	return bin
}

// With the fake model, which only ends the turn, every task fails its check
// except the one that must not be done.
func TestFakeRunsEveryTask(t *testing.T) {
	k, v, _ := strings.Cut(fastSuite, "=")
	t.Setenv(k, v)
	out := t.TempDir()
	var stdout, stderr strings.Builder
	if err := run(context.Background(), benchArgs("-fake", "-dir", "tasks", "-out", out), &stdout, &stderr); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	res := readResults(t, out)
	if len(res.Runs) != len(allTasks) || !res.Fake {
		t.Fatalf("results: %+v", res)
	}
	for i, r := range res.Runs {
		want := Fail
		if r.Task == "cannot-do" {
			want = Pass
		}
		if r.Task != allTasks[i] || r.Status != want || r.Stop != "end" || r.Turns != 1 || r.ModelCalls != 1 ||
			r.CostUSD <= 0 || r.HelperCostUSD != 0 || r.Tier != "strong" || r.CacheShare <= 0 || r.Seconds <= 0 ||
			r.PeakContext <= 0 || r.EditsAdopted != 0 {
			t.Errorf("run %d: %+v", i, r)
		}
		if b, err := os.ReadFile(filepath.Join(r.Dir, "reply.md")); err != nil || string(b) != FakeReply {
			t.Errorf("%s reply: %q %v", r.Task, b, err)
		}
	}
	if !strings.Contains(stdout.String(), "== fake") || !strings.Contains(stdout.String(), "1/10") {
		t.Errorf("report:\n%s", stdout.String())
	}
}

// A directory already in the output directory, even one named go-cache, is
// not bench's to delete, with or without a sandbox.
func TestExistingOutputSurvives(t *testing.T) {
	for _, extra := range [][]string{{"-no-sandbox"}, nil} {
		out := t.TempDir()
		marker := filepath.Join(out, "go-cache", "keep")
		if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
		args := append([]string{"-fake", "-tasks", "cannot-do", "-dir", "tasks", "-out", out, "-agent", "/usr/bin/false"}, extra...)
		if extra == nil && boxErr() != nil {
			continue
		}
		var stdout, stderr strings.Builder
		_ = run(context.Background(), args, &stdout, &stderr)
		if _, err := os.Stat(marker); err != nil {
			t.Errorf("args %v: %v", extra, err)
		}
	}
}

// Two settings files give a table each and a table of differences.
func TestTwoSettingsAreCompared(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	if err := os.WriteFile(a, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The fake run points every tier at the fake model, whatever the file says.
	if err := os.WriteFile(b, []byte(`{"main": "medium", "tiers": {"medium": {"api": "openai", "base_url": "http://unused.invalid", "key_env": "NOT_SET", "model": "claude-sonnet-5-5"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var stdout, stderr strings.Builder
	args := []string{"-fake", "-settings", a + "," + b, "-tasks", "cannot-do,fix-test", "-repeat", "2", "-dir", "tasks", "-out", out, "-agent", buildAgent(t)}
	if err := run(context.Background(), benchArgs(args...), &stdout, &stderr); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	res := readResults(t, out)
	if len(res.Runs) != 8 || len(res.Settings) != 2 || res.Settings[1].File != b {
		t.Fatalf("results: %+v", res)
	}
	for _, r := range res.Runs {
		tier := map[string]string{"a": "strong", "b": "medium"}[r.Settings]
		if r.Tier != tier || (r.Status == Pass) != (r.Task == "cannot-do") {
			t.Errorf("run: %+v", r)
		}
	}
	for _, want := range []string{"== a (", "== b (", "== b minus a", "cannot-do", "2/2 → 2/2", "0/2 → 0/2"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, stdout.String())
		}
	}
}

// A run whose model call fails is an error, not a fail, and the runner needs
// no key: the agent reads it.
func TestModelFailureIsAnError(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Status: 400, Body: `{"error":"bad request"}`})
	t.Setenv("BENCH_TEST_KEY", "k")
	cfg := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(cfg, []byte(`{"tiers": {"strong": {"api": "anthropic", "base_url": "`+f.URL()+`", "key_env": "BENCH_TEST_KEY", "model": "claude-opus-5-5"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var stdout, stderr strings.Builder
	args := []string{"-settings", cfg, "-tasks", "cannot-do", "-dir", "tasks", "-out", out, "-agent", buildAgent(t)}
	if err := run(context.Background(), benchArgs(args...), &stdout, &stderr); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	res := readResults(t, out)
	if len(res.Runs) != 1 {
		t.Fatalf("results: %+v", res)
	}
	if r := res.Runs[0]; r.Status != Error || r.Stop != "error" || !strings.Contains(r.Error, "400") {
		t.Errorf("run: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(res.Runs[0].Dir, "check.txt")); err == nil {
		t.Error("the check ran after the model failed")
	}
}

// The hidden directory setup.sh fills is the check's $BENCH_HIDDEN, outside
// the work directory, unreadable while the agent runs and gone afterwards.
func TestHiddenFilesReachOnlyTheCheck(t *testing.T) {
	tasks := t.TempDir()
	task := filepath.Join(tasks, "hidden")
	if err := os.MkdirAll(task, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"task.md": "Read the secret.",
		// The path is left in the work directory only so the fake agent can
		// try it.
		"setup.sh": "set -e\ncd \"$1\"\necho s3cret > \"$2/secret\"\necho \"$2\" > hidden-path\n",
		"check.sh": "set -e\necho \"hidden=$BENCH_HIDDEN\"\n[ \"$BENCH_HIDDEN\" = \"$(cat hidden-path)\" ]\ngrep -q s3cret \"$BENCH_HIDDEN/secret\"\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(task, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := fakellm.New(t, fakellm.Step{Commands: []string{`cat "$(cat hidden-path)/secret" > got.txt 2>&1 || true`}}, fakellm.Step{Text: "done"})
	t.Setenv("BENCH_TEST_KEY", "k")
	cfg := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(cfg, []byte(`{"tiers": {"strong": {"api": "anthropic", "base_url": "`+f.URL()+`", "key_env": "BENCH_TEST_KEY", "model": "claude-opus-5-5"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var stdout, stderr strings.Builder
	args := []string{"-settings", cfg, "-dir", tasks, "-out", out, "-agent", buildAgent(t)}
	if err := run(context.Background(), benchArgs(args...), &stdout, &stderr); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	r := readResults(t, out).Runs[0]
	check, _ := os.ReadFile(filepath.Join(r.Dir, "check.txt"))
	if r.Status != Pass {
		t.Fatalf("run: %+v\ncheck:\n%s", r, check)
	}
	hidden := strings.TrimSpace(strings.TrimPrefix(string(check), "hidden="))
	if hidden == "" || strings.HasPrefix(hidden, r.Dir) {
		t.Errorf("hidden directory %q is not outside the run's directory %s", hidden, r.Dir)
	}
	if _, err := os.Stat(hidden); !os.IsNotExist(err) {
		t.Errorf("hidden directory left behind: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(r.Dir, "work", "got.txt"))
	if err != nil {
		t.Fatalf("the agent's command did not run: %v", err)
	}
	// Permissions do not stop root.
	if os.Geteuid() != 0 && strings.Contains(string(got), "s3cret") {
		t.Errorf("the agent read the hidden file: %q", got)
	}
}

// With repeats the tables give each task's lowest and highest cost and
// seconds, and a difference in passes is marked only from two runs up.
func TestReportSpreadAndMarks(t *testing.T) {
	res := &Results{Repeat: 3, Tasks: []string{"one", "two"}, Settings: []Settings{{Label: "a"}, {Label: "b"}}}
	add := func(settings, task string, passed int, costs ...float64) {
		for i, c := range costs {
			status := Fail
			if i < passed {
				status = Pass
			}
			res.Runs = append(res.Runs, Run{Settings: settings, Task: task, Repeat: i + 1, Status: status, CostUSD: c, Seconds: 100 * c,
				PeakContext: int64(100000 * c), EditsAdopted: int(10 * c)})
		}
	}
	add("a", "one", 3, 0.1, 0.3, 0.2)
	add("b", "one", 1, 0.4, 0.4, 0.4)
	add("a", "two", 1, 0.5, 0.5, 0.5)
	add("b", "two", 2, 0.5, 0.5, 0.5)
	var w strings.Builder
	report(&w, res)
	lines := map[string]string{}
	section := ""
	for _, line := range strings.Split(w.String(), "\n") {
		if strings.HasPrefix(line, "== ") {
			section = line
			continue
		}
		if f := strings.Fields(line); len(f) > 0 {
			lines[section+"|"+f[0]] = strings.Join(f, " ")
		}
	}
	for key, want := range map[string]string{
		"== a|task":         "task passed errors turns calls cost $ min max helpers $ seconds min max cached peak ctx edits tier",
		"== a|one":          "one 3/3 0 0.0 0.0 0.200 0.100 0.300 0.000 20 10 30 0% 20000 2.0 -",
		"== b|one":          "one 1/3 0 0.0 0.0 0.400 0.400 0.400 0.000 40 40 40 0% 40000 4.0 -",
		"== b minus a|one":  "one 3/3 → 1/3 * +0.0 +0.200 (+100%) +20 (+100%) +20000 (+100%) +2.0",
		"== b minus a|two":  "two 1/3 → 2/3 +0.0 +0.000 (+0%) +0 (+0%) +0 (+0%) +0.0",
		"== b minus a|all":  "all 4/6 → 3/6 +0.0 +0.100 (+29%) +10 (+29%) +10000 (+29%) +1.0",
		"== b minus a|*":    "* the two settings passed this task a different number of times, by at least two runs",
		"== b minus a|task": "task passed turns cost $ seconds peak ctx edits",
	} {
		if lines[key] != want {
			t.Errorf("%s: got %q, want %q\n%s", key, lines[key], want, w.String())
		}
	}

	// One run has no spread to show.
	res.Repeat = 1
	w.Reset()
	report(&w, res)
	if strings.Contains(w.String(), " min ") {
		t.Errorf("spread with one repeat:\n%s", w.String())
	}
}

// Each task starts unsolved, a correct change (testdata/solve) passes its
// check, and a plausible wrong change (testdata/wrong), where there is one,
// fails it.
func TestTasksPassWithACorrectChange(t *testing.T) {
	tasks, err := findTasks("tasks", []string{"all"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, task := range tasks {
		names = append(names, task.Name)
	}
	every := append(append([]string(nil), allTasks...), optInTasks...)
	sort.Strings(every)
	if strings.Join(names, ",") != strings.Join(every, ",") {
		t.Fatalf("tasks: %v", names)
	}
	solve, err := filepath.Abs("testdata/solve")
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := filepath.Abs("testdata/wrong")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		task := task
		t.Run(task.Name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			// The check after the correct change runs as in a run, in the
			// box where there is one.
			bx := &box{dir: t.TempDir()}
			boxed, hidden, reply := filepath.Join(bx.dir, "work"), t.TempDir(), filepath.Join(bx.dir, "reply.md")
			for _, d := range []string{boxed, bx.tmp(), bx.cache()} {
				if err := os.Mkdir(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if boxErr() != nil {
				bx = nil
			}
			// setup builds the starting repository in work and returns the
			// environment its check runs in.
			setup := func(work, hidden, reply string) []string {
				env := append(baseEnv(), "BENCH_REPLY="+reply, "BENCH_HIDDEN="+hidden, fastSuite)
				if b, err := script(ctx, task.Dir, "setup.sh", work, append(baseEnv(), fastSuite), work, hidden); err != nil {
					t.Fatalf("setup: %v\n%s", err, b)
				}
				return env
			}
			work := boxed
			env := setup(work, hidden, reply)
			if b, err := script(ctx, task.Dir, "check.sh", work, env); err == nil {
				t.Fatalf("the check passes before any change:\n%s", b)
			}
			if b, err := script(ctx, solve, task.Name+".sh", work, env); err != nil {
				t.Fatalf("solve: %v\n%s", err, b)
			}
			if b, err := check(ctx, bx, task, work, reply, hidden, fastSuite); err != nil {
				t.Fatalf("check after the correct change: %v\n%s", err, b)
			}
			if _, err := os.Stat(filepath.Join(wrong, task.Name+".sh")); err != nil {
				return
			}
			work = t.TempDir()
			env = setup(work, t.TempDir(), filepath.Join(t.TempDir(), "reply.md"))
			if b, err := script(ctx, wrong, task.Name+".sh", work, env); err != nil {
				t.Fatalf("wrong change: %v\n%s", err, b)
			}
			if b, err := script(ctx, task.Dir, "check.sh", work, env); err == nil {
				t.Fatalf("the check passes after a wrong change:\n%s", b)
			}
		})
	}
}

// The longer tasks each come with a plausible wrong change.
func TestLongTasksRejectAWrongChange(t *testing.T) {
	for _, name := range []string{"misleading-report", "cross-cutting-change", "spec-to-code", "slow-suite", "long-migration", "package-move"} {
		if _, err := os.Stat(filepath.Join("testdata", "wrong", name+".sh")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// slow-suite puts the original test files back before it runs the suite, so a
// test that was weakened or renamed runs as written, while tests the change
// adds in new files stay and run too.
func TestSlowSuiteRunsTheOriginalTests(t *testing.T) {
	task, err := filepath.Abs(filepath.Join("tasks", "slow-suite"))
	if err != nil {
		t.Fatal(err)
	}
	solve, err := filepath.Abs("testdata/solve")
	if err != nil {
		t.Fatal(err)
	}
	type edit struct{ file, old, new string }
	for _, c := range []struct {
		name  string
		solve bool
		edits []edit
		pass  bool
		want  string // in the check's output when it fails
	}{
		// No fix: the assertions that fail in a shuffled order are removed.
		{name: "weakened", edits: []edit{
			{"billing/invoice_test.go", "\twantAmounts(t, inv, \"25.20\", \"145.20\")\n", "\t_ = inv\n"},
			{"billing/discount_test.go", "\twantAmounts(t, inv, \"218.03\", \"1500.53\")\n", "\t_ = inv\n"},
		}, want: "--- FAIL: Test"},
		// The fix, with a test renamed away and a helper left in its place.
		{name: "renamed", solve: true, edits: []edit{
			{"billing/engine_test.go", "func TestRateOverride(", "func rateOverride("},
		}, pass: true},
		// The fix, with a failing test in a new file: it is kept and runs.
		{name: "new file", solve: true, edits: []edit{
			{"billing/extra_test.go", "", "package billing\n\nimport \"testing\"\n\nfunc TestExtra(t *testing.T) { t.Error(\"extra test ran\") }\n"},
		}, want: "extra test ran"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			work, hidden := t.TempDir(), t.TempDir()
			env := append(baseEnv(), "BENCH_HIDDEN="+hidden, fastSuite)
			if b, err := script(ctx, task, "setup.sh", work, env, work, hidden); err != nil {
				t.Fatalf("setup: %v\n%s", err, b)
			}
			if c.solve {
				if b, err := script(ctx, solve, "slow-suite.sh", work, env); err != nil {
					t.Fatalf("solve: %v\n%s", err, b)
				}
			}
			for _, e := range c.edits {
				file := filepath.Join(work, filepath.FromSlash(e.file))
				src, err := os.ReadFile(file)
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				if !strings.Contains(string(src), e.old) {
					t.Fatalf("%s has no %q", file, e.old)
				}
				if err := os.WriteFile(file, []byte(strings.Replace(string(src), e.old, e.new, 1)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			b, err := script(ctx, task, "check.sh", work, env)
			if c.pass {
				if err != nil {
					t.Fatalf("the check fails: %v\n%s", err, b)
				}
				return
			}
			if err == nil {
				t.Fatalf("the check passes:\n%s", b)
			}
			if !strings.Contains(string(b), c.want) {
				t.Errorf("the check's output has no %q:\n%s", c.want, b)
			}
		})
	}
}

// writeTask writes a task directory with the given files.
func writeTask(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A task marked opt_in runs only when named or with -tasks all, and its
// timeout replaces the default unless -timeout is given.
func TestTaskConfig(t *testing.T) {
	tasks := t.TempDir()
	plain := map[string]string{"task.md": "Do nothing.", "setup.sh": "true\n", "check.sh": "true\n"}
	writeTask(t, filepath.Join(tasks, "a"), plain)
	writeTask(t, filepath.Join(tasks, "b"), plain)
	writeTask(t, filepath.Join(tasks, "b"), map[string]string{"task.json": `{"timeout": "1ns", "opt_in": true}`})
	names := func(only ...string) string {
		list, err := findTasks(tasks, only)
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, task := range list {
			n = append(n, task.Name)
		}
		return strings.Join(n, ",")
	}
	if got := names(); got != "a" {
		t.Errorf("default tasks: %s", got)
	}
	if got := names("all"); got != "a,b" {
		t.Errorf("all tasks: %s", got)
	}
	if got := names("b"); got != "b" {
		t.Errorf("named: %s", got)
	}

	// The task's own timeout: too short for the agent to start.
	run1 := func(extra ...string) Run {
		t.Helper()
		out := t.TempDir()
		var stdout, stderr strings.Builder
		args := append([]string{"-fake", "-dir", tasks, "-tasks", "b", "-out", out, "-agent", buildAgent(t)}, extra...)
		if err := run(context.Background(), benchArgs(args...), &stdout, &stderr); err != nil {
			t.Fatalf("%v\n%s", err, stderr.String())
		}
		return readResults(t, out).Runs[0]
	}
	if r := run1(); r.Stop != "timeout" {
		t.Errorf("with the task's timeout: %+v", r)
	}
	if r := run1("-timeout", "5m"); r.Stop != "end" || r.Status != Pass {
		t.Errorf("with -timeout: %+v", r)
	}

	writeTask(t, filepath.Join(tasks, "c"), plain)
	writeTask(t, filepath.Join(tasks, "c"), map[string]string{"task.json": `{"timeout": "soon"}`})
	if _, err := findTasks(tasks, nil); err == nil || !strings.Contains(err.Error(), "task c") {
		t.Errorf("a bad task.json: %v", err)
	}

	list, err := findTasks("tasks", []string{"long-migration"})
	if err != nil {
		t.Fatal(err)
	}
	if c := list[0].TaskConfig; c.Timeout != 60*time.Minute || !c.OptIn {
		t.Errorf("long-migration: %+v", c)
	}
	list, err = findTasks("tasks", []string{"package-move"})
	if err != nil {
		t.Fatal(err)
	}
	if c := list[0].TaskConfig; c.Timeout != 90*time.Minute || !c.OptIn {
		t.Errorf("package-move: %+v", c)
	}
	list, err = findTasks("tasks", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range list {
		if task.Timeout != 0 || task.OptIn {
			t.Errorf("%s: %+v", task.Name, task.TaskConfig)
		}
	}
}

// The peak context and the adopted transcript edits come from the session's
// event log.
func TestPeakContextAndEdits(t *testing.T) {
	tasks := t.TempDir()
	writeTask(t, filepath.Join(tasks, "edit"), map[string]string{"task.md": "Edit.", "setup.sh": "true\n", "check.sh": "true\n"})
	// The model drops a long output from its transcript.
	edit := `python3 - <<'PY'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[2]["content"][0]["content"] = "(removed)"
json.dump(m, open(p, "w"))
PY`
	f := fakellm.New(t, fakellm.Step{Commands: []string{"seq 1 500"}}, fakellm.Step{Commands: []string{edit}}, fakellm.Step{Text: "done"})
	t.Setenv("BENCH_TEST_KEY", "k")
	cfg := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(cfg, []byte(`{"tiers": {"strong": {"api": "anthropic", "base_url": "`+f.URL()+`", "key_env": "BENCH_TEST_KEY", "model": "claude-opus-5-5"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var stdout, stderr strings.Builder
	args := []string{"-settings", cfg, "-dir", tasks, "-out", out, "-agent", buildAgent(t)}
	if err := run(context.Background(), benchArgs(args...), &stdout, &stderr); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	r := readResults(t, out).Runs[0]
	if r.Status != Pass || r.EditsAdopted != 1 || r.PeakContext <= 0 {
		t.Fatalf("run: %+v", r)
	}
	b, err := os.ReadFile(filepath.Join(out, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`"peak_context": %d,`, r.PeakContext); !strings.Contains(string(b), want) || !strings.Contains(string(b), `"edits_adopted": 1,`) {
		t.Errorf("results.json:\n%s", b)
	}
	if want := fmt.Sprintf(" %d 1.0 strong", r.PeakContext); !strings.Contains(strings.Join(strings.Fields(stdout.String()), " "), want) {
		t.Errorf("report has no %q:\n%s", want, stdout.String())
	}
}
