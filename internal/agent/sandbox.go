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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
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
	return probeBwrap(path)
})

// probeBwrap makes a box with the bwrap at path, first without and then with a
// mount given as an open fd. Every command's box needs the second, which bwrap
// has from 0.10.0 (and 0.6.3), so one without it is refused here and not at
// each command.
func probeBwrap(path string) error {
	args := append(baseArgs(), "--", "true")
	if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("bwrap cannot create a sandbox here: %v: %s", err, strings.TrimSpace(string(out)))
	}
	b := &box{args: baseArgs()}
	defer b.close()
	for _, ro := range []bool{false, true} {
		if err := b.bind("/usr", ro); err != nil {
			return fmt.Errorf("the sandbox cannot open its mounts here: %w", err)
		}
	}
	argv := append(b.prefix(), "true")
	cmd := exec.Command(path, argv[1:]...)
	b.attach(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("bwrap cannot mount an open directory (--bind-fd, --ro-bind-fd), which --sandbox needs; bubblewrap 0.10.0 or later has it: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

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
	if data, err := readFileIn(parentDir, "meta.json"); err == nil {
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

// sandboxSystemDirs are the only directories of the host the box mounts
// (read-only, each when it exists), besides /proc, /dev and a private /tmp.
// Everything else at the top level is absent unless bound back on purpose.
// Tests change it.
var sandboxSystemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/etc", "/opt", "/nix"}

// sandboxMaskRoots are the mounted directories walked for files that "other"
// cannot read, which are masked in the box. Tests change it.
var sandboxMaskRoots = []string{"/etc", "/opt"}

// inSystemMount reports whether the box mounts p already, as one of the
// system directories (or /proc, /dev, /tmp).
func inSystemMount(p string) bool {
	for _, d := range append([]string{"/proc", "/dev", "/tmp"}, sandboxSystemDirs...) {
		if within(p, d) {
			return true
		}
	}
	return false
}

// maskSet are the paths inside a walked root that other users could not read.
type maskSet struct {
	files, dirs []string
	unreadable  bool // the root itself could not be listed
}

var (
	maskMu    sync.Mutex
	maskCache = map[string]*maskSet{}
)

// permissionMasks walks root once per process (the answer is cached) and
// lists what a user who is neither the owner nor in the group could not read:
// a file without the other-read bit, a directory without other-read and
// other-execute (or one that cannot be listed). It does not descend into a
// masked directory and does not follow links.
func permissionMasks(root string) *maskSet {
	maskMu.Lock()
	defer maskMu.Unlock()
	if ms, ok := maskCache[root]; ok {
		return ms
	}
	ms := &maskSet{}
	if !walkMasks(root, "", ms) {
		// Not cached: a root that could not be listed is tried again.
		ms.unreadable = true
		return ms
	}
	maskCache[root] = ms
	return ms
}

// walkMasks lists dir (root joined with rel) and reports whether it could.
func walkMasks(root, rel string, ms *maskSet) bool {
	entries, err := os.ReadDir(filepath.Join(root, rel))
	if err != nil {
		return false
	}
	for _, e := range entries {
		r := filepath.Join(rel, e.Name())
		full := filepath.Join(root, r)
		fi, err := os.Lstat(full)
		if err != nil {
			continue
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			// The target is judged where it lives, if it is mounted at all.
		case fi.IsDir():
			if fi.Mode().Perm()&0o005 != 0o005 || !walkMasks(root, r, ms) {
				ms.dirs = append(ms.dirs, full)
			}
		default:
			if fi.Mode().Perm()&0o004 == 0 {
				ms.files = append(ms.files, full)
			}
		}
	}
	return true
}

// baseArgs are the bwrap arguments that need no paths of the session: the
// allowlisted system directories read-only with what other users could not
// read masked, /dev, /proc, a private /tmp, its own PID namespace, dies with
// the agent, and no controlling terminal (so it cannot push keystrokes into
// the user's shell with TIOCSTI).
// The network namespace is left shared.
func baseArgs() []string {
	args := []string{"--dev", "/dev", "--proc", "/proc", "--tmpfs", "/tmp"}
	mounted := map[string]bool{}
	for _, d := range sandboxSystemDirs {
		fi, err := os.Lstat(d)
		if err != nil {
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			// A link such as /bin -> usr/bin stays a link when it points into
			// another mounted directory.
			if link, err := os.Readlink(d); err == nil {
				t := link
				if !filepath.IsAbs(t) {
					t = filepath.Join(filepath.Dir(d), t)
				}
				if t = filepath.Clean(t); t != d && slices.ContainsFunc(sandboxSystemDirs, func(o string) bool { return o != d && within(t, o) }) {
					args = append(args, "--symlink", link, d)
					continue
				}
			}
		}
		if slices.Contains(sandboxMaskRoots, d) && permissionMasks(evalOr(d)).unreadable {
			continue // cannot tell what is in it: leave it out
		}
		args = append(args, "--ro-bind", d, d)
		mounted[d] = true
	}
	for _, root := range sandboxMaskRoots {
		if !mounted[root] {
			continue
		}
		ms := permissionMasks(evalOr(root))
		base := evalOr(root)
		for _, f := range ms.files {
			// A file that is gone, or no longer a file, cannot be masked.
			if fi, err := os.Lstat(f); err == nil && !fi.IsDir() {
				args = append(args, "--ro-bind", "/dev/null", filepath.Join(root, strings.TrimPrefix(f, base)))
			}
		}
		for _, d := range ms.dirs {
			if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
				m := filepath.Join(root, strings.TrimPrefix(d, base))
				// Not remounted read-only: a working directory or a
				// --sandbox-rw/ro path below it is bound later, and bwrap
				// must be able to create the mount point inside.
				args = append(args, "--tmpfs", m)
			}
		}
	}
	args = append(args, resolvArgs()...)
	return append(args, "--unshare-pid", "--die-with-parent", "--new-session")
}

// resolvArgs make /etc/resolv.conf work when it is a link out of the mounted
// directories (into /run, say): the links are recreated and the file they end
// in is bound read-only, when other users can read it.
func resolvArgs() []string {
	const conf = "/etc/resolv.conf"
	if !slices.Contains(sandboxSystemDirs, "/etc") {
		return nil
	}
	var args []string
	cur := conf
	for i := 0; i < 10; i++ {
		fi, err := os.Lstat(cur)
		if err != nil {
			return nil
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			break
		}
		link, err := os.Readlink(cur)
		if err != nil {
			return nil
		}
		next := link
		if !filepath.IsAbs(next) {
			next = filepath.Join(filepath.Dir(cur), next)
		}
		next = filepath.Clean(next)
		if cur != conf && !inSystemMount(cur) {
			args = append(args, "--symlink", link, cur)
		}
		cur = next
	}
	real, err := filepath.EvalSymlinks(conf)
	if err != nil || inSystemMount(real) {
		return args
	}
	if fi, err := os.Stat(real); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o004 == 0 {
		return nil
	}
	return append(args, "--ro-bind", real, real)
}

// box is a planned bwrap invocation: its arguments and the files opened for
// the --bind-fd/--ro-bind-fd mounts. Every path a command can reach is opened
// here without following a symlink (openat2 RESOLVE_NO_SYMLINKS) and handed to
// bwrap as an open fd, so a command that swaps a path for a link after the box
// is planned cannot redirect a mount. Binding by name would let bwrap resolve
// the path at mount time, which a parallel command can race (see
// TestSandboxParallelSwapCannotRedirectAMount).
type box struct {
	args  []string
	files []*os.File
}

// prefix is the command line that starts a boxed command: bwrap and its
// arguments, to which the command itself is appended. It is nil when commands
// are not boxed.
func (b *box) prefix() []string {
	if b == nil {
		return nil
	}
	return append([]string{"bwrap"}, append(slices.Clone(b.args), "--")...)
}

// attach makes the child inherit the opened files, at the fd numbers the
// arguments name: exec gives ExtraFiles[i] the child fd 3+i, which is how each
// --bind-fd was numbered.
func (b *box) attach(cmd *exec.Cmd) {
	if b != nil {
		cmd.ExtraFiles = append(cmd.ExtraFiles, b.files...)
	}
}

// close drops the parent's copies of the opened files. The child keeps its
// own, so a caller that starts the command itself closes these once it has.
// A caller that hands the command on (GitCommand) leaves them to be closed
// when the command is collected: cmd.ExtraFiles keeps them open until then.
func (b *box) close() {
	if b == nil {
		return
	}
	for _, f := range b.files {
		_ = f.Close()
	}
	b.files = nil
}

func (b *box) add(args ...string) { b.args = append(b.args, args...) }

// bind opens path without following any symlink and adds a bind that names the
// open fd. It fails when a part of path is a link or path is gone, which in a
// writable or required mount means a command is racing the box: the caller
// then refuses to run rather than mount the wrong place.
func (b *box) bind(path string, ro bool) error {
	f, err := openNoSymlinks(path)
	if err != nil {
		return err
	}
	flag := "--bind-fd"
	if ro {
		flag = "--ro-bind-fd"
	}
	b.add(flag, strconv.Itoa(3+len(b.files)), path)
	b.files = append(b.files, f)
	return nil
}

// bindTry is bind that leaves the mount out, rather than failing, when the
// path cannot be opened without following a link: a command may have put a
// link there (a git config or the helper socket), and the command still runs
// in the box without that one mount.
func (b *box) bindTry(path string, ro bool) { _ = b.bind(path, ro) }

// openNoSymlinks opens path as an O_PATH fd, refusing if any component is a
// symlink.
func openNoSymlinks(path string) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, &os.PathError{Op: "openat2", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// sandboxBox is the box for a command the model runs; jobBox is the box for a
// background job, whose own session directory is read-only (a job's box is set
// up while the session goes on and the turn may save meta.json then). Each
// returns nil with no error when commands are not boxed, and a nil box with an
// error when the box is on but a path could not be opened safely.
func (s *Session) sandboxBox() (*box, error) { return s.openBox(true) }
func (s *Session) jobBox() (*box, error)     { return s.openBox(false) }

func (s *Session) openBox(sessionRW bool) (*box, error) {
	sb := currentSandbox()
	if sb == nil {
		return nil, nil
	}
	b := &box{args: baseArgs()}
	home, _ := os.UserHomeDir()
	if home != "" {
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		b.add("--tmpfs", home)
	}
	var ro, rw []string
	// Toolchains and the agent's binary outside the mounted system
	// directories, read-only, so they still work.
	ro = append(ro, toolDirs(home, commandPath())...)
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
	if realDir(filepath.Join(cwd, ".git")) {
		rw = append(rw, filepath.Join(cwd, ".git"))
	}
	// The state directory is read-only except this session's own directory:
	// another session's meta.json, or a new session, could name a directory
	// that a later load binds writable.
	ro = append(ro, evalOr(Home()))
	// Skill directories under home, so the model can read the SKILL.md files.
	for _, d := range s.Meta.SkillDirs {
		if d = evalOr(d); home != "" && within(d, home) && !within(d, cwd) {
			ro = append(ro, d)
		}
	}
	// A skill folder that is a link: its target too, when it is under home.
	for _, sk := range s.Meta.Skills {
		if d := evalOr(filepath.Dir(sk.Path)); home != "" && within(d, home) && !within(d, cwd) {
			ro = append(ro, d)
		}
	}
	if sessionRW {
		rw = append(rw, evalOr(s.Dir))
	} else {
		ro = append(ro, evalOr(s.Dir))
	}
	rw = append(rw, sb.RW...)
	// The session's meta.json holds the working directory the next turn binds
	// writable, so a command must not rewrite it.
	var roFiles []string
	if m := filepath.Join(evalOr(s.Dir), "meta.json"); sessionRW && fileExists(m) {
		roFiles = append(roFiles, m)
	}
	// Undo acts on its records outside the box. The directory is made here so
	// that a command cannot make it first; a link in its place is not kept.
	if sessionRW {
		u := filepath.Join(evalOr(s.Dir), undoDir)
		if fi, err := os.Lstat(u); err == nil && !fi.IsDir() {
			_ = os.Remove(u)
		}
		_ = os.MkdirAll(u, 0o700)
		roFiles = append(roFiles, u)
	}
	roFiles = append(roFiles, gitConfigPaths(cwd, common, gitDir)...)

	fail := func(err error) (*box, error) {
		b.close()
		return nil, fmt.Errorf("--sandbox: a path could not be opened safely (a command may be racing the box): %w", err)
	}
	// The directories between a writable root and a mount inside it: a command
	// could rename one, and the next box would mount at a place where
	// something else is. A mount point cannot be renamed, so each is bound
	// over itself. These and the writable and required read-only mounts must
	// all open without following a link.
	above := dirsAbove(rw, slices.Concat(rw, roFiles, sb.RO, sb.Hide))
	for _, d := range ro {
		if err := b.bind(d, true); err != nil {
			return fail(err)
		}
	}
	for _, d := range rw {
		if err := b.bind(d, false); err != nil {
			return fail(err)
		}
	}
	for _, d := range above {
		if err := b.bind(d, false); err != nil {
			return fail(err)
		}
	}
	for _, d := range sb.RO {
		if err := b.bind(d, true); err != nil {
			return fail(err)
		}
	}
	// git config and hooks, meta.json and the undo directory: a link a command
	// put in place is left as it is, so git still runs in the box.
	for _, d := range roFiles {
		b.bindTry(d, true)
	}
	// The kept agents' sockets: a connection to one makes the connecting
	// command the agent's client, which a read-only mount does not stop. The
	// folder is emptied in the box, always, since a job may outlive a detach.
	_ = os.MkdirAll(AgentsDir(), 0o700)
	b.add("--tmpfs", evalOr(AgentsDir()), "--remount-ro", evalOr(AgentsDir()))
	// The helper sockets of all sessions share one directory (and, for a long
	// path, a second in the temporary directory), emptied here as the agents'
	// is; only this session's own socket is bound back, for jobs and
	// sub-agents as well as commands. The bind is -try: a socket file that is
	// gone must not stop the command, only its helpers.
	_ = os.MkdirAll(HelpersDir(), 0o700)
	hdirs := []string{evalOr(HelpersDir())}
	if d, ok := fallbackBoxDir(); ok {
		hdirs = append(hdirs, d)
	}
	for _, d := range hdirs {
		b.add("--tmpfs", d)
	}
	if s.socket != "" {
		b.bindTry(s.socket, false)
	}
	for _, d := range hdirs {
		b.add("--remount-ro", d)
	}
	// Last, so nothing above can uncover a hidden path. The MCP sign-in tokens
	// sit in the state directory, mounted read-only above: empty them always.
	// The directories above each hide are bound (dirsAbove), so a hide path
	// cannot be redirected by a swap; the mounts themselves are by name.
	_ = os.MkdirAll(oauthDir(), 0o700)
	hide := append([]string{evalOr(oauthDir())}, sb.Hide...)
	for _, h := range hide {
		if fi, err := os.Stat(h); err == nil && !fi.IsDir() {
			// Not /dev/null: a device cannot be opened on the nodev tmpfs
			// that home and /tmp are in the box.
			b.add("--ro-bind", emptyFile(), h)
		} else {
			b.add("--tmpfs", h, "--remount-ro", h)
		}
	}
	// The directory as the box sees it: the symlink-resolved one, since home
	// is an empty tmpfs where the unresolved path may not exist.
	b.add("--chdir", cwd)
	return b, nil
}

// dirsAbove are the directories between a writable directory and a path inside
// it that has a mount of its own, outermost first. A command could rename one
// of them, and the next box would then mount at a path where something else
// is: a hidden file would show at its new place, or a link would lead the
// mount to another directory. A mount point cannot be renamed, so each is
// bound over itself.
func dirsAbove(writable, mounts []string) []string {
	var out []string
	for _, m := range mounts {
		for d := filepath.Dir(m); d != "/" && d != "."; d = filepath.Dir(d) {
			inside := slices.ContainsFunc(writable, func(w string) bool { return d != w && within(d, w) })
			if inside && !slices.Contains(writable, d) && realDir(d) {
				out = append(out, d)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// realDir reports whether p is a directory and not a link to one.
func realDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

// fallbackBoxDir is the fallback helpers folder when a box should empty it:
// only a real directory (never a link, a file or a missing path, which a
// tmpfs mount could redirect onto the project or make bwrap fail). A real
// directory is emptied even when ensureFallbackDir refuses it. A missing one
// is made, so a session started later cannot show its sockets to a running
// command, but only in a temporary directory that is a real directory owned
// by the user or sticky.
func fallbackBoxDir() (string, bool) {
	d := FallbackHelpersDir()
	fi, err := os.Lstat(d)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", false
		}
		ti, terr := os.Lstat(os.TempDir())
		if terr != nil || !ti.IsDir() {
			return "", false
		}
		owned := false
		if st, ok := ti.Sys().(*syscall.Stat_t); ok {
			owned = int(st.Uid) == os.Getuid()
		}
		if !owned && ti.Mode()&os.ModeSticky == 0 {
			return "", false
		}
		_ = os.Mkdir(d, 0o700)
		if fi, err = os.Lstat(d); err != nil {
			return "", false
		}
	}
	if !fi.IsDir() {
		return "", false
	}
	return evalOr(d), true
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
// does not exist yet cannot be protected. A link is left out: a command may have
// made it, and binding it would follow it.
func gitConfigPaths(cwd, common, gitDir string) []string {
	var out []string
	dotGit := filepath.Join(cwd, ".git")
	if fi, err := os.Lstat(dotGit); err == nil {
		if fi.IsDir() {
			out = append(out, gitProtectedIn(dotGit)...)
		} else if fi.Mode().IsRegular() {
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
		if fi, err := os.Lstat(filepath.Join(gitDir, name)); err == nil && fi.Mode()&os.ModeSymlink == 0 {
			out = append(out, filepath.Join(gitDir, name))
		}
	}
	return out
}

// sandboxTools are the commands whose directories outside the system ones are bound back,
// besides the tools the prompt names and the agent's own directory.
var sandboxTools = []string{"go", "gofmt", "node", "npm", "npx"}

// toolDirs are the directories, anywhere that the box does not mount already
// (and not home or above it), that hold Go, Node, the tools the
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
		if d != "/" && d != home && !inSystemMount(d) && (home == "" || !within(home, d)) && !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	if d := agentDir(); d != "" {
		add(d)
	}
	for _, name := range names {
		for _, dir := range filepath.SplitList(path) {
			if !filepath.IsAbs(dir) { // bwrap needs absolute paths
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
				// Not when that is a directory like ~/.local or /srv, which
				// holds more than the tool.
				if up := filepath.Dir(d); filepath.Base(d) == "bin" && filepath.Dir(up) != home && filepath.Dir(up) != "/" && up != "/" {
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

// sandboxRules is the line that tells the model how its commands are boxed.
const sandboxRules = "Your commands run in a sandbox: only this working directory (and the session directory) can be written and what is written elsewhere is lost; /tmp is private to each command and emptied after it, so keep files you need later in the working directory; the home directory is empty apart from the toolchains."

// fitPromptToSandbox makes a system prompt true for boxed commands: it drops
// the line of each known tool that does not run inside the box (a tool can be
// on PATH outside and still fail inside, as gh behind a version manager's
// shim did), and adds the box's rules. Without a sandbox the prompt is
// returned as it is.
func (s *Session) fitPromptToSandbox(prompt string) string {
	bx, err := s.sandboxBox()
	if err == nil && bx == nil {
		return prompt // commands are not boxed
	}
	var listed []string
	for _, t := range knownTools {
		if strings.Contains(prompt, "\n- "+t.name+": ") {
			listed = append(listed, t.name)
		}
	}
	if len(listed) > 0 && err == nil {
		works := map[string]bool{}
		// The box binds the session directory, which a new session has not made yet.
		_ = os.MkdirAll(s.Dir, 0o700)
		if dir, err := os.MkdirTemp("", "studio-agent-probe"); err == nil {
			defer os.RemoveAll(dir)
			probe := "for t in " + strings.Join(listed, " ") + "; do \"$t\" --version >/dev/null 2>&1 && echo \"works:$t\"; done"
			out, _, _ := runBash(context.Background(), probe, s.Meta.Cwd, agentDir(), bx, 20, s.env(), filepath.Join(dir, "probe.log"), nil, nil, nil)
			bx.close()
			for _, line := range strings.Split(out, "\n") {
				if name, ok := strings.CutPrefix(strings.TrimSpace(line), "works:"); ok {
					works[name] = true
				}
			}
		}
		for _, t := range knownTools {
			if !works[t.name] {
				prompt = strings.Replace(prompt, "\n- "+t.name+": "+t.what, "", 1)
			}
		}
	}
	return prompt + "\n\n" + sandboxRules
}
