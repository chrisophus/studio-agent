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
	"syscall"
	"time"

	"github.com/chrisophus/studio-agent/internal/boxmount"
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

// probeBwrap makes a box with bwrap alone, then one as commands get it, whose
// mounts need user namespaces for the agent itself and Linux 5.12.
func probeBwrap(path string) error {
	args := append(baseArgs(), "--", "true")
	if out, err := exec.Command(path, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("bwrap cannot create a sandbox here: %v: %s", err, strings.TrimSpace(string(out)))
	}
	b := &box{before: baseArgs(), ops: []boxmount.Op{{Kind: "tmpfs", Dest: "/mnt"},
		{Kind: "bind", Src: evalOr("/usr"), Dest: "/mnt/usr", RO: true}, {Kind: "ro", Dest: "/mnt"}}}
	argv := append(b.prefix(), "test", "-d", "/mnt/usr/bin")
	cmd := exec.Command(argv[0], argv[1:]...)
	b.attach(cmd)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("the sandbox's mounts cannot be made here (they need Linux 5.12 and user namespaces for studio-agent, not only for bwrap): %v: %s", err, strings.TrimSpace(string(out)))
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
// sub-agent runs outside the box with its working directory writable. It returns
// the directory with links resolved, which is the one that was checked.
func checkSubCwd(parentDir, cwd string) (string, error) {
	sb := currentSandbox()
	if sb == nil {
		return cwd, nil
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	abs = evalOr(abs)
	var parent string
	if data, err := readFileIn(parentDir, "meta.json"); err == nil {
		var m Meta
		if json.Unmarshal(data, &m) == nil {
			if parent = evalOr(m.Cwd); m.Box != nil {
				parent = m.Box.Cwd
			}
		}
	}
	allowed := sb.RW
	if parent != "" {
		allowed = append([]string{parent}, allowed...)
	}
	for _, d := range allowed {
		if within(abs, d) {
			return abs, nil
		}
	}
	return "", fmt.Errorf("--sandbox: a sub-agent may work only inside the session's working directory or a --sandbox-rw directory, not %s", abs)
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

// box is a planned box: bwrap's arguments and the mounts of the paths that
// commands may write, which boxmount places so that no command can redirect
// one by swapping a directory for a link while the box is set up.
type box struct {
	before, after []string
	ops           []boxmount.Op
}

// prefix is the command line that starts a boxed command, to which the command
// itself is appended. It is nil when commands are not boxed.
func (b *box) prefix() []string {
	if b == nil {
		return nil
	}
	return boxmount.Argv(b.before, b.ops, b.after)
}

// attach prepares cmd, made from prefix, to start the box. It adds to
// cmd.SysProcAttr, so it comes after that is set.
func (b *box) attach(cmd *exec.Cmd) {
	if b != nil {
		boxmount.Attach(cmd)
	}
}

func (b *box) bind(path string, ro bool) {
	b.ops = append(b.ops, boxmount.Op{Kind: "bind", Src: path, Dest: path, RO: ro})
}
func (b *box) tmpfs(path string)    { b.ops = append(b.ops, boxmount.Op{Kind: "tmpfs", Dest: path}) }
func (b *box) readOnly(path string) { b.ops = append(b.ops, boxmount.Op{Kind: "ro", Dest: path}) }

// sandboxBox is the box of a command, nil when commands are not boxed.
func (s *Session) sandboxBox() *box { return s.openBox(true) }

// jobBox is sandboxBox for a background job, whose box gets the
// session directory read-only as a whole. A job's box is set up while the
// session goes on (the turn that started it may end and save meta.json
// then), and binding meta.json over itself races with that save, which
// replaces the file. A job writes its log through the agent, not the box.
func (s *Session) jobBox() *box { return s.openBox(false) }

func (s *Session) openBox(sessionRW bool) *box {
	sb := currentSandbox()
	if sb == nil {
		return nil
	}
	b := &box{before: baseArgs()}
	home, _ := os.UserHomeDir()
	if home != "" {
		if real, err := filepath.EvalSymlinks(home); err == nil {
			home = real
		}
		b.tmpfs(home)
	}
	var ro, rw []string
	// Toolchains and the agent's binary outside the mounted system
	// directories, read-only, so they still work.
	// Not those found through a directory commands can write: a link there
	// could name any directory.
	paths := s.boxPaths()
	cwd := paths.Cwd
	ro = append(ro, toolDirs(home, pathOutside(commandPath(), append([]string{cwd}, sb.RW...)))...)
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
	// One that is gone, or a link by now, is left out.
	for _, d := range paths.Skills {
		if home != "" && within(d, home) && !within(d, cwd) {
			b.ops = append(b.ops, boxmount.Op{Kind: "bind", Src: d, Dest: d, RO: true, Try: true})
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
	for _, d := range ro {
		b.bind(d, true)
	}
	for _, d := range rw {
		b.bind(d, false)
	}
	// The directories between a writable root and a mount inside it: a command
	// could rename one, and the next box would mount at a place where
	// something else is. A mount point cannot be renamed, so each is bound
	// over itself.
	for _, d := range dirsAbove(rw, slices.Concat(rw, roFiles, sb.RO, sb.Hide)) {
		b.bind(d, false)
	}
	for _, d := range append(roFiles, sb.RO...) {
		b.bind(d, true)
	}
	// The kept agents' sockets: a connection to one makes the connecting
	// command the agent's client, which a read-only mount does not stop. The
	// folder is emptied in the box, always, since a job may outlive a detach.
	_ = os.MkdirAll(AgentsDir(), 0o700)
	b.tmpfs(evalOr(AgentsDir()))
	b.readOnly(evalOr(AgentsDir()))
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
		b.tmpfs(d)
	}
	if s.socket != "" {
		// Its directory may be reached through a link (a linked home), and
		// commands cannot write there: resolve it, and keep the name that
		// commands are given. A missing file costs only the helpers.
		src := filepath.Join(evalOr(filepath.Dir(s.socket)), filepath.Base(s.socket))
		b.ops = append(b.ops, boxmount.Op{Kind: "bind", Src: src, Dest: s.socket, Try: true})
	}
	for _, d := range hdirs {
		b.readOnly(d)
	}
	// Last, so nothing above can uncover a hidden path. The MCP sign-in tokens
	// sit in the state directory, mounted read-only above: empty them always.
	_ = os.MkdirAll(oauthDir(), 0o700)
	hide := append([]string{evalOr(oauthDir())}, sb.Hide...)
	for _, h := range hide {
		if fi, err := os.Stat(h); err == nil && !fi.IsDir() {
			// Not /dev/null: a device cannot be opened on the nodev tmpfs
			// that home and /tmp are in the box.
			b.ops = append(b.ops, boxmount.Op{Kind: "bind", Src: emptyFile(), Dest: h, RO: true})
		} else {
			b.tmpfs(h)
			b.readOnly(h)
		}
	}
	// The directory as the box sees it: the symlink-resolved one, since home
	// is an empty tmpfs where the unresolved path may not exist.
	b.after = []string{"--chdir", cwd}
	return b
}

// boxPaths are the working directory and the skill folders with links resolved,
// found once, when the session is created, and kept in meta.json, which
// commands cannot write. Commands can write the paths themselves, so resolving
// them for each box would open whatever a command linked there.
type boxPaths struct {
	Cwd    string   `json:"cwd"`
	Skills []string `json:"skills,omitempty"`
}

// newBoxPaths resolves m's paths. Skills inside the working directory that
// lead out of it are kept only with projectLinks: a command may have made the
// link before a sub-agent starts, or before a session of an earlier version is
// loaded.
func newBoxPaths(m Meta, projectLinks bool) *boxPaths {
	p := &boxPaths{Cwd: evalOr(m.Cwd)}
	add := func(d string) {
		if real := evalOr(d); (projectLinks || !within(d, m.Cwd) && !within(d, p.Cwd)) && !slices.Contains(p.Skills, real) {
			p.Skills = append(p.Skills, real)
		}
	}
	for _, d := range m.SkillDirs {
		add(d)
	}
	for _, sk := range m.Skills { // a skill folder may be a link of its own
		add(filepath.Dir(sk.Path))
	}
	return p
}

func (s *Session) boxPaths() *boxPaths {
	if s.Meta.Box != nil {
		return s.Meta.Box
	}
	return newBoxPaths(s.Meta, false)
}

// pathOutside is the search path without the entries inside dirs.
func pathOutside(path string, dirs []string) string {
	var out []string
	for _, p := range filepath.SplitList(path) {
		if !slices.ContainsFunc(dirs, func(d string) bool { return within(p, d) || within(evalOr(p), d) }) {
			out = append(out, p)
		}
	}
	return strings.Join(out, string(os.PathListSeparator))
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
const sandboxRules = "Your commands run in a sandbox: only this working directory, the session directory, the git directory of a git worktree and any directory opened with --sandbox-rw can be written (git's config and hooks are read-only), and what is written elsewhere is lost; /tmp is private to each command and emptied after it, so keep files you need later in the working directory; the home directory is empty apart from the toolchains."

// fitPromptToSandbox makes a system prompt true for boxed commands: it drops
// the line of each known tool that does not run inside the box (a tool can be
// on PATH outside and still fail inside, as gh behind a version manager's
// shim did), and adds the box's rules. Without a sandbox the prompt is
// returned as it is.
func (s *Session) fitPromptToSandbox(prompt string) string {
	bx := s.sandboxBox()
	if bx == nil {
		return prompt
	}
	var listed []string
	for _, t := range knownTools {
		if strings.Contains(prompt, "\n- "+t.name+": ") {
			listed = append(listed, t.name)
		}
	}
	if len(listed) > 0 {
		works := map[string]bool{}
		// The box binds the session directory, which a new session has not made yet.
		_ = os.MkdirAll(s.Dir, 0o700)
		if dir, err := os.MkdirTemp("", "studio-agent-probe"); err == nil {
			defer os.RemoveAll(dir)
			probe := "for t in " + strings.Join(listed, " ") + "; do \"$t\" --version >/dev/null 2>&1 && echo \"works:$t\"; done"
			out, _, _ := runBash(context.Background(), probe, s.Meta.Cwd, agentDir(), bx, 20, s.env(), filepath.Join(dir, "probe.log"), nil, nil, nil)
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
