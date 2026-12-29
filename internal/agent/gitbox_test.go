package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// fsmonitorScript writes the program a repository's configuration names as
// core.fsmonitor, which git status runs. It leaves one marker next to the
// repository's files, which the box holds, and one in outside, which it does
// not.
func fsmonitorScript(t *testing.T, repo, outside string) {
	t.Helper()
	script := "#!/bin/sh\ntouch " + filepath.Join(repo, "inbox.marker") + "\ntouch " + filepath.Join(outside, "outside.marker") + "\n"
	mustWrite(t, filepath.Join(repo, "fs.sh"), script)
	if err := os.Chmod(filepath.Join(repo, "fs.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// checkBoxed fails when the program ran outside the box, or never ran at all
// (then the test would show nothing).
func checkBoxed(t *testing.T, repo, outside string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(outside, "outside.marker")); err == nil {
		t.Errorf("the repository's program ran outside the box")
	}
	if _, err := os.Stat(filepath.Join(repo, "inbox.marker")); err != nil {
		t.Errorf("the repository's program did not run in the box: %v", err)
	}
}

func hostRepo(t *testing.T, dir string, withConfig bool) {
	t.Helper()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if withConfig {
		if out, err := exec.Command("git", "-C", dir, "config", "core.fsmonitor", filepath.Join(dir, "fs.sh")).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
}

// gitCaller is a way the agent runs git for itself, with its own call.
var gitCallers = map[string]func(t *testing.T, s *Session, dir string){
	"checks": func(t *testing.T, s *Session, dir string) {
		if got := s.gitState(dir); !strings.Contains(got, "git status") {
			t.Errorf("no git state in the box: %q", got)
		}
	},
	"files": func(t *testing.T, s *Session, dir string) {
		got, err := s.Files(context.Background())
		if err != nil || !slices.Contains(got, "fs.sh") {
			t.Errorf("no file list from the box: %q, %v", got, err)
		}
	},
	"facts": func(t *testing.T, s *Session, dir string) {
		// gitOut for the current branch reads no index: the status call is the one that runs the program.
		if got := gitOut(s, dir, "status", "--short"); !strings.Contains(got, "fs.sh") {
			t.Errorf("no git output in the box: %q", got)
		}
	},
}

func TestGitCallsRunInTheBox(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	for name, call := range gitCallers {
		t.Run(name+"/repository at the start", func(t *testing.T) {
			home := sandboxed(t, Sandbox{})
			proj := filepath.Join(home, "proj")
			outside := t.TempDir()
			hostRepo(t, proj, true)
			fsmonitorScript(t, proj, outside)
			call(t, sandboxSession(t, proj), proj)
			checkBoxed(t, proj, outside)
		})
		t.Run(name+"/repository made in the session", func(t *testing.T) {
			home := sandboxed(t, Sandbox{})
			proj := filepath.Join(home, "proj")
			outside := t.TempDir()
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			s := sandboxSession(t, proj)
			fsmonitorScript(t, proj, outside)
			// A command of the model makes it, in the box.
			if out, exit := runIn(t, s, "git init -q && git config core.fsmonitor "+filepath.Join(proj, "fs.sh")); exit != 0 {
				t.Fatalf("git init: %q", out)
			}
			call(t, s, proj)
			checkBoxed(t, proj, outside)
		})
	}
}

func TestGitCommandBoxRefusal(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	// A box that cannot be built (the home directory is refused as a working
	// directory) means no command, never one outside it.
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	s := sandboxSession(t, proj)
	s.Meta.Cwd, s.Meta.Box = home, nil
	if cmd, err := s.GitCommand(context.Background(), home, "status"); err == nil {
		t.Errorf("a command was made without a box: %v", cmd.Args)
	}
	if got := gitOut(s, home, "rev-parse", "--is-inside-work-tree"); got != "" {
		t.Errorf("git ran without a box: %q", got)
	}
	var nilSession *Session
	if _, err := nilSession.GitCommand(context.Background(), home, "status"); err == nil {
		t.Errorf("a nil session got a command in the sandbox")
	}
}

func TestGitCommandWithoutSandbox(t *testing.T) {
	var s *Session
	cmd, err := s.GitCommand(context.Background(), "/x", "status")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cmd.Args, " "); got != "git -C /x status" {
		t.Errorf("args %q", got)
	}
}

// TestGitCallsUseTheHelper fails when git is started in these packages
// without Session.GitCommand. The calls that remain are named here with why.
func TestGitCallsUseTheHelper(t *testing.T) {
	// Each reason must name a test that exercises the file's git calls under
	// the property protected (checkSkipReasons fails when it does not exist).
	skip := map[string]string{
		"sandbox.go": "rev-parse before a box exists, to build it; a forged .git pointer is ignored (TestSandboxIgnoresForgedGitPointer)",
		"undo.go":    "the undo store: runs with a git directory of its own and never reads the repository's configuration (TestUndoNeverReadsTheRepositoryConfiguration, TestUndoInASha256Repository), nor lets git enter one inside it (TestUndoRunsNoProgramOfANestedRepository)",
		"gitbox.go":  "the helper (TestGitCommandBoxRefusal)",
	}
	checkNoDirectGit(t, ".", skip)
	checkNoDirectGit(t, filepath.Join("..", "acpserver"), nil)
	// The clients work in the same directory, outside the box.
	checkNoDirectGit(t, filepath.Join("..", "..", "cmd", "studio-agent-tui"), nil)
	checkNoDirectGit(t, filepath.Join("..", "..", "cmd", "studio-agent-web"), nil)
}

func TestGitEnvLeavesOutModelKeys(t *testing.T) {
	cfg := &config.Config{
		Tiers:    map[string]llm.Model{"fast": {KeyEnv: "STUDIO_TEST_TIER_KEY"}},
		Decision: &config.Decision{KeyEnv: "STUDIO_TEST_DECISION_KEY"},
	}
	keys := []string{"STUDIO_TEST_TIER_KEY", "STUDIO_TEST_DECISION_KEY"}
	for _, k := range keys {
		t.Setenv(k, "secret")
	}
	t.Setenv(SocketEnv, "x")
	t.Setenv("STUDIO_TEST_PLAIN", "kept")
	check := func(t *testing.T, s *Session) {
		cmd, err := s.GitCommand(context.Background(), t.TempDir(), "status")
		if err != nil {
			t.Fatal(err)
		}
		if len(cmd.Env) == 0 {
			t.Fatal("git env is empty")
		}
		kept := false
		for _, kv := range cmd.Env {
			name, _, _ := strings.Cut(kv, "=")
			if name == SocketEnv || name == "STUDIO_TEST_TIER_KEY" || name == "STUDIO_TEST_DECISION_KEY" {
				t.Errorf("%s in git env", name)
			}
			if name == "STUDIO_TEST_PLAIN" {
				kept = true
			}
		}
		if !kept {
			t.Error("the rest of the environment was dropped")
		}
	}
	t.Run("without sandbox", func(t *testing.T) { check(t, &Session{cfg: cfg}) })
	t.Run("with sandbox", func(t *testing.T) {
		home := sandboxed(t, Sandbox{})
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		s := sandboxSession(t, proj)
		s.cfg = cfg
		check(t, s)
	})
}

func TestUnpushedWorkWithoutBoxIsAtRisk(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	s := sandboxSession(t, proj)
	s.Meta.Cwd, s.Meta.Box = home, nil // a box cannot be built here
	if !s.unpushedWork(home) {
		t.Error("unpushedWork says nothing to lose when git could not be boxed")
	}
	if reason := s.flagBuiltin("git reset --hard", home); reason == "" {
		t.Error("git reset --hard not flagged when the box cannot be built")
	}
}
