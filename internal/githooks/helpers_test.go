package githooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cleanEnv is the environment without GIT_* variables. Variables that point git at another
// repository would make git, or a hook, run in a temporary directory act on that repository.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(k, "GIT_") {
			env = append(env, kv)
		}
	}
	return env
}

// runIn runs a command in dir with cleanEnv and returns its exit code and combined output.
func runIn(t *testing.T, dir string, stdin string, name string, args ...string) (int, string) {
	t.Helper()
	return runInEnv(t, dir, cleanEnv(), stdin, name, args...)
}

// runInEnv is runIn with the given environment.
func runInEnv(t *testing.T, dir string, env []string, stdin string, name string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatal(err)
	}
	return ee.ExitCode(), string(out)
}

// mustRun is runIn that fails the test on a non-zero exit.
func mustRun(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	if code, out := runIn(t, dir, "", name, args...); code != 0 {
		t.Fatalf("%s %v: exit %d\n%s", name, args, code, out)
	}
}

// gitOut runs git in dir and returns its trimmed output.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	code, out := runIn(t, dir, "", "git", args...)
	if code != 0 {
		t.Fatalf("git %v: exit %d\n%s", args, code, out)
	}
	return strings.TrimSpace(out)
}

// removeObject deletes the loose object that rev names, so that git cannot read it.
func removeObject(t *testing.T, dir, rev string) {
	t.Helper()
	sha := gitOut(t, dir, "rev-parse", rev)
	if err := os.Remove(filepath.Join(dir, ".git", "objects", sha[:2], sha[2:])); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repository with a committer set.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustRun(t, dir, "git", "init", "-q")
	mustRun(t, dir, "git", "config", "user.email", "t@example.com")
	mustRun(t, dir, "git", "config", "user.name", "t")
	return dir
}

// writeFile writes a file under dir.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
