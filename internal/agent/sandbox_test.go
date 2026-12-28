package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

func box4(t *testing.T, s *Session, sessionRW bool) *box {
	t.Helper()
	b, err := s.openBox(sessionRW)
	if err != nil {
		t.Fatalf("building the box: %v", err)
	}
	return b
}

func runIn(t *testing.T, s *Session, command string) (string, int) {
	t.Helper()
	b := box4(t, s, true)
	defer b.close()
	out, exit, _ := runBash(context.Background(), command, s.Meta.Cwd, "", b, 20,
		os.Environ(), filepath.Join(s.Dir, "out", "t.log"), nil, nil, nil)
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

// The MCP sign-in tokens are in the state directory, which the box mounts
// read-only: a command must not read them.
func TestSandboxHidesMCPTokens(t *testing.T) {
	sandboxed(t, Sandbox{})
	tok := filepath.Join(oauthDir(), "docs-abc.json")
	mustWrite(t, tok, `{"access_token":"SECRETTOKEN"}`)
	s := sandboxSession(t, t.TempDir())
	out, _ := runIn(t, s, "cat "+tok+" 2>/dev/null; ls -A "+oauthDir()+" | wc -l")
	if strings.Contains(out, "SECRETTOKEN") || !strings.HasPrefix(strings.TrimSpace(out), "0") {
		t.Errorf("token directory visible in the box: %q", out)
	}
	if b, _ := os.ReadFile(tok); !strings.Contains(string(b), "SECRETTOKEN") {
		t.Errorf("token file changed: %q", b)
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

// standIn makes a directory that plays /etc for the test: mounted and walked
// in the box like the real one.
func etcStandIn(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(evalOr(t.TempDir()), "etc")
	oldDirs, oldRoots := sandboxSystemDirs, sandboxMaskRoots
	sandboxSystemDirs = append(slices.Clone(oldDirs), dir)
	sandboxMaskRoots = []string{dir}
	t.Cleanup(func() { sandboxSystemDirs, sandboxMaskRoots = oldDirs, oldRoots })
	return dir
}

func TestSandboxMasksWhatOthersCannotRead(t *testing.T) {
	if err := bwrapProbe(); err != nil {
		t.Skip(err)
	}
	etc := etcStandIn(t)
	write := func(rel, text string, mode os.FileMode) {
		p := filepath.Join(etc, rel)
		mustWrite(t, p, text)
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	write("public.conf", "public-text", 0o644)
	write("key600", "secret-600", 0o600)
	write("key640", "secret-640", 0o640)
	write("sub/open", "open-text", 0o644)
	write("closed/inner", "secret-inner", 0o644) // readable file in a directory others cannot enter
	write("noexec/inner", "secret-noexec", 0o644)
	write("sub/deep600", "secret-deep", 0o600)
	if err := os.Chmod(filepath.Join(etc, "closed"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(etc, "noexec"), 0o744); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(etc, "key600"), filepath.Join(etc, "link")); err != nil {
		t.Fatal(err)
	}
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)

	cmd := "for f in public.conf key600 key640 sub/open sub/deep600 closed/inner noexec/inner link; do echo \"[$f]\"; cat " + etc + "/$f 2>&1; done; ls " + etc + "/closed " + etc + "/noexec 2>&1"
	out, _ := runIn(t, s, cmd)
	for _, secret := range []string{"secret-600", "secret-640", "secret-inner", "secret-noexec", "secret-deep"} {
		if strings.Contains(out, secret) {
			t.Errorf("box read %s:\n%s", secret, out)
		}
	}
	for _, want := range []string{"public-text", "open-text"} {
		if !strings.Contains(out, want) {
			t.Errorf("box could not read %s:\n%s", want, out)
		}
	}
	// A masked file cannot be written or replaced.
	if out, exit := runIn(t, s, "echo x > "+etc+"/key600"); exit == 0 {
		t.Errorf("write to a masked file worked: %q", out)
	}
	if out, exit := runIn(t, s, "mv "+etc+"/key600 "+etc+"/moved"); exit == 0 {
		t.Errorf("rename of a masked file worked: %q", out)
	}
	// --sandbox-ro binds it back and wins.
	if err := EnableSandbox(Sandbox{RO: []string{filepath.Join(etc, "key600")}}); err != nil {
		t.Fatal(err)
	}
	if out, _ := runIn(t, s, "cat "+etc+"/key600"); !strings.Contains(out, "secret-600") {
		t.Errorf("--sandbox-ro did not win: %q", out)
	}
}

func TestSandboxCwdInsideMaskedDirectory(t *testing.T) {
	if err := bwrapProbe(); err != nil {
		t.Skip(err)
	}
	etc := etcStandIn(t)
	proj := filepath.Join(etc, "work", "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "here-text")
	mustWrite(t, filepath.Join(etc, "work", "other.txt"), "secret-sibling")
	if err := os.Chmod(filepath.Join(etc, "work"), 0o750); err != nil {
		t.Fatal(err)
	}
	sandboxed(t, Sandbox{})
	s := sandboxSession(t, proj)
	out, exit := runIn(t, s, "cat a.txt; cat "+etc+"/work/other.txt 2>&1")
	if !strings.Contains(out, "here-text") {
		t.Errorf("a working directory below a masked directory is not usable: exit %d %q", exit, out)
	}
	if strings.Contains(out, "secret-sibling") {
		t.Errorf("sibling of the working directory readable: %q", out)
	}
}

func TestSandboxHidesTopLevelDirectories(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	// A toolchain under the developer's real home would be bound back, and
	// its path shows the user's name in /home.
	t.Setenv("PATH", "/usr/bin:/bin")
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	// The box binds some directories on purpose, and the path components
	// leading to them show in the listing; wherever the checkout and TMPDIR
	// are, that is all that may show.
	bound := append([]string{proj, home, s.Dir, agentDir()},
		toolDirs(home, os.Getenv("PATH"))...)
	for i, b := range bound {
		bound[i] = evalOr(b)
	}
	for _, d := range []string{"/srv", "/home", "/var", "/root", "/mnt", "/media"} {
		out, _ := runIn(t, s, "ls -A "+d+" 2>&1")
		host, _ := os.ReadDir(d)
		for _, e := range host {
			if leadsToBound(filepath.Join(d, e.Name()), bound) {
				continue
			}
			if strings.Contains(out, e.Name()) && e.Name() != "proj" {
				t.Errorf("ls %s shows %s: %q", d, e.Name(), out)
			}
		}
	}
	runIn(t, s, "echo x > /newtop")
	if _, err := os.Stat("/newtop"); err == nil {
		t.Errorf("a write to / reached the host")
	}
	if out, exit := runIn(t, s, "test -x /bin/sh && /bin/sh -c 'echo ok' && ls /lib* >/dev/null"); exit != 0 || !strings.Contains(out, "ok") {
		t.Errorf("system dirs: exit %d %q", exit, out)
	}
}

// leadsToBound reports whether p is one of the bound directories or a
// directory above one.
func leadsToBound(p string, bound []string) bool {
	for _, b := range bound {
		if b != "" && within(b, p) {
			return true
		}
	}
	return false
}

func TestSandboxToolDirOutsideHome(t *testing.T) {
	// Not under /tmp, which the box mounts privately.
	root, err := os.MkdirTemp(".", "tooldirs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	root = evalOr(root)
	bin := filepath.Join(root, "tools", "x", "bin")
	mustWrite(t, filepath.Join(bin, "go"), "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(bin, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The running binary's directory is bound on purpose, and may be under
	// TMPDIR: leave it out.
	got := slices.DeleteFunc(toolDirs(filepath.Join(root, "home"), bin), func(d string) bool {
		return d == evalOr(agentDir())
	})
	want := []string{filepath.Join(root, "tools", "x")}
	if !slices.Equal(got, want) && !slices.Contains(got, bin) {
		t.Errorf("toolDirs = %v", got)
	}
	var sys []string
	for _, d := range toolDirs(root, "/usr/bin:/bin") {
		if d != evalOr(agentDir()) {
			sys = append(sys, d)
		}
	}
	if len(sys) != 0 {
		t.Errorf("system directories bound again: %v", sys)
	}
	// A relative PATH entry is ignored: bwrap needs absolute paths.
	rel, err := filepath.Rel(mustGetwd(t), bin)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range toolDirs(filepath.Join(root, "home"), rel) {
		if !filepath.IsAbs(d) {
			t.Errorf("relative directory %q bound", d)
		}
	}
	if d := toolDirs(filepath.Join(root, "home"), rel); slices.Contains(d, bin) {
		t.Errorf("relative PATH entry accepted: %v", d)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}

func TestSandboxBuildGitAndTLS(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	for _, tool := range []string{"go", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "go.mod"), "module example.com/p\n\ngo 1.21\n")
	mustWrite(t, filepath.Join(proj, "main.go"), "package main\n\nfunc main() { println(\"hi\") }\n")
	s := sandboxSession(t, proj)
	if out, exit := runIn(t, s, "git init -q . && git status --short"); exit != 0 {
		t.Fatalf("git status: %d %q", exit, out)
	}
	if out, exit := runIn(t, s, "GOFLAGS=-mod=mod GOTOOLCHAIN=local go build -o /tmp/p ./... && /tmp/p"); exit != 0 {
		t.Fatalf("go build: %d %q", exit, out)
	}

	// An HTTPS request by name to a local server: the name needs the resolver
	// config and the certificate needs the CA store.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// A subject is needed: OpenSSL builds reject a certificate with an empty
	// issuer name ("couldn't get X509-issuer name"). It is a CA so that it can
	// be trusted as its own anchor.
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls-ok") }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	defer srv.Close()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	if out, exit := runIn(t, s, "curl -sS -m 10 --cacert /dev/null https://localhost:1/ 2>&1; getent hosts localhost"); !strings.Contains(out, "localhost") && !strings.Contains(out, "::1") && exit != 0 {
		t.Errorf("name resolution: %d %q", exit, out)
	}
	// Trust the test server's certificate by file inside the proj directory.
	cert := filepath.Join(proj, "ca.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}
	u := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	if out, exit := runIn(t, s, "curl -sS -m 10 --cacert ca.pem "+u); exit != 0 || !strings.Contains(out, "tls-ok") {
		t.Errorf("https by name: %d %q", exit, out)
	}
}

// A tool can be on PATH outside the box and not run inside it (gh behind a
// version manager's shim, 2026-12-05): the prompt must list only what runs
// where the commands run, and say how the box behaves.
func TestSandboxPromptListsOnlyToolsThatRunInTheBox(t *testing.T) {
	sandboxed(t, Sandbox{})
	// Made-up names: a real gh or redline elsewhere on the host's PATH may
	// well run in the box.
	old := knownTools
	t.Cleanup(func() { knownTools = old })
	knownTools = []struct{ name, what string }{{"sa-outside", "x"}, {"sa-inside", "y"}}
	cwd := evalOr(t.TempDir())
	// Explicitly under /tmp, which is private in the box, whatever TMPDIR is.
	outside, err := os.MkdirTemp("/tmp", "sa-outside")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(outside) })
	outside = evalOr(outside)
	script := "#!/bin/sh\necho 1.0\n"
	mustWrite(t, filepath.Join(outside, "sa-outside"), script)
	mustWrite(t, filepath.Join(cwd, "bin", "sa-inside"), script)
	for _, p := range []string{filepath.Join(outside, "sa-outside"), filepath.Join(cwd, "bin", "sa-inside")} {
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", outside+string(os.PathListSeparator)+filepath.Join(cwd, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_KEY", "k")
	s := sandboxSession(t, cwd)
	if strings.Contains(s.Meta.System, "\n- sa-outside: ") {
		t.Errorf("sa-outside does not run in the box but the prompt lists it")
	}
	if !strings.Contains(s.Meta.System, "\n- sa-inside: ") {
		t.Errorf("sa-inside runs in the box but the prompt does not list it:\n%s", s.Meta.System)
	}
	if !strings.Contains(s.Meta.System, sandboxRules) {
		t.Errorf("the prompt does not state the sandbox's rules")
	}
	DisableSandbox()
	plain := sandboxSession(t, cwd)
	if !strings.Contains(plain.Meta.System, "\n- sa-outside: ") || strings.Contains(plain.Meta.System, sandboxRules) {
		t.Errorf("without a sandbox the prompt should list sa-outside and no sandbox rules:\n%s", plain.Meta.System)
	}
}

// The kept agents' sockets are out of reach of boxed commands and jobs.
func TestSandboxAgentsDirIsEmpty(t *testing.T) {
	sandboxed(t, Sandbox{})
	cwd := evalOr(t.TempDir())
	s := sandboxSession(t, cwd)
	mustWrite(t, filepath.Join(AgentsDir(), "1.sock"), "x")
	cmd := "ls -A " + AgentsDir() + " | wc -l"
	out, exit := runIn(t, s, cmd)
	if exit != 0 || !strings.HasPrefix(strings.TrimSpace(out), "0\n") {
		t.Errorf("command sees the agents directory: %q (exit %d)", out, exit)
	}
	jb := box4(t, s, false)
	out, exit, _ = runBash(context.Background(), cmd, s.Meta.Cwd, "", jb, 20,
		os.Environ(), filepath.Join(s.Dir, "out", "j.log"), nil, nil, nil)
	jb.close()
	if exit != 0 || !strings.HasPrefix(strings.TrimSpace(out), "0\n") {
		t.Errorf("job sees the agents directory: %q (exit %d)", out, exit)
	}
	if _, err := os.Stat(filepath.Join(AgentsDir(), "1.sock")); err != nil {
		t.Errorf("the agent's own file is gone: %v", err)
	}
}

// With two live sessions, a boxed command reaches its own session's helper
// socket and cannot connect to the other's; a job's box does the same.
func TestSandboxKeepsOtherSessionsHelperSocketsOut(t *testing.T) {
	sandboxed(t, Sandbox{})
	a := sandboxSession(t, evalOr(t.TempDir()))
	b := sandboxSession(t, evalOr(t.TempDir()))
	for _, s := range []*Session{a, b} {
		s.ensureHelpers()
		if s.socket == "" {
			t.Fatalf("no helper socket: %s", s.noHelpers)
		}
		t.Cleanup(s.Close)
	}
	probe := func(sessionRW bool, from, to *Session) (string, int) {
		bx := box4(t, from, sessionRW)
		defer bx.close()
		cmd := "ls -A " + filepath.Dir(from.socket) + "; test -S " + from.socket + " && echo own-socket; test -e " + to.socket + " && echo other-visible"
		out, exit, _ := runBash(context.Background(), cmd, from.Meta.Cwd, "", bx, 20,
			os.Environ(), filepath.Join(from.Dir, "out", "p.log"), nil, nil, nil)
		return out, exit
	}
	for name, sessionRW := range map[string]bool{"command": true, "job": false} {
		out, _ := probe(sessionRW, a, b)
		if strings.Contains(out, "other-visible") || !strings.Contains(out, "own-socket") {
			t.Errorf("%s: %q", name, out)
		}
	}
	// The own socket answers from inside the box.
	script := filepath.Join(a.Dir, "dial.py")
	mustWrite(t, script, "import socket,sys\ns=socket.socket(socket.AF_UNIX)\ns.connect(sys.argv[1])\ns.sendall(b'{\"kind\":\"about\"}\\n')\nprint(s.makefile().readline()[:20])\n")
	if _, err := exec.LookPath("python3"); err == nil {
		own := func(from *Session, to string) (string, int) {
			bx := box4(t, from, true)
			defer bx.close()
			out, exit, _ := runBash(context.Background(), "python3 "+script+" "+to, from.Meta.Cwd, "", bx, 20,
				os.Environ(), filepath.Join(from.Dir, "out", "q.log"), nil, nil, nil)
			return out, exit
		}
		if out, exit := own(a, a.socket); exit != 0 || !strings.Contains(out, "stdout") {
			t.Errorf("own socket from the box: %q (exit %d)", out, exit)
		}
		if out, exit := own(a, b.socket); exit == 0 {
			t.Errorf("the other session's socket answered: %q", out)
		}
	}
}

// dialScript is a program that sends `about` to the socket named by its
// argument and prints the start of the answer.
func dialScript(t *testing.T, dir string) string {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is needed to connect to a socket")
	}
	script := filepath.Join(dir, "dial.py")
	mustWrite(t, script, "import socket,sys\ns=socket.socket(socket.AF_UNIX)\ns.connect(sys.argv[1])\ns.sendall(b'{\"kind\":\"about\"}\\n')\nprint(s.makefile().readline()[:20])\n")
	return script
}

// A long state path sends the helper sockets to the fallback folder, which
// may be inside a directory the box sees (TMPDIR in a session's working
// directory). Another session's socket there is still out of reach.
func TestSandboxFallbackHelperSocketsAreEmptyInTheBox(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	shared, err := os.MkdirTemp("/tmp", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shared) })
	shared = evalOr(shared)
	t.Setenv("TMPDIR", shared)
	t.Setenv("STUDIO_AGENT_HOME", filepath.Join(home, strings.Repeat("x", 90)))
	a := sandboxSession(t, shared)
	b := sandboxSession(t, evalOr(t.TempDir()))
	for _, s := range []*Session{a, b} {
		s.ensureHelpers()
		if s.socket == "" {
			t.Fatalf("no helper socket: %s", s.noHelpers)
		}
		if filepath.Dir(s.socket) != evalOr(FallbackHelpersDir()) {
			t.Fatalf("socket %s is not in the fallback folder", s.socket)
		}
		t.Cleanup(s.Close)
	}
	script := dialScript(t, a.Dir)
	for name, sessionRW := range map[string]bool{"command": true, "job": false} {
		run := func(cmd string) (string, int) {
			bx := box4(t, a, sessionRW)
			defer bx.close()
			out, exit, _ := runBash(context.Background(), cmd, a.Meta.Cwd, "", bx, 20,
				os.Environ(), filepath.Join(a.Dir, "out", "f.log"), nil, nil, nil)
			return out, exit
		}
		if out, _ := run("test -e " + b.socket + " && echo other-visible; ls -A " + filepath.Dir(a.socket)); strings.Contains(out, "other-visible") || strings.Contains(out, filepath.Base(b.socket)) {
			t.Errorf("%s sees the other session's socket: %q", name, out)
		}
		if out, exit := run("python3 " + script + " " + b.socket); exit == 0 {
			t.Errorf("%s: the other session's socket answered: %q", name, out)
		}
		if out, exit := run("python3 " + script + " " + a.socket); exit != 0 || !strings.Contains(out, "stdout") {
			t.Errorf("%s: own socket: %q (exit %d)", name, out, exit)
		}
	}
}

// The fallback path is emptied in a box only when it is a real directory. A
// link, a file or a missing temporary directory there must not cover the
// working folder or stop the command.
func TestSandboxLeavesAnUnusableFallbackPathAlone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(cwd, fallback string) (tmpdir string)
	}{
		{"link to the working folder", func(cwd, fb string) string {
			tmp := evalOr(t.TempDir())
			if err := os.Symlink(cwd, filepath.Join(tmp, filepath.Base(fb))); err != nil {
				t.Fatal(err)
			}
			return tmp
		}},
		{"plain file, temporary directory is the working folder", func(cwd, fb string) string {
			mustWrite(t, filepath.Join(cwd, filepath.Base(fb)), "x")
			return cwd
		}},
		{"temporary directory does not exist", func(cwd, fb string) string {
			return "/usr/studio-agent-no-such-dir/tmp"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sandboxed(t, Sandbox{})
			cwd := evalOr(t.TempDir())
			mustWrite(t, filepath.Join(cwd, "file.txt"), "data")
			s := sandboxSession(t, cwd)
			base := filepath.Base(FallbackHelpersDir())
			t.Setenv("TMPDIR", tc.setup(cwd, base))
			for name, sessionRW := range map[string]bool{"command": true, "job": false} {
				bx := box4(t, s, sessionRW)
				out, exit, _ := runBash(context.Background(), "cat file.txt && echo more > new.txt && cat new.txt", cwd, "", bx, 20,
					os.Environ(), filepath.Join(s.Dir, "out", "h.log"), nil, nil, nil)
				bx.close()
				if exit != 0 || !strings.Contains(out, "data") || !strings.Contains(out, "more") {
					t.Errorf("%s: %q (exit %d)", name, out, exit)
				}
			}
		})
	}
}

// A helper socket file that is gone does not stop commands, only the helpers.
func TestSandboxRunsWithoutItsSocketFile(t *testing.T) {
	sandboxed(t, Sandbox{})
	s := sandboxSession(t, evalOr(t.TempDir()))
	s.ensureHelpers()
	if s.socket == "" {
		t.Fatalf("no helper socket: %s", s.noHelpers)
	}
	t.Cleanup(s.Close)
	if err := os.Remove(s.socket); err != nil {
		t.Fatal(err)
	}
	for name, sessionRW := range map[string]bool{"command": true, "job": false} {
		bx := box4(t, s, sessionRW)
		out, exit, _ := runBash(context.Background(), "echo hi", s.Meta.Cwd, "", bx, 20,
			os.Environ(), filepath.Join(s.Dir, "out", "g.log"), nil, nil, nil)
		bx.close()
		if exit != 0 || !strings.Contains(out, "hi") {
			t.Errorf("%s: %q (exit %d)", name, out, exit)
		}
	}
}
