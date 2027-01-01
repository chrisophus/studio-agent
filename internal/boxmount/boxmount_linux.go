package boxmount

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// stages are where the helper may mount its tmpfs, in its own mount namespace;
// the first that exists is used, since inside another sandbox /sys may be
// missing. Nothing bwrap is given by name lies below any of them.
var stages = []string{"/sys", "/dev/shm", "/mnt", "/media", "/srv"}

func findStage() (string, error) {
	for _, d := range stages {
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
			return d, nil
		}
	}
	return "", fmt.Errorf("none of %s exists to build the mounts on", strings.Join(stages, ", "))
}

// Attach starts cmd, whose arguments begin with Argv's, in the namespaces the
// helper needs. It keeps what cmd.SysProcAttr already holds. The helper maps
// its own user and group (mapSelf): the agent makes itself non-dumpable to keep
// its keys, its new child is so too until it execs, and only root may write
// the maps of such a process, so Go's UidMappings fail there.
func Attach(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	a := cmd.SysProcAttr
	a.Cloneflags |= syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS
	a.AmbientCaps = []uintptr{unix.CAP_SYS_ADMIN}
}

// mapSelf maps the user and group of the plan, the agent's own, to themselves
// in the helper's new user namespace.
func mapSelf(uid, gid int) error {
	for _, w := range []struct{ file, text string }{
		{"uid_map", fmt.Sprintf("%d %d 1", uid, uid)},
		{"setgroups", "deny"},
		{"gid_map", fmt.Sprintf("%d %d 1", gid, gid)},
	} {
		if err := os.WriteFile("/proc/self/"+w.file, []byte(w.text), 0); err != nil {
			return err
		}
	}
	return nil
}

// init runs the helper in any binary that has this package, tests too.
func init() {
	if len(os.Args) < 3 || os.Args[1] != marker {
		return
	}
	runtime.LockOSThread()
	err := run(os.Args[2], os.Args[3:])
	fmt.Fprintf(os.Stderr, "the sandbox could not be set up safely, so the command did not run (another command may be changing its paths; try again): %v\n", err)
	os.Exit(125)
}

func run(planJSON string, command []string) error {
	var p plan
	if err := json.Unmarshal([]byte(planJSON), &p); err != nil {
		return err
	}
	if err := mapSelf(p.UID, p.GID); err != nil {
		return fmt.Errorf("mapping the user: %w", err)
	}
	for i := range p.Ops {
		p.Ops[i].Dest = clean(p.Ops[i].Dest)
	}
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_SLAVE, ""); err != nil {
		return fmt.Errorf("making mounts private: %w", err)
	}
	stage, err := findStage()
	if err != nil {
		return err
	}
	if err := build(stage, p.Ops); err != nil {
		return err
	}
	argv := append([]string{"bwrap"}, p.Before...)
	for _, d := range tops(p.Ops) {
		// A Try bind that was left out has nothing to bind.
		if _, err := os.Lstat(stage + d); err == nil {
			argv = append(argv, "--bind", stage+d, d)
		}
	}
	argv = append(argv, p.After...)
	argv = append(append(argv, "--"), command...)
	// bwrap refuses to start with capabilities it did not expect.
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return fmt.Errorf("dropping capabilities: %w", err)
	}
	return fmt.Errorf("starting %s: %w", p.Bwrap, unix.Exec(p.Bwrap, argv, os.Environ()))
}

// build makes the mount tree of ops below stage.
func build(stage string, ops []Op) error {
	// Every source is opened first, by its name on the host.
	trees := make([]int, len(ops))
	files := make([]bool, len(ops))
	for i, o := range ops {
		trees[i] = -1
		switch o.Kind {
		case "bind":
			t, file, err := cloneTree(o.Src, o.RO)
			if o.Try && (errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP)) {
				continue
			}
			if err != nil {
				return fmt.Errorf("opening %s: %w", o.Src, err)
			}
			trees[i], files[i] = t, file
		case "tmpfs":
			t, err := newTmpfs()
			if err != nil {
				return fmt.Errorf("making a tmpfs for %s: %w", o.Dest, err)
			}
			trees[i] = t
		}
	}
	top, err := newTmpfs()
	if err != nil {
		return fmt.Errorf("making the private tmpfs: %w", err)
	}
	at, err := unix.Open(stage, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	if err := attach(top, at); err != nil {
		return fmt.Errorf("mounting on %s: %w", stage, err)
	}
	for i, o := range ops {
		if o.Kind == "ro" {
			if j := slices.IndexFunc(ops, func(p Op) bool { return p.Kind == "tmpfs" && p.Dest == o.Dest }); j >= 0 {
				if err := setAttr(trees[j], unix.MOUNT_ATTR_RDONLY, 0); err != nil {
					return fmt.Errorf("making %s read-only: %w", o.Dest, err)
				}
			}
			continue
		}
		if trees[i] < 0 {
			continue
		}
		d, err := mountPoint(top, o.Dest, files[i])
		if err != nil {
			return fmt.Errorf("the mount point %s: %w", o.Dest, err)
		}
		if err := attach(trees[i], d); err != nil {
			return fmt.Errorf("mounting %s: %w", o.Dest, err)
		}
		_ = unix.Close(d)
	}
	return nil
}

func attach(tree, at int) error {
	return unix.MoveMount(tree, "", at, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH)
}

func setAttr(fd int, set uint64, flags uint) error {
	return unix.MountSetattr(fd, "", unix.AT_EMPTY_PATH|flags, &unix.MountAttr{Attr_set: set})
}

// cloneTree is a detached copy of the mounts at path, opened without following
// a link in any part of it.
func cloneTree(path string, ro bool) (tree int, file bool, err error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return -1, false, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return -1, false, err
	}
	tree, err = unix.OpenTree(fd, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH|unix.AT_RECURSIVE)
	if err != nil {
		return -1, false, fmt.Errorf("open_tree: %w", err)
	}
	set := uint64(unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV)
	if ro {
		set |= unix.MOUNT_ATTR_RDONLY
	}
	if err := setAttr(tree, set, unix.AT_RECURSIVE); err != nil {
		return -1, false, fmt.Errorf("mount_setattr: %w", err)
	}
	return tree, st.Mode&unix.S_IFMT != unix.S_IFDIR, nil
}

func newTmpfs() (int, error) {
	fs, err := unix.Fsopen("tmpfs", unix.FSOPEN_CLOEXEC)
	if err != nil {
		return -1, err
	}
	defer unix.Close(fs)
	if err := unix.FsconfigSetString(fs, "mode", "0755"); err != nil {
		return -1, err
	}
	if err := unix.FsconfigCreate(fs); err != nil {
		return -1, err
	}
	return unix.Fsmount(fs, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV)
}

// mountPoint opens dest below root one part at a time, following no link, and
// makes what is missing.
func mountPoint(root int, dest string, file bool) (int, error) {
	at, err := unix.FcntlInt(uintptr(root), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	parts := strings.Split(strings.TrimPrefix(filepath.Clean(dest), "/"), "/")
	for i, name := range parts {
		how := &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS}
		next, err := unix.Openat2(at, name, how)
		if errors.Is(err, unix.ENOENT) {
			if file && i == len(parts)-1 {
				var f int
				if f, err = unix.Openat(at, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_CLOEXEC, 0o644); err == nil {
					_ = unix.Close(f)
				}
			} else {
				err = unix.Mkdirat(at, name, 0o755)
			}
			if err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(at)
				return -1, err
			}
			next, err = unix.Openat2(at, name, how)
		}
		_ = unix.Close(at)
		if err != nil {
			return -1, err
		}
		at = next
	}
	return at, nil
}

// tops are the destinations that lie inside no other: the ones bwrap binds,
// each with all that is mounted below it.
func tops(ops []Op) []string {
	var out []string
	seen := map[string]bool{}
	for _, o := range ops {
		inside := seen[o.Dest]
		for _, p := range ops {
			inside = inside || p.Dest != o.Dest && strings.HasPrefix(o.Dest, strings.TrimSuffix(p.Dest, "/")+"/")
		}
		if !inside {
			seen[o.Dest] = true
			out = append(out, o.Dest)
		}
	}
	return out
}

func clean(p string) string { return filepath.Clean("/" + p) }
