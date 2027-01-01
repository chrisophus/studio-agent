package githooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// runPrePush runs the real .githooks/pre-push in a fresh repository holding files, committed,
// with no stdin and no origin/main, so that it checks everything.
func runPrePush(t *testing.T, files map[string]string) (int, string) {
	t.Helper()
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+"/usr/local/go/bin")
	if _, err := exec.LookPath("gofmt"); err != nil {
		t.Fatalf("gofmt not found: %v", err)
	}
	hook, err := filepath.Abs("../../.githooks/pre-push")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mustRun(t, dir, "git", "init", "-q")
	mustRun(t, dir, "git", "config", "user.email", "t@example.com")
	mustRun(t, dir, "git", "config", "user.name", "t")
	files["go.mod"] = "module example.com/m\n\ngo 1.21\n"
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustRun(t, dir, "git", "add", ".")
	mustRun(t, dir, "git", "commit", "-q", "-m", "x", "--no-verify")
	return runIn(t, dir, "", "bash", hook)
}

func TestPrePushFailures(t *testing.T) {
	t.Run("go file does not parse", func(t *testing.T) {
		code, out := runPrePush(t, map[string]string{"a.go": "package a\n\nfunc f( {\n"})
		if code == 0 || !strings.Contains(out, "gofmt cannot parse") || !strings.Contains(out, "gofmt FAILED") {
			t.Fatalf("exit %d, output %q", code, out)
		}
	})
	t.Run("go file unformatted", func(t *testing.T) {
		code, out := runPrePush(t, map[string]string{"a.go": "package a\n\nfunc f()   {}\n"})
		if code == 0 || !strings.Contains(out, "gofmt would change") {
			t.Fatalf("exit %d, output %q", code, out)
		}
	})
	t.Run("script does not parse", func(t *testing.T) {
		code, out := runPrePush(t, map[string]string{"x.sh": "if then\n"})
		if code == 0 || !strings.Contains(out, "shell scripts parse FAILED") {
			t.Fatalf("exit %d, output %q", code, out)
		}
	})
}

// substitutionTest matches a test of a command substitution's output, which hides the
// command's exit status.
var substitutionTest = regexp.MustCompile(`\[\[? +-[nz] +"\$\(`)

func TestHooksDoNotIgnoreSubstitutionStatus(t *testing.T) {
	hooks, err := filepath.Glob("../../.githooks/*")
	if err != nil || len(hooks) == 0 {
		t.Fatalf("no hooks found: %v", err)
	}
	for _, h := range hooks {
		b, err := os.ReadFile(h)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if substitutionTest.MatchString(line) {
				t.Errorf("%s:%d tests command output inline, so its exit status is ignored; assign it first and handle the failure: %s", filepath.Base(h), i+1, strings.TrimSpace(line))
			}
		}
	}
}

func TestSubstitutionTestPattern(t *testing.T) {
	for line, want := range map[string]bool{
		`[ -n "$(git show ":$f" | gofmt -l)" ]`: true,
		`if [[ -z "$(cmd)" ]]; then`:            true,
		`[ -n "$listed" ]`:                      false,
		`x="$(cmd)" || exit 1`:                  false,
	} {
		if got := substitutionTest.MatchString(line); got != want {
			t.Errorf("%q: got %v, want %v", line, got, want)
		}
	}
}

func goPath(t *testing.T) []string {
	t.Helper()
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+"/usr/local/go/bin")
	return append(cleanEnv(), "PATH="+os.Getenv("PATH"))
}

func TestPrePushGitDiffFails(t *testing.T) {
	env := goPath(t)
	hook, _ := filepath.Abs("../../.githooks/pre-push")
	dir := newRepo(t)
	writeFile(t, dir, "go.mod", "module example.com/m\n\ngo 1.21\n")
	mustRun(t, dir, "git", "add", ".")
	mustRun(t, dir, "git", "commit", "-q", "-m", "base", "--no-verify")
	mustRun(t, dir, "git", "update-ref", "refs/remotes/origin/main", "HEAD")
	writeFile(t, dir, "a.go", "package a\n\nfunc f( {\n")
	mustRun(t, dir, "git", "add", ".")
	mustRun(t, dir, "git", "commit", "-q", "-m", "bad", "--no-verify")
	removeObject(t, dir, "origin/main^{tree}")
	code, out := runInEnv(t, dir, env, "", "bash", hook)
	if code == 0 || !strings.Contains(out, "git could not list the files changed") {
		t.Fatalf("exit %d, output %q", code, out)
	}
}

func TestPrePushGitLsFilesFails(t *testing.T) {
	env := goPath(t)
	hook, _ := filepath.Abs("../../.githooks/pre-push")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := "#!/bin/sh\nif [ \"$1\" = ls-files ]; then echo 'fatal: scripted failure' >&2; exit 1; fi\nexec " + realGit + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := newRepo(t)
	writeFile(t, dir, "a.go", "package a\n")
	mustRun(t, dir, "git", "add", ".")
	mustRun(t, dir, "git", "commit", "-q", "-m", "x", "--no-verify")
	code, out := runInEnv(t, dir, env, "", "bash", hook)
	if code == 0 || !strings.Contains(out, "git ls-files failed") {
		t.Fatalf("exit %d, output %q", code, out)
	}
}

// A prompt is a markdown file built into its package, so a push that changes
// only prompts must run that package's tests.
func TestPrePushTestsAChangedPrompt(t *testing.T) {
	env := goPath(t)
	hook, _ := filepath.Abs("../../.githooks/pre-push")
	dir := newRepo(t)
	writeFile(t, dir, "go.mod", "module example.com/m\n\ngo 1.21\n")
	if err := os.MkdirAll(filepath.Join(dir, "p", "prompts", "system"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "p/p.go", "package p\n\nimport _ \"embed\"\n\n//go:embed prompts/system/a.md\nvar A string\n")
	writeFile(t, dir, "p/p_test.go", "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\tif A == \"\" {\n\t\tt.Fatal(\"the prompt is empty\")\n\t}\n}\n")
	writeFile(t, dir, "p/prompts/system/a.md", "Do the work.\n")
	mustRun(t, dir, "git", "add", ".")
	mustRun(t, dir, "git", "commit", "-q", "-m", "base", "--no-verify")
	mustRun(t, dir, "git", "update-ref", "refs/remotes/origin/main", "HEAD")
	writeFile(t, dir, "p/prompts/system/a.md", "")
	mustRun(t, dir, "git", "commit", "-q", "-am", "empty the prompt", "--no-verify")
	code, out := runInEnv(t, dir, env, "", "bash", hook)
	if code == 0 || !strings.Contains(out, "the prompt is empty") {
		t.Fatalf("exit %d, output %q", code, out)
	}
}
