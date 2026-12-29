package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A path whose parent a command swapped for a symlink after the box was
// planned must not be opened by following that link. openBox opens every
// bound path with openat2 and RESOLVE_NO_SYMLINKS, so a linked component makes
// it refuse to build the box rather than mount the wrong place.
func TestSandboxOpenBoxRefusesALinkedComponent(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	nested := filepath.Join(proj, "x", "y")
	mustWrite(t, filepath.Join(nested, "keep"), "x")
	if err := EnableSandbox(Sandbox{RW: []string{nested}}); err != nil {
		t.Fatal(err)
	}
	s := sandboxSession(t, proj)
	// The box builds while x is a real directory.
	if b, err := s.openBox(true); err != nil {
		t.Fatalf("a box with no swap should build: %v", err)
	} else {
		b.close()
	}
	// A command swaps x for a link to the home directory. The next box binds
	// proj/x/y (and the directory above it): opening either must refuse.
	if err := os.Rename(filepath.Join(proj, "x"), filepath.Join(proj, "x_real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(proj, "x")); err != nil {
		t.Fatal(err)
	}
	b, err := s.openBox(true)
	if err == nil {
		b.close()
		t.Fatal("openBox followed a swapped-in symlink instead of refusing")
	}
}

// A parallel command swaps a directory above a bound git path for a symlink to
// ../.. while another command's box is set up. Before the fd-based binds a
// name-based bind let bwrap follow the swap at mount time, exposing the main
// checkout (read and write). Now the box opens each path up front with no
// symlinks, so the swap cannot redirect a mount.
func TestSandboxParallelSwapCannotRedirectAMount(t *testing.T) {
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
	s.cfg.MaxParallel = 8
	gitW := filepath.Join(main, ".git", "worktrees")
	var leaked atomic.Bool
	stop := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		backup := filepath.Join(main, ".git", "w_bak")
		for {
			select {
			case <-stop:
				_ = os.Remove(gitW)
				if _, err := os.Stat(backup); err == nil {
					_ = os.Rename(backup, gitW)
				}
				return
			default:
			}
			if os.Rename(gitW, backup) == nil {
				_ = os.Symlink("../..", gitW)
				_ = os.Remove(gitW)
				_ = os.Rename(backup, gitW)
			}
		}
	}()

	appViaGitDir := filepath.Join(gitW, "app")
	read := "cat " + filepath.Join(appViaGitDir, ".env") + " 2>/dev/null; echo PLANTED > " + filepath.Join(appViaGitDir, "planted") + " 2>/dev/null; true"
	for w := 0; w < 7; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				bx, err := s.sandboxBox()
				if err != nil {
					continue // a bind refused the swapped path: the fix working
				}
				out, _, _ := runBash(context.Background(), read, s.Meta.Cwd, "", bx, 20,
					os.Environ(), filepath.Join(s.Dir, "out", "p.log"), nil, nil, nil)
				bx.close()
				if strings.Contains(out, "HIDDEN") {
					leaked.Store(true)
				}
			}
		}()
	}
	time.Sleep(10 * time.Second)
	close(stop)
	wg.Wait()
	if leaked.Load() {
		t.Fatal("a victim box read the main checkout across the swap race")
	}
	if _, err := os.Stat(filepath.Join(main, "planted")); err == nil {
		t.Fatal("a victim box wrote into the main checkout across the swap race")
	}
}

// A bwrap without the fd mounts must be refused at startup, with the reason,
// and not at every command.
func TestSandboxProbeRefusesABwrapWithoutFdBinds(t *testing.T) {
	sandboxed(t, Sandbox{})
	real, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("no bwrap")
	}
	if err := probeBwrap(real); err != nil {
		t.Fatalf("the installed bwrap: %v", err)
	}
	for _, flag := range []string{"--bind-fd", "--ro-bind-fd"} {
		old := filepath.Join(t.TempDir(), "bwrap")
		script := "#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = " + flag + " ] && { echo \"bwrap: Unknown option " + flag + "\" >&2; exit 1; }; done\nexec " + real + " \"$@\"\n"
		if err := os.WriteFile(old, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		err := probeBwrap(old)
		if err == nil || !strings.Contains(err.Error(), "0.10.0") || !strings.Contains(err.Error(), "Unknown option "+flag) {
			t.Errorf("without %s: %v", flag, err)
		}
	}
}
