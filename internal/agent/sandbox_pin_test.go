package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// replyIn runs commands as the calls of one reply, one after another, and
// returns what each printed.
func replyIn(t *testing.T, s *Session, commands ...string) []string {
	t.Helper()
	s.cfg.MaxParallel = 1
	var calls []llm.ToolCall
	for i, c := range commands {
		calls = append(calls, llm.ToolCall{ID: string(rune('a' + i)), Command: c})
	}
	out, _, _, _ := s.runCalls(context.Background(), calls, Events{})
	return out
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// A command that renames a directory above a hidden or read-only path would
// have the next box protect the old place and show the file at the new one.
func TestSandboxDirectoriesAboveProtectedPathsStay(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	hidden := filepath.Join(proj, "config", "prod", ".env")
	locked := filepath.Join(proj, "a", "b", "lock.txt")
	mustWrite(t, hidden, "HIDDEN")
	mustWrite(t, locked, "locked")
	if err := EnableSandbox(Sandbox{RO: []string{locked}, Hide: []string{hidden}}); err != nil {
		t.Fatal(err)
	}
	s := sandboxSession(t, proj)
	for _, c := range []string{"mv config c2", "mv config/prod config/p2", "mv a a2", "mv a/b a/b2"} {
		if out, exit := runIn(t, s, c); exit == 0 {
			t.Errorf("%s worked: %q", c, out)
		}
	}
	if out, _ := runIn(t, s, "find . -name .env -exec cat {} +"); strings.Contains(out, "HIDDEN") {
		t.Errorf("the hidden file was read: %q", out)
	}
	// Files beside the protected ones can still be changed.
	if out, exit := runIn(t, s, "echo x > config/prod/other && mv config/prod/other config/o && rm config/o && echo x > a/b/c"); exit != 0 {
		t.Errorf("a file beside a protected one: %q", out)
	}
}

// A worktree's git directory is bound by its path, and commands can write the
// directories above it. A link in their place, which a later call of the same
// reply met, led to the main checkout when both have the same name.
func TestSandboxWorktreePathCannotBeRedirected(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	main := filepath.Join(home, "app")
	wt := filepath.Join(home, "trees", "app")
	mustWrite(t, filepath.Join(main, ".env"), "HIDDEN")
	gitIn(t, main, "init", "-q")
	gitIn(t, main, "commit", "-q", "--allow-empty", "-m", "first")
	gitIn(t, main, "worktree", "add", "-q", wt)
	s := sandboxSession(t, wt)

	out := replyIn(t, s,
		"cd "+main+"/.git && mv worktrees w2 && ln -s ../.. worktrees",
		"cat "+main+"/.env; echo x > "+main+"/planted",
		"cd "+wt+" && git status")
	if strings.Contains(strings.Join(out, ""), "HIDDEN") {
		t.Errorf("the main checkout was read: %q", out)
	}
	if _, err := os.Stat(filepath.Join(main, "planted")); err == nil {
		t.Error("the main checkout was written")
	}
	if !strings.Contains(out[2], "[exit code: 0]") {
		t.Errorf("git no longer works in the worktree: %q", out[2])
	}
}

// Each command's box is planned when it starts, not once for the reply: here
// the first call makes the repository whose config the second may not change.
func TestSandboxBoxIsPlannedPerCommand(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	out := replyIn(t, s, "git init -q .", "echo '[core]' >> .git/config")
	if strings.Contains(out[1], "[exit code: 0]") {
		t.Errorf("the config was written: %q", out)
	}
}

// A link a command leaves where the box would bind a git path is not bound:
// it could name any directory, and bwrap refuses it, which would stop every
// later command.
func TestSandboxDoesNotBindPlantedGitLinks(t *testing.T) {
	for _, link := range []string{".git/config.worktree", ".git/hooks", ".git"} {
		t.Run(link, func(t *testing.T) {
			home := sandboxed(t, Sandbox{})
			if _, err := exec.LookPath("git"); err != nil {
				t.Skip("no git")
			}
			proj := filepath.Join(home, "proj")
			mustWrite(t, filepath.Join(proj, "a.txt"), "x")
			mustWrite(t, filepath.Join(home, "secret"), "HIDDEN")
			if link != ".git" {
				gitIn(t, proj, "init", "-q")
				_ = os.RemoveAll(filepath.Join(proj, ".git", "hooks"))
			}
			s := sandboxSession(t, proj)
			if out, exit := runIn(t, s, "ln -s "+home+" "+link); exit != 0 {
				t.Fatalf("the link was not made: %q", out)
			}
			out, exit := runIn(t, s, "cat a.txt; cat "+home+"/secret 2>/dev/null; true")
			if exit != 0 || !strings.HasPrefix(out, "x") || strings.Contains(out, "HIDDEN") {
				t.Errorf("exit %d, output %q", exit, out)
			}
		})
	}
}
