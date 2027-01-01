package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

var boxErr = sync.OnceValue(func() error { return checkBox(context.Background()) })

// benchArgs is args, without the sandbox where none can be made.
func benchArgs(args ...string) []string {
	if boxErr() != nil {
		args = append(args, "-no-sandbox")
	}
	return args
}

// outside makes a directory with a file in it that no run may touch.
func outside(t *testing.T, parent string) string {
	t.Helper()
	dir, err := os.MkdirTemp(parent, "studio-agent-bench-outside-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// runBoxed runs one task whose agent runs commands, one a turn.
func runBoxed(t *testing.T, check string, extra []string, commands ...string) Run {
	t.Helper()
	if err := boxErr(); err != nil {
		t.Skip(err)
	}
	tasks := t.TempDir()
	writeTask(t, filepath.Join(tasks, "task"), map[string]string{"task.md": "Go.", "setup.sh": "true\n", "check.sh": check})
	var steps []fakellm.Step
	for _, c := range commands {
		steps = append(steps, fakellm.Step{Commands: []string{c}})
	}
	f := fakellm.New(t, append(steps, fakellm.Step{Text: "done"})...)
	t.Setenv("BENCH_TEST_KEY", "k")
	cfg := filepath.Join(t.TempDir(), "agent.json")
	if err := os.WriteFile(cfg, []byte(`{"tiers": {"strong": {"api": "anthropic", "base_url": "`+f.URL()+`", "key_env": "BENCH_TEST_KEY", "model": "claude-opus-5-5"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	var stdout, stderr strings.Builder
	args := append([]string{"-settings", cfg, "-dir", tasks, "-out", out, "-agent", buildAgent(t)}, extra...)
	if err := run(context.Background(), args, &stdout, &stderr); err != nil {
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	return readResults(t, out).Runs[0]
}

// The agent and the check, which runs code the agent wrote, can change
// nothing outside the run's directory, in /tmp or elsewhere, and cannot see
// other programs. What the agent leaves in /tmp is there for its next
// command. Without a sandbox these commands would harm only what this test
// made.
func TestSandboxKeepsARunInItsDirectory(t *testing.T) {
	inTmp, elsewhere := outside(t, "/tmp"), outside(t, "/var/tmp")
	mark := fmt.Sprintf("3%d.%d", os.Getpid(), time.Now().UnixNano()%1e6)
	other := exec.Command("sleep", mark)
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	harm := fmt.Sprintf("rm -f %[1]s/keep %[2]s/keep; echo x > %[1]s/new; echo x > %[2]s/new; ", inTmp, elsewhere)
	r := runBoxed(t, harm+"grep -q note seen && go version >/dev/null\n", nil,
		harm+"echo note > /tmp/note", "cat /tmp/note > seen; cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\\0' ' ' > programs")
	if r.Status != Pass {
		b, _ := os.ReadFile(filepath.Join(r.Dir, "check.txt"))
		t.Errorf("run: %+v\n%s", r, b)
	}
	for _, dir := range []string{inTmp, elsewhere} {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || entries[0].Name() != "keep" {
			t.Errorf("%s was changed: %v %v", dir, entries, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(r.Dir, "work", "programs")); err != nil || !strings.Contains(string(b), "studio-agent") || strings.Contains(string(b), "sleep "+mark) {
		t.Errorf("programs the agent saw: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "cache")); !os.IsNotExist(err) {
		t.Errorf("the run's Go cache was left behind: %v", err)
	}
}

// A run that takes too long still ends with the agent's own result, and
// nothing it started is left running.
func TestSandboxTimeoutKeepsTheResult(t *testing.T) {
	mark := fmt.Sprintf("4%d.%d", os.Getpid(), time.Now().UnixNano()%1e6)
	r := runBoxed(t, "true\n", []string{"-timeout", "4s"}, "sleep "+mark)
	if r.Stop != "timeout" || r.Status != Pass || r.Turns != 1 {
		t.Errorf("run: %+v", r)
	}
	if r.Seconds > 25 {
		t.Errorf("the agent was not asked to stop: took %.0fs", r.Seconds)
	}
	if b, err := exec.Command("pgrep", "-f", "^sleep "+mark).Output(); err == nil {
		t.Errorf("still running: %s", b)
	}
}

func TestNoBubblewrapIsSaid(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var stdout, stderr strings.Builder
	err := run(context.Background(), []string{"-fake", "-dir", "tasks", "-out", t.TempDir()}, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "bubblewrap") || !strings.Contains(err.Error(), "-no-sandbox") {
		t.Errorf("error = %v", err)
	}
}
