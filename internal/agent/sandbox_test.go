package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// sandboxed turns the sandbox on for the test, or skips it where bwrap does
// not work. HOME is a private directory, which is returned.
func sandboxed(t *testing.T, sb Sandbox) string {
	t.Helper()
	if err := bwrapProbe(); err != nil {
		t.Skip(err)
	}
	home := evalOr(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("STUDIO_AGENT_HOME", filepath.Join(home, "state"))
	if err := EnableSandbox(sb); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(DisableSandbox)
	return home
}

func sandboxSession(t *testing.T, cwd string) *Session {
	t.Helper()
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: "http://127.0.0.1:1", KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := New(cfg, Options{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func runIn(t *testing.T, s *Session, command string) (string, int) {
	t.Helper()
	out, exit, _ := runBash(context.Background(), command, s.Meta.Cwd, "", s.sandboxPrefix(), 20,
		os.Environ(), filepath.Join(s.Dir, "out", "t.log"), nil)
	return out, exit
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxSeesWorkingDirectoryNotHome(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "inside")
	mustWrite(t, filepath.Join(home, "secret.txt"), "hidden")
	s := sandboxSession(t, proj)

	out, exit := runIn(t, s, "cat a.txt; cat "+filepath.Join(home, "secret.txt"))
	if !strings.Contains(out, "inside") || strings.Contains(out, "hidden") || exit == 0 {
		t.Fatalf("exit %d, output %q", exit, out)
	}
	// Writing in the working directory works, and shows outside.
	if out, exit = runIn(t, s, "echo x > new.txt"); exit != 0 {
		t.Fatalf("write in cwd: %q", out)
	}
	if _, err := os.Stat(filepath.Join(proj, "new.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxWriteOutsideFails(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	other := t.TempDir()

	if out, exit := runIn(t, s, "echo x > /usr/x.txt"); exit == 0 {
		t.Errorf("write to /usr succeeded: %q", out)
	}
	if out, exit := runIn(t, s, "echo x > "+filepath.Join(other, "x.txt")); exit == 0 {
		t.Errorf("write to a directory elsewhere succeeded: %q", out)
	}
	// The home directory is an empty scratch one: a write there is allowed
	// but is gone with the command and never reaches the real one.
	runIn(t, s, "echo x > "+filepath.Join(home, "x.txt"))
	if _, err := os.Stat(filepath.Join(home, "x.txt")); err == nil {
		t.Errorf("a write to home reached the real home")
	}
	// /tmp is private: a file made there is not seen outside.
	if out, exit := runIn(t, s, "echo x > /tmp/sandbox-private-file"); exit != 0 {
		t.Fatalf("write in /tmp: %q", out)
	}
	if _, err := os.Stat("/tmp/sandbox-private-file"); err == nil {
		os.Remove("/tmp/sandbox-private-file")
		t.Fatal("/tmp is not private")
	}
}

func TestSandboxCommitInWorktree(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	main := filepath.Join(home, "main")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	mustWrite(t, filepath.Join(main, "f.txt"), "1")
	git(main, "init", "-q")
	git(main, "add", ".")
	git(main, "commit", "-q", "-m", "first")
	wt := filepath.Join(home, "wt")
	git(main, "worktree", "add", "-q", "-b", "feature", wt)

	s := sandboxSession(t, wt)
	out, exit := runIn(t, s, "echo 2 > f.txt && git add f.txt && git -c user.name=t -c user.email=t@example.com commit -q -m second && git log --oneline")
	if exit != 0 || !strings.Contains(out, "second") {
		t.Fatalf("exit %d: %s", exit, out)
	}
	// The commit is in the repository outside the sandbox.
	cmd := exec.Command("git", "log", "-1", "--format=%s", "feature")
	cmd.Dir = main
	if b, err := cmd.Output(); err != nil || strings.TrimSpace(string(b)) != "second" {
		t.Fatalf("log = %q, %v", b, err)
	}
	// The main checkout's work tree is not shared: a write there is lost.
	runIn(t, s, "echo x > "+filepath.Join(main, "f.txt"))
	if b, _ := os.ReadFile(filepath.Join(main, "f.txt")); string(b) != "1" {
		t.Fatalf("the main work tree changed: %q", b)
	}
}

func TestSandboxRWAndRO(t *testing.T) {
	home := evalOr(t.TempDir())
	extra := filepath.Join(home, "extra")
	shared := filepath.Join(home, "shared")
	mustWrite(t, filepath.Join(extra, "e.txt"), "e")
	mustWrite(t, filepath.Join(shared, "s.txt"), "s")
	sandboxed(t, Sandbox{})
	// sandboxed set HOME to another directory; enable again with the dirs.
	if err := EnableSandbox(Sandbox{RW: []string{extra}, RO: []string{shared}}); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	s := sandboxSession(t, proj)

	if out, exit := runIn(t, s, "echo w > "+extra+"/w.txt && cat "+extra+"/e.txt"); exit != 0 || !strings.Contains(out, "e") {
		t.Fatalf("rw dir: %d %q", exit, out)
	}
	if _, err := os.Stat(filepath.Join(extra, "w.txt")); err != nil {
		t.Fatal(err)
	}
	if out, exit := runIn(t, s, "cat "+shared+"/s.txt"); exit != 0 || !strings.Contains(out, "s") {
		t.Fatalf("ro dir unreadable: %d %q", exit, out)
	}
	if out, exit := runIn(t, s, "echo w > "+shared+"/w.txt"); exit == 0 {
		t.Fatalf("ro dir written: %q", out)
	}
}

func TestSandboxHide(t *testing.T) {
	home := evalOr(t.TempDir())
	secretFile := filepath.Join(home, "keys", "env")
	secretDir := filepath.Join(home, "vault")
	mustWrite(t, secretFile, "TOKEN=abc")
	mustWrite(t, filepath.Join(secretDir, "k.txt"), "TOKEN=def")
	sandboxed(t, Sandbox{})
	// Hide last, though the same directory is also --sandbox-ro and --sandbox-rw.
	if err := EnableSandbox(Sandbox{
		RW:   []string{secretDir},
		RO:   []string{filepath.Dir(secretFile)},
		Hide: []string{secretFile, secretDir},
	}); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	s := sandboxSession(t, proj)

	out, exit := runIn(t, s, "cat "+secretFile)
	if exit != 0 || strings.Contains(out, "TOKEN") || strings.Contains(out, "denied") {
		t.Errorf("hidden file: exit %d, output %q", exit, out)
	}
	if out, exit := runIn(t, s, "echo x > "+secretFile); exit == 0 {
		t.Errorf("hidden file written: %q", out)
	}
	out, exit = runIn(t, s, "ls -A "+secretDir+" | wc -l")
	if exit != 0 || !strings.HasPrefix(strings.TrimSpace(out), "0") {
		t.Errorf("hidden directory is not empty: exit %d, output %q", exit, out)
	}
	if out, _ := runIn(t, s, "cat "+secretDir+"/k.txt"); strings.Contains(out, "TOKEN") {
		t.Errorf("hidden directory file read: %q", out)
	}
	// The real files are untouched.
	if b, _ := os.ReadFile(secretFile); string(b) != "TOKEN=abc" {
		t.Errorf("file changed: %q", b)
	}

	// A hide that holds the working directory is refused, as is a missing one.
	if _, err := New(s.cfg, Options{Cwd: filepath.Join(secretDir, "sub")}); err == nil || !strings.Contains(err.Error(), "--sandbox-hide") {
		t.Errorf("cwd inside a hidden directory: err = %v", err)
	}
	if err := EnableSandbox(Sandbox{Hide: []string{filepath.Join(home, "missing")}}); err == nil {
		t.Error("a missing --sandbox-hide path was accepted")
	}
}

func TestSandboxHideNested(t *testing.T) {
	home := evalOr(t.TempDir())
	outer := filepath.Join(home, "etc")
	inner := filepath.Join(outer, "redline", "env")
	mustWrite(t, inner, "TOKEN=abc")
	sandboxed(t, Sandbox{})
	// The inner one first and the outer one again: only the outer is bound.
	if err := EnableSandbox(Sandbox{Hide: []string{inner, outer, outer}}); err != nil {
		t.Fatal(err)
	}
	sandboxMu.Lock()
	hide := sandbox.Hide
	sandboxMu.Unlock()
	if len(hide) != 1 || hide[0] != outer {
		t.Fatalf("Hide = %v, want only %s", hide, outer)
	}
	s := sandboxSession(t, t.TempDir())
	out, exit := runIn(t, s, "ls -A "+outer+" | wc -l")
	if exit != 0 || !strings.HasPrefix(strings.TrimSpace(out), "0") {
		t.Errorf("hidden directory: exit %d, output %q", exit, out)
	}
}

func TestSandboxHideSessionState(t *testing.T) {
	sandboxed(t, Sandbox{})
	for _, h := range []string{Home(), filepath.Dir(Home()), os.TempDir()} {
		err := EnableSandbox(Sandbox{Hide: []string{h}})
		if err == nil || !strings.Contains(err.Error(), "--sandbox-hide") {
			t.Errorf("hide %s: err = %v, want a refusal", h, err)
		}
	}
}

func TestSandboxRefusals(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	cfg := &config.Config{Main: "strong", Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: "http://127.0.0.1:1", KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	for _, cwd := range []string{"/", home, filepath.Dir(home), "/usr", "/etc", "/tmp"} {
		_, err := New(cfg, Options{Cwd: cwd})
		if err == nil || !strings.Contains(err.Error(), "--sandbox") {
			t.Errorf("cwd %s: err = %v", cwd, err)
		}
	}
	if err := EnableSandbox(Sandbox{RW: []string{filepath.Join(home, "missing")}}); err == nil {
		t.Error("a missing --sandbox-rw directory was accepted")
	}
	// Without the sandbox the same directory is fine.
	DisableSandbox()
	if _, err := New(cfg, Options{Cwd: home}); err != nil {
		t.Errorf("without the sandbox: %v", err)
	}
}

func TestSandboxSymlinkedCwdAndMetaReadOnly(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	real := filepath.Join(home, "real")
	mustWrite(t, filepath.Join(real, "a.txt"), "x")
	link := filepath.Join(home, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	s := sandboxSession(t, link)
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	if out, exit := runIn(t, s, "cat a.txt"); exit != 0 || !strings.Contains(out, "x") {
		t.Fatalf("symlinked cwd: %d %q", exit, out)
	}
	// A command cannot change the working directory the next turn trusts.
	if out, exit := runIn(t, s, "echo '{}' > "+filepath.Join(s.Dir, "meta.json")); exit == 0 {
		t.Fatalf("meta.json written: %q", out)
	}
}

func TestSandboxIgnoresForgedGitPointer(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	victim := filepath.Join(home, "victim")
	cmd := exec.Command("git", "init", "-q", victim)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, ".git"), "gitdir: "+filepath.Join(victim, ".git")+"\n")
	if g := gitCommonDir(proj); g != "" {
		t.Fatalf("forged pointer trusted: %s", g)
	}
}

func TestSandboxStateDirReadOnlyExceptSession(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	other := filepath.Join(Home(), "sessions", "other")
	mustWrite(t, filepath.Join(other, "meta.json"), "{}")

	if out, exit := runIn(t, s, "echo '{\"cwd\":\"/\"}' > "+filepath.Join(other, "meta.json")); exit == 0 {
		t.Errorf("another session's meta.json written: %q", out)
	}
	if out, exit := runIn(t, s, "mkdir "+filepath.Join(Home(), "sessions", "new")); exit == 0 {
		t.Errorf("a session directory was created: %q", out)
	}
	if out, exit := runIn(t, s, "echo x > "+filepath.Join(s.Dir, "note.txt")); exit != 0 {
		t.Errorf("own session directory not writable: %q", out)
	}
}

func TestSandboxGitConfigReadOnly(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	proj := filepath.Join(home, "proj")
	if out, err := exec.Command("git", "init", "-q", proj).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	if out, exit := runIn(t, s, "echo '[core]' >> .git/config"); exit == 0 {
		t.Errorf(".git/config written: %q", out)
	}
	if out, exit := runIn(t, s, "echo x > .git/hooks/pre-commit"); exit == 0 {
		t.Errorf("a hook was written: %q", out)
	}
	if out, exit := runIn(t, s, "mv .git .git.old"); exit == 0 {
		t.Errorf(".git was moved: %q", out)
	}
	if out, exit := runIn(t, s, "git add a.txt && git status --short"); exit != 0 {
		t.Errorf("git add failed: %q", out)
	}
}

func TestSandboxSubCwdStaysInside(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "sub", "a.txt"), "x")
	s := sandboxSession(t, proj)
	if err := checkSubCwd(s.Dir, filepath.Join(proj, "sub")); err != nil {
		t.Errorf("inside: %v", err)
	}
	for _, d := range []string{filepath.Join(home, ".ssh"), home, "/etc/foo", filepath.Join(proj, "..", "x")} {
		if err := checkSubCwd(s.Dir, d); err == nil {
			t.Errorf("%s accepted", d)
		}
	}
}
