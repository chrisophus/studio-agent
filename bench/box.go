package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// box is the bubblewrap sandbox one run's agent and check run in. Every file
// outside the run's directory is read-only there, /tmp is the run's own, and
// other processes cannot be seen or signalled. The network is the host's. The
// whole agent is in the box, where its own --sandbox would box each command:
// files in /tmp and background jobs last from one command to the next, as
// they do for an agent without a sandbox.
//
// A nil box starts commands without a sandbox.
type box struct {
	dir string // the run's directory
}

// tmp is the run's /tmp, and cache its Go build cache, since the user's own
// cannot be written.
func (b *box) tmp() string   { return filepath.Join(b.dir, "tmp") }
func (b *box) cache() string { return filepath.Join(b.dir, "cache") }

// args is bwrap's arguments. The reveal paths stay readable also when they
// lie in a directory the box replaces.
func (b *box) args(cwd string, reveal ...string) []string {
	args := []string{"--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc",
		// Sockets in /run reach programs outside the box that can write
		// anywhere, such as Docker and the user's systemd.
		"--tmpfs", "/run", "--bind", b.tmp(), "/tmp"}
	if real, err := filepath.EvalSymlinks("/etc/resolv.conf"); err == nil {
		reveal = append(reveal, real)
	}
	for _, p := range reveal {
		if strings.HasPrefix(p, "/tmp/") || strings.HasPrefix(p, "/run/") {
			args = append(args, "--ro-bind", p, p)
		}
	}
	return append(args, "--bind", b.dir, b.dir, "--chdir", cwd,
		"--setenv", "TMPDIR", "/tmp", "--setenv", "GOTMPDIR", "/tmp", "--setenv", "GOCACHE", b.cache(),
		"--unshare-pid", "--unshare-ipc", "--die-with-parent", "--new-session", "--")
}

// command is argv in the box, or as it is when b is nil.
func (b *box) command(ctx context.Context, cwd string, env, reveal []string, argv ...string) *exec.Cmd {
	if b != nil {
		argv = append(append([]string{"bwrap"}, b.args(cwd, reveal...)...), argv...)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = cwd, env
	return cmd
}

// warm fills the Go build cache with what the starting repository needs, so
// that compiling the standard library does not count as the agent's time. It
// compiles into seed, which the runs of one bench command share and no agent
// or check can write, and copies that. A repository that does not build yet
// warms what it can.
func (b *box) warm(ctx context.Context, work, seed string) {
	if _, err := os.Stat(filepath.Join(work, "go.mod")); b == nil || err != nil {
		return
	}
	cmd := exec.CommandContext(ctx, "bash", "-c", `go vet ./...; go test -run '^$' ./...; cp -a --reflink=auto "$GOCACHE/." "$1"`, "warm", b.cache())
	cmd.Dir, cmd.Env = work, append(baseEnv(), "GOCACHE="+seed)
	_ = cmd.Run()
}

// stop asks the program cmd started to end. A signal to bwrap would kill it
// at once, so in a box the signal goes to the program itself: the first child
// of the box's init, which is bwrap's child.
func (b *box) stop(cmd *exec.Cmd) error {
	if b != nil {
		if init := firstChild(cmd.Process.Pid); init > 0 {
			if pid := firstChild(init); pid > 0 {
				return syscall.Kill(pid, syscall.SIGTERM)
			}
		}
	}
	return cmd.Process.Signal(syscall.SIGTERM)
}

// firstChild is the oldest child of a single-threaded process, 0 for none.
func firstChild(pid int) int {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", pid, pid))
	first, _, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	child, _ := strconv.Atoi(first)
	return child
}

// checkBox makes a box once, so that a machine that cannot is told before
// any run starts.
func checkBox(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "studio-agent-bench-box-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	b := &box{dir: dir}
	if err := os.Mkdir(b.tmp(), 0o755); err != nil {
		return err
	}
	out, err := b.command(ctx, dir, os.Environ(), nil, "true").CombinedOutput()
	if err == nil {
		return nil
	}
	why := err.Error()
	if s := strings.TrimSpace(string(out)); s != "" {
		why = s
	}
	return errors.New("the agent and the checks run in a bubblewrap sandbox (Linux only), which cannot be made here: " + why +
		"\n-no-sandbox runs them without one, free to change or delete any file you can")
}

// moduleRoot is the directory of the Go module that holds dir, or dir itself
// when there is none.
func moduleRoot(dir string) string {
	for d := dir; d != filepath.Dir(d); d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
	}
	return dir
}
