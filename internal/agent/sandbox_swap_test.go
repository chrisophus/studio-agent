package agent

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// A bound path with a link in it, which a command can put there after the box
// was planned, must stop the command and not be followed.
func TestSandboxRefusesALinkedComponent(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "x", "y", "keep"), "x")
	mustWrite(t, filepath.Join(home, "other", "y", "secret"), "HIDDEN")
	if err := EnableSandbox(Sandbox{RW: []string{filepath.Join(proj, "x", "y")}}); err != nil {
		t.Fatal(err)
	}
	s := sandboxSession(t, proj)
	if out, exit := runIn(t, s, "cat x/y/keep"); exit != 0 {
		t.Fatalf("without a link: %s", out)
	}
	if err := os.Rename(filepath.Join(proj, "x"), filepath.Join(proj, "was")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "other"), filepath.Join(proj, "x")); err != nil {
		t.Fatal(err)
	}
	out, exit := runIn(t, s, "echo ran; cat x/y/secret")
	if exit == 0 || strings.Contains(out, "ran\n") || strings.Contains(out, "HIDDEN") || !strings.Contains(out, "did not run") {
		t.Errorf("with a link: exit %d, %s", exit, out)
	}
}

// swapScript exchanges .git/worktrees with a link to ../.. and back, over and
// over, for ten seconds, and prints how often it managed to.
const swapScript = `
import ctypes, os, sys, time
os.chdir(sys.argv[1])
libc = ctypes.CDLL(None, use_errno=True)
os.symlink("../..", "link")
def swap():
    return libc.renameat2(-100, b"worktrees", -100, b"link", 2) == 0
end, n = time.time() + 10, 0
while time.time() < end:
    if swap():
        n += 1
        time.sleep(0.0005)
        while not swap(): pass
    time.sleep(0.002)
print("swaps=%d" % n)
`

// A session in the main checkout may rename .git/worktrees, which a session in
// a linked worktree binds a directory below. Its command swaps it for a link to
// ../.. while the other session's boxes are set up. A bind by name followed the
// link at mount time and put the main checkout, writable, in the worktree's box.
func TestSandboxParallelSwapCannotRedirectAMount(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	for _, tool := range []string{"git", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	main := filepath.Join(home, "app")
	wt := filepath.Join(home, "trees", "app")
	mustWrite(t, filepath.Join(main, ".env"), "HIDDEN")
	gitIn(t, main, "init", "-q")
	gitIn(t, main, "commit", "-q", "--allow-empty", "-m", "first")
	gitIn(t, main, "worktree", "add", "-q", wt)
	mustWrite(t, filepath.Join(main, "swap.py"), swapScript)
	attacker, victim := sandboxSession(t, main), sandboxSession(t, wt)

	run := func(s *Session, command, log string) (string, int) {
		out, exit, _ := runBash(context.Background(), command, s.Meta.Cwd, "", s.sandboxBox(), 40,
			os.Environ(), filepath.Join(s.Dir, "out", log), nil, nil, nil)
		return out, exit
	}
	app := filepath.Join(main, ".git", "worktrees", "app")
	read := "cat " + app + "/.env; echo PLANTED > " + app + "/planted; true"
	var leaked atomic.Bool
	var ran atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				out, exit := run(victim, read, "v"+strconv.Itoa(w)+".log")
				if exit == 0 {
					ran.Add(1)
				}
				if strings.Contains(out, "HIDDEN") {
					leaked.Store(true)
				}
			}
		}()
	}
	out, _ := run(attacker, "python3 swap.py "+filepath.Join(main, ".git"), "a.log")
	close(stop)
	wg.Wait()
	t.Logf("attacker: %s; victim commands that ran: %d", strings.TrimSpace(out), ran.Load())
	if !strings.Contains(out, "swaps=") || strings.Contains(out, "swaps=0") || ran.Load() == 0 {
		t.Fatalf("the race did not happen: %q, %d ran", out, ran.Load())
	}
	if leaked.Load() {
		t.Error("a box read the main checkout")
	}
	if _, err := os.Stat(filepath.Join(main, "planted")); err == nil {
		t.Error("a box wrote into the main checkout")
	}
}

// The helper socket stays in the box when the state directory is reached
// through a link, although no link is followed when a mount is opened.
func TestSandboxKeepsTheHelperSocketOfALinkedHome(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	mustWrite(t, filepath.Join(home, "real", "helpers", "keep"), "")
	link := filepath.Join(home, "link")
	if err := os.Symlink(filepath.Join(home, "real"), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_HOME", link)
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	s.socket = filepath.Join(link, "helpers", "s.sock")
	l, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Skip(err) // the temporary directory's path is too long for a socket
	}
	defer l.Close()
	if out, exit := runIn(t, s, "test -S "+s.socket); exit != 0 {
		t.Errorf("the socket is not in the box: %s", out)
	}
}
