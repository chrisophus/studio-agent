package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

var allTasks = []string{"add-flag", "cannot-do", "find-anomaly", "fix-test", "merge-conflicts", "rename-func"}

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
	out := t.TempDir()
	var stdout, stderr strings.Builder
	if err := run(context.Background(), []string{"-fake", "-dir", "tasks", "-out", out}, &stdout, &stderr); err != nil {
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
			r.CostUSD <= 0 || r.HelperCostUSD != 0 || r.Tier != "strong" || r.CacheShare <= 0 || r.Seconds <= 0 {
			t.Errorf("run %d: %+v", i, r)
		}
		if b, err := os.ReadFile(filepath.Join(r.Dir, "reply.md")); err != nil || string(b) != FakeReply {
			t.Errorf("%s reply: %q %v", r.Task, b, err)
		}
	}
	if !strings.Contains(stdout.String(), "== fake") || !strings.Contains(stdout.String(), "1/6") {
		t.Errorf("report:\n%s", stdout.String())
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
	if err := run(context.Background(), args, &stdout, &stderr); err != nil {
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
	if err := run(context.Background(), args, &stdout, &stderr); err != nil {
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

// Each task starts unsolved, and a correct change (testdata/solve) passes
// its check.
func TestTasksPassWithACorrectChange(t *testing.T) {
	tasks, err := findTasks("tasks", nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, task := range tasks {
		names = append(names, task.Name)
	}
	if strings.Join(names, ",") != strings.Join(allTasks, ",") {
		t.Fatalf("tasks: %v", names)
	}
	solve, err := filepath.Abs("testdata/solve")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		task := task
		t.Run(task.Name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			work := t.TempDir()
			reply := filepath.Join(t.TempDir(), "reply.md")
			env := append(baseEnv(), "BENCH_REPLY="+reply)
			if b, err := script(ctx, task.Dir, "setup.sh", work, baseEnv(), work); err != nil {
				t.Fatalf("setup: %v\n%s", err, b)
			}
			if b, err := script(ctx, task.Dir, "check.sh", work, env); err == nil {
				t.Fatalf("the check passes before any change:\n%s", b)
			}
			if b, err := script(ctx, solve, task.Name+".sh", work, env); err != nil {
				t.Fatalf("solve: %v\n%s", err, b)
			}
			if b, err := script(ctx, task.Dir, "check.sh", work, env); err != nil {
				t.Fatalf("check after the correct change: %v\n%s", err, b)
			}
		})
	}
}
