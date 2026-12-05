package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Sandbox says how the model's commands are boxed with bubblewrap. Only
// commands are boxed: the agent process stays outside, with its keys and its
// network.
type Sandbox struct {
	// RW are directories commands may write, besides the session's working
	// directory, the git common directory and the agent's state directory.
	RW []string
	// RO are directories bound read-only on top of everything else.
	RO []string
	// Hide are paths a command cannot read: a directory shows as an empty
	// one, a file as an empty read-only file. They are bound last, over
	// everything else.
	Hide []string
}

var (
	sandboxMu sync.Mutex
	sandbox   *Sandbox
)

// bwrapProbe is run once per process to learn whether bwrap can make a
// sandbox here (it cannot where user namespaces are off).
var bwrapProbe = sync.OnceValue(func() error {
	path, err := exec.LookPath("bwrap")
	if err != nil {
		return fmt.Errorf("bwrap was not found on PATH: %w", err)
	}
	args := append(baseArgs(), "--", "true")
	if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("bwrap cannot create a sandbox here: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
})

// EnableSandbox boxes the commands of every session in this process from now
// on. It fails on a system that is not Linux, when bwrap cannot make a
// sandbox here, or when a directory named in sb does not exist.
func EnableSandbox(sb Sandbox) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("--sandbox needs bubblewrap and works on Linux only, not %s", runtime.GOOS)
	}
	if err := bwrapProbe(); err != nil {
		return err
	}
	var clean Sandbox
	for _, d := range sb.RW {
		abs, err := existingPath(d, "--sandbox-rw")
		if err != nil {
			return err
		}
		clean.RW = append(clean.RW, abs)
	}
	for _, d := range sb.RO {
		abs, err := existingPath(d, "--sandbox-ro")
		if err != nil {
			return err
		}
		clean.RO = append(clean.RO, abs)
	}
	for _, d := range sb.Hide {
		abs, err := existingPath(d, "--sandbox-hide")
		if err != nil {
			return err
		}
		// The session files and the helper socket (in the state directory,
		// or a temporary one) are bound before the hides; a hide holding
		// them would empty them and break the helper commands.
		for _, need := range []string{Home(), os.TempDir()} {
			if within(evalOr(need), abs) {
				return fmt.Errorf("--sandbox-hide %s: it is or holds %s, which the sandbox needs for the session", d, need)
			}
		}
		clean.Hide = append(clean.Hide, abs)
	}
	// A hide inside another is already empty, and binding it would need a
	// mount point on a read-only tmpfs, which fails; drop it (and repeats).
	var top []string
	for i, h := range clean.Hide {
		nested := false
		for j, o := range clean.Hide {
			if i != j && within(h, o) && (h != o || j < i) {
				nested = true
				break
			}
		}
		if !nested {
			top = append(top, h)
		}
	}
	clean.Hide = top
	sandboxMu.Lock()
	sandbox = &clean
	sandboxMu.Unlock()
	return nil
}

// DisableSandbox ends EnableSandbox. Tests use it.
func DisableSandbox() {
	sandboxMu.Lock()
	sandbox = nil
	sandboxMu.Unlock()
}

func currentSandbox() *Sandbox {
	sandboxMu.Lock()
	defer sandboxMu.Unlock()
	return sandbox
}

func existingPath(p, flag string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("%s %s: %w", flag, p, err)
	}
	return abs, nil
}

// topLevel are directories directly under / that hold the system, which a
// session must not be rooted in.
var topLevel = []string{"bin", "boot", "dev", "etc", "home", "lib", "lib32", "lib64", "libx32",
	"media", "mnt", "opt", "proc", "root", "run", "sbin", "srv", "sys", "tmp", "usr", "var"}

// checkSandboxCwd refuses a working directory that the sandbox would make
// writable too widely: /, the home directory or any directory above it, or a
// top-level system directory.
func checkSandboxCwd(cwd string) error {
	sb := currentSandbox()
	if sb == nil {
		return nil
	}
	dir := cwd
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		dir = real
	}
	dir = filepath.Clean(dir)
	if dir == "/" {
		return fmt.Errorf("--sandbox: refusing to work in /: the working directory is writable in the sandbox")
	}
	if slices.Contains(topLevel, strings.TrimPrefix(dir, "/")) {
		return fmt.Errorf("--sandbox: refusing to work in %s, a system directory: the working directory is writable in the sandbox", dir)
	}
	for _, h := range sb.Hide {
		if within(dir, h) {
			return fmt.Errorf("--sandbox: refusing to work in %s: it is inside %s, which --sandbox-hide hides", dir, h)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		if within(home, dir) {
			return fmt.Errorf("--sandbox: refusing to work in %s: it is the home directory or holds it, and would be writable in the sandbox", dir)
		}
	}
	return nil
}

// checkSubCwd refuses, in a sandbox, a sub-agent working directory that is not
// inside the working directory of the session in parentDir (or a
// --sandbox-rw directory). The request comes from a boxed command, and the
// sub-agent runs outside the box with its working directory writable.
func checkSubCwd(parentDir, cwd string) error {
	sb := currentSandbox()
	if sb == nil {
		return nil
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return err
	}
	abs = evalOr(abs)
	var parent string
	if data, err := os.ReadFile(filepath.Join(parentDir, "meta.json")); err == nil {
		var m Meta
		if json.Unmarshal(data, &m) == nil {
			parent = evalOr(m.Cwd)
		}
	}
	allowed := sb.RW
	if parent != "" {
		allowed = append([]string{parent}, allowed...)
	}
	for _, d := range allowed {
		if within(abs, d) {
			return nil
		}
	}
	return fmt.Errorf("--sandbox: a sub-agent may work only inside the session's working directory or a --sandbox-rw directory, not %s", abs)
}

// within reports whether path is dir or inside it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// baseArgs are the bwrap arguments that need no paths of the session: the
// system read-only, private /tmp, its own PID namespace, dies with the agent,
// and no controlling terminal (so it cannot push keystrokes into the user's
// shell with TIOCSTI).
// The network namespace is left shared.
func baseArgs() []string {
	return []string{"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp",
		"--unshare-pid", "--die-with-parent", "--new-session"}
}

// sandboxPrefix is the command line that starts a boxed command: bwrap and
// its arguments, to which the command itself is appended. It is nil when
// commands are not boxed.
func (s *Session) sandboxPrefix() []string {
	sb := currentSandbox()
	if sb == nil {
		return nil
	}
	args := baseArgs()
	home, _ := os.UserHomeDir()
	if home != "" {
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		args = append(args, "--tmpfs", home)
	}
	var ro, rw []string
	// Toolchains under the home directory, read-only, so they still work.
	if home != "" {
		ro = append(ro, toolDirs(home, commandPath())...)
	}
	cwd := s.Meta.Cwd
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = real
	}
	_ = os.MkdirAll(Home(), 0o700)
	rw = append(rw, cwd)
	common, gitDir := gitLinkedDirs(cwd)
	if common != "" {
		rw = append(rw, common, gitDir)
	}
	// A git directory that is a mount point of its own cannot be renamed away
	// to swap in one with another config.
	if fi, err := os.Stat(filepath.Join(cwd, ".git")); err == nil && fi.IsDir() {
		rw = append(rw, filepath.Join(cwd, ".git"))
	}
	// The state directory is read-only except this session's own directory:
	// another session's meta.json, or a new session, could name a directory
	// that a later load binds writable.
	ro = append(ro, evalOr(Home()))
	rw = append(rw, evalOr(s.Dir))
	if s.socket != "" {
		rw = append(rw, filepath.Dir(s.socket))
	}
	rw = append(rw, sb.RW...)
	// The session's meta.json holds the working directory the next turn
	// binds writable, so a command must not rewrite it.
	var roFiles []string
	if m := filepath.Join(evalOr(s.Dir), "meta.json"); fileExists(m) {
		roFiles = append(roFiles, m)
	}
	roFiles = append(roFiles, gitConfigPaths(cwd, common, gitDir)...)
	for _, d := range ro {
		args = append(args, "--ro-bind", d, d)
	}
	for _, d := range rw {
		args = append(args, "--bind", d, d)
	}
	for _, d := range append(roFiles, sb.RO...) {
		args = append(args, "--ro-bind", d, d)
	}
	// Last, so nothing above can uncover a hidden path.
	for _, h := range sb.Hide {
		if fi, err := os.Stat(h); err == nil && !fi.IsDir() {
			// Not /dev/null: a device cannot be opened on the nodev tmpfs
			// that home and /tmp are in the box.
			args = append(args, "--ro-bind", emptyFile(), h)
		} else {
			args = append(args, "--tmpfs", h, "--remount-ro", h)
		}
	}
	// The directory as the box sees it: the symlink-resolved one, since home
	// is an empty tmpfs where the unresolved path may not exist.
	args = append(args, "--chdir", cwd)
	return append([]string{"bwrap"}, append(args, "--")...)
}

// emptyFile is an empty file in the state directory, which a hidden file is
// replaced by. When it cannot be made it is /dev/null, which hides a file
// outside the box's tmpfs directories all the same.
func emptyFile() string {
	_ = os.MkdirAll(Home(), 0o700)
	p := filepath.Join(Home(), "empty")
	if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Size() == 0 {
		return evalOr(p)
	}
	if err := os.WriteFile(p, nil, 0o444); err != nil {
		return "/dev/null"
	}
	return evalOr(p)
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func evalOr(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

// gitCommonDir is the git common directory of dir when dir is a linked git
// worktree and that directory lies outside dir, or "". A command can write
// .git files in dir, so the answer is only trusted when the common directory
// points back at dir: it must hold worktrees/<name>/gitdir naming dir's .git.
// A directory a command points at without owning fails that.
func gitCommonDir(dir string) string {
	g, _ := gitLinkedDirs(dir)
	return g
}

// gitLinkedDirs is gitCommonDir and the worktree's own git directory.
func gitLinkedDirs(dir string) (common, gitDir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--git-common-dir", "--absolute-git-dir")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", ""
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		return "", ""
	}
	g, gitDir := lines[0], evalOr(lines[1])
	if !filepath.IsAbs(g) {
		g = filepath.Join(dir, g)
	}
	g = evalOr(g)
	if within(g, dir) || filepath.Dir(gitDir) != filepath.Join(g, "worktrees") {
		return "", ""
	}
	back, err := os.ReadFile(filepath.Join(gitDir, "gitdir"))
	if err != nil || evalOr(strings.TrimSpace(string(back))) != filepath.Join(dir, ".git") {
		return "", ""
	}
	return g, gitDir
}

// gitConfigPaths are the files and directories through which a command could
// make git, which the agent runs outside the box (to show a diff, say), run
// code: the config (core.fsmonitor, core.hooksPath, filters) and the hooks of
// the working directory's repository and of its common directory. They are
// bound read-only. Only those that exist are listed; a hooks directory that
// does not exist yet cannot be protected.
func gitConfigPaths(cwd, common, gitDir string) []string {
	var out []string
	dotGit := filepath.Join(cwd, ".git")
	if fi, err := os.Stat(dotGit); err == nil {
		if fi.IsDir() {
			out = append(out, gitProtectedIn(dotGit)...)
		} else {
			// A linked worktree's .git file points at its git directory.
			out = append(out, dotGit)
		}
	}
	for _, d := range []string{common, gitDir} {
		if d != "" {
			out = append(out, gitProtectedIn(d)...)
		}
	}
	return out
}

func gitProtectedIn(gitDir string) []string {
	var out []string
	for _, name := range []string{"config", "config.worktree", "hooks"} {
		if _, err := os.Stat(filepath.Join(gitDir, name)); err == nil {
			out = append(out, filepath.Join(gitDir, name))
		}
	}
	return out
}

// sandboxTools are the commands whose directories under home are bound back,
// besides the tools the prompt names and the agent's own directory.
var sandboxTools = []string{"go", "gofmt", "node", "npm", "npx"}

// toolDirs are the directories under home that hold Go, Node, the tools the
// system prompt names and the agent's own binary, found from path with links
// resolved: the directory on path, the directory of the resolved file and,
// when that is a bin directory, its parent (a toolchain's root).
func toolDirs(home, path string) []string {
	names := slices.Clone(sandboxTools)
	for _, t := range knownTools {
		names = append(names, t.name)
	}
	var dirs []string
	add := func(d string) {
		d = evalOr(d)
		if d != home && within(d, home) && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	if d := agentDir(); d != "" {
		add(d)
	}
	for _, name := range names {
		for _, dir := range filepath.SplitList(path) {
			if dir == "" {
				continue
			}
			p := filepath.Join(dir, name)
			fi, err := os.Stat(p)
			if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
				continue
			}
			add(dir)
			if real, err := filepath.EvalSymlinks(p); err == nil {
				d := filepath.Dir(real)
				add(d)
				// Not when that is a directory like ~/.local, which holds
				// more than the tool.
				if up := filepath.Dir(d); filepath.Base(d) == "bin" && filepath.Dir(up) != home {
					add(up)
				}
			}
			break
		}
	}
	// A directory inside another one that is bound already needs no mount.
	var out []string
	for _, d := range dirs {
		nested := false
		for _, o := range dirs {
			if o != d && within(d, o) {
				nested = true
			}
		}
		if !nested {
			out = append(out, d)
		}
	}
	return out
}
