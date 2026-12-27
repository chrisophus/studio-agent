package githooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runHook stages one Go file with the given content in a fresh repository, runs the real
// .githooks/pre-commit there and returns its exit code and stderr.
func runHook(t *testing.T, content string) (int, string) {
	t.Helper()
	hook, err := filepath.Abs("../../.githooks/pre-commit")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Variables that point git at another repository would make these commands act on it.
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(k, "GIT_") {
			env = append(env, kv)
		}
	}
	run := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	run("git", "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	run("git", "add", "a.go")
	cmd := exec.Command("bash", hook)
	cmd.Dir = dir
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil {
		return 0, stderr.String()
	}
	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatal(err)
	}
	return ee.ExitCode(), stderr.String()
}

func TestPreCommitGoFiles(t *testing.T) {
	// The hook adds /usr/local/go/bin to PATH itself; do the same, and fail rather than skip
	// when gofmt is missing, so a regression of the fix cannot go unnoticed.
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+"/usr/local/go/bin")
	if _, err := exec.LookPath("gofmt"); err != nil {
		t.Fatalf("gofmt not found: %v", err)
	}
	t.Run("formatted", func(t *testing.T) {
		if code, out := runHook(t, "package a\n\nfunc f() {}\n"); code != 0 {
			t.Fatalf("exit %d, want 0: %s", code, out)
		}
	})
	t.Run("unformatted", func(t *testing.T) {
		code, out := runHook(t, "package a\n\nfunc f()   {}\n")
		if code == 0 || !strings.Contains(out, "gofmt would change a.go") {
			t.Fatalf("exit %d, output %q", code, out)
		}
	})
	t.Run("does not parse", func(t *testing.T) {
		code, out := runHook(t, "package a\n\nfunc f( {\n")
		if code == 0 || !strings.Contains(out, "a.go") {
			t.Fatalf("exit %d, output %q", code, out)
		}
	})
}
