package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// A session's browser is a headless Chromium the agent process starts before
// the first command that runs a browser tool (or on `studio-agent browser`)
// and keeps until the session closes. A command
// cannot keep one itself: with --sandbox each command's box, and everything
// started in it, ends with the command. The browser runs in a box of its own
// with the same rules as a command's, so it reads and writes only what a
// command could; the boxes share the network, so commands reach it on
// 127.0.0.1. Once it runs, every command's environment names it, and the
// browser tools connect to it instead of starting their own.

// browserNames are the Chromium executables looked for on PATH, in order.
var browserNames = []string{"chromium", "chromium-browser", "google-chrome-stable", "google-chrome"}

// BrowserEnv names the session's browser for commands: its DevTools address,
// such as http://127.0.0.1:41233.
const BrowserEnv = "STUDIO_AGENT_BROWSER"

// browserTools are the commands that use the session's browser once their
// environment names it. A command that runs one starts the browser first.
var browserTools = regexp.MustCompile(`(^|[^\w.-])(agent-browser|chrome-devtools-axi)($|[^\w.-])`)

// browserFor starts the session's browser before a reply's commands when one
// of them runs a browser tool. A browser that does not start is reported, and
// the commands run anyway: the tool then starts a browser of its own.
//
// It returns a note for the model when the browser it started replaces one that
// died: the page the agent had open is gone.
func (s *Session) browserFor(ctx context.Context, calls []llm.ToolCall, ev Events) string {
	if s.browserURL() != "" || !slices.ContainsFunc(calls, func(c llm.ToolCall) bool {
		return c.Bad == "" && browserTools.MatchString(c.Command)
	}) || findBrowser(commandPath()) == "" {
		return ""
	}
	_, started, was, err := s.startBrowser(ctx)
	f := map[string]any{"started": started, "auto": true}
	if was != "" {
		f["previous_exit"] = was
	}
	if err != nil {
		f["error"] = err.Error()
		if ev.Thought != nil {
			ev.Thought(fmt.Sprintf("The session's browser did not start: %v\n", err))
		}
	}
	s.mcpEvent("browser", f)
	if started && was != "" {
		return restartNote(was)
	}
	return ""
}

// restartNote tells the model that its browser was started again.
func restartNote(was string) string {
	return fmt.Sprintf("[harness] The session's browser had exited (%s) and was started again. Its profile is kept, so cookies and sign-ins that Chromium saved are still there, but the page you had open is gone: open it again and check where you are.", was)
}

// browserStartWait is how long a starting browser has to say its port.
var browserStartWait = 20 * time.Second

type sessionBrowser struct {
	cmd  *exec.Cmd
	url  string
	done chan struct{}
	exit string // how it ended, set before done closes
}

// findBrowser is the first Chromium on path, or "".
func findBrowser(path string) string {
	for _, n := range browserNames {
		for _, dir := range filepath.SplitList(path) {
			if dir == "" {
				continue
			}
			p := filepath.Join(dir, n)
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
				return p
			}
		}
	}
	return ""
}

// playwrightDefault is where the studio's shared Playwright browsers live. A
// variable so a test on a host that has them can point it elsewhere.
var playwrightDefault = "/opt/ms-playwright"

// playwrightRoots are the directories searched for a Playwright Chromium:
// PLAYWRIGHT_BROWSERS_PATH, then the shared default.
func playwrightRoots() []string {
	var roots []string
	if p := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); p != "" {
		roots = append(roots, p)
	}
	if !slices.Contains(roots, playwrightDefault) {
		roots = append(roots, playwrightDefault)
	}
	return roots
}

// findPlaywrightBrowser is the newest-revision chromium-*/chrome-linux*/chrome
// in the first of roots that has one, or "".
func findPlaywrightBrowser(roots []string) string {
	for _, root := range roots {
		matches, _ := filepath.Glob(filepath.Join(root, "chromium-*", "chrome-linux*", "chrome"))
		rev := func(p string) int {
			d := filepath.Base(filepath.Dir(filepath.Dir(p)))
			n, _ := strconv.Atoi(strings.TrimPrefix(d, "chromium-"))
			return n
		}
		slices.SortFunc(matches, func(a, b string) int {
			if c := rev(b) - rev(a); c != 0 {
				return c
			}
			return strings.Compare(b, a)
		})
		for _, p := range matches {
			if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
				return p
			}
		}
	}
	return ""
}

// browserEnv are the variables that point commands and the browser tools at
// the session's browser at url.
func browserEnv(url string) []string {
	return []string{
		BrowserEnv + "=" + url,
		"AGENT_BROWSER_CDP=" + url,
		"CHROME_DEVTOOLS_AXI_BROWSER_URL=" + url,
	}
}

// browserURL is the running browser's address, or "".
func (s *Session) browserURL() string {
	s.browserMu.Lock()
	defer s.browserMu.Unlock()
	if s.browser == nil {
		return ""
	}
	select {
	case <-s.browser.done:
		return ""
	default:
		return s.browser.url
	}
}

// runBrowser answers `studio-agent browser`: it starts the session's browser
// unless it already runs, and says where it is and how to use it.
func (s *Session) runBrowser(ctx context.Context) HelperResult {
	url, started, was, err := s.startBrowser(ctx)
	f := map[string]any{"started": started}
	if was != "" {
		f["previous_exit"] = was
	}
	if err != nil {
		f["error"] = err.Error()
	}
	s.mcpEvent("browser", f)
	if err != nil {
		return HelperResult{Error: err.Error()}
	}
	verb := "already running"
	if started {
		verb = "started"
	}
	note := ""
	if started && was != "" {
		note = restartNote(was) + "\n"
	}
	return HelperResult{Stdout: fmt.Sprintf(`%sbrowser: %s (headless Chromium, %s; it lasts the session)
Commands from the next one on have %s, AGENT_BROWSER_CDP and CHROME_DEVTOOLS_AXI_BROWSER_URL set to it, so agent-browser and chrome-devtools-axi use it.
In this same command, pass it yourself: agent-browser --cdp %s open <url>
`, note, url, verb, BrowserEnv, url)}
}

// ensureBrowser starts the session's browser unless it runs, and returns its
// address and whether this call started it.
func (s *Session) ensureBrowser(ctx context.Context) (string, bool, error) {
	url, started, _, err := s.startBrowser(ctx)
	return url, started, err
}

// startBrowser is ensureBrowser that also says how the browser it replaces
// ended ("exit status 1", "signal: killed"), or "" when none died.
func (s *Session) startBrowser(ctx context.Context) (url string, started bool, was string, err error) {
	// Before the lock, which env takes too.
	env := s.env()
	s.browserMu.Lock()
	defer s.browserMu.Unlock()
	if b := s.browser; b != nil {
		select {
		case <-b.done:
			// It died: start another. Anything it left running may hold the
			// profile, so end that first.
			s.browserExited = b.exit
			s.browser = nil
			stopBrowser(b)
		default:
			return b.url, false, "", nil
		}
	}
	was = s.browserExited
	url, started, err = s.launchBrowser(ctx, env)
	if err == nil {
		s.browserExited = ""
	}
	return url, started, was, err
}

func (s *Session) launchBrowser(ctx context.Context, env []string) (string, bool, error) {
	bin := findBrowser(commandPath())
	if bin == "" {
		roots := playwrightRoots()
		if bin = findPlaywrightBrowser(roots); bin == "" {
			return "", false, fmt.Errorf("no Chromium on PATH (looked for %s) or in %s (looked for chromium-*/chrome-linux*/chrome)",
				strings.Join(browserNames, ", "), strings.Join(roots, ", "))
		}
	}
	dir := filepath.Join(s.Dir, "browser")
	// The profile stays across a relaunch, with the sign-ins in it. Only what a
	// dead browser leaves that would stop a new one (Singleton*) or give its
	// old address (DevToolsActivePort) goes.
	if err := prepareProfile(s.Dir); err != nil {
		return "", false, err
	}
	bx := s.sandboxBox()
	argv := append(bx.prefix(), bin,
		"--headless=new",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir="+dir,
		"--no-first-run",
		"--no-default-browser-check",
		"about:blank",
	)
	log, err := createFile(s.Dir, "browser.log", 0o600)
	if err != nil {
		return "", false, err
	}
	defer log.Close()
	// Not ctx: the browser outlives the command that asked for it.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = s.Meta.Cwd
	cmd.Env = env
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	bx.attach(cmd)
	if err := cmd.Start(); err != nil {
		return "", false, fmt.Errorf("starting %s: %w", bin, err)
	}
	b := &sessionBrowser{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		b.exit = cmd.ProcessState.String()
		close(b.done)
	}()
	port, err := waitDevToolsPort(ctx, dir, b.done)
	if err != nil {
		stopBrowser(b)
		if b.exit != "" {
			err = fmt.Errorf("%w; it ended with %s", err, b.exit)
		}
		return "", false, fmt.Errorf("%w (its output is in %s)", err, filepath.Join(s.Dir, "browser.log"))
	}
	b.url = "http://127.0.0.1:" + strconv.Itoa(port)
	s.browser = b
	return b.url, true, nil
}

// prepareProfile makes sure the session's browser profile is a real directory
// and clears the stale files from it. Commands in the sandbox can write the
// session directory, so "browser" may have been swapped for a link; it is
// replaced, not followed.
func prepareProfile(sessionDir string) error {
	root, err := os.OpenRoot(sessionDir)
	if err != nil {
		return err
	}
	defer root.Close()
	if fi, err := root.Lstat("browser"); err == nil && !fi.IsDir() {
		if err := root.RemoveAll("browser"); err != nil {
			return err
		}
	}
	if err := root.Mkdir("browser", 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	removeStaleProfileFiles(sessionDir)
	return nil
}

// removeStaleProfileFiles removes from the browser profile in sessionDir what
// a browser that died leaves: its port, and the lock files (Singleton*) that
// make a new Chromium on the profile hand over to the old one or refuse to
// start. It works through os.Root handles, so a link swapped in for the
// profile, or for a file in it, is not followed out of the session directory.
func removeStaleProfileFiles(sessionDir string) {
	root, err := os.OpenRoot(sessionDir)
	if err != nil {
		return
	}
	defer root.Close()
	prof, err := root.OpenRoot("browser")
	if err != nil {
		return
	}
	defer prof.Close()
	_ = prof.Remove("DevToolsActivePort")
	old, _ := fs.Glob(prof.FS(), "Singleton*")
	for _, name := range old {
		_ = prof.Remove(name)
	}
}

// waitDevToolsPort reads the port Chromium writes to the first line of
// DevToolsActivePort once it listens.
func waitDevToolsPort(ctx context.Context, dir string, died <-chan struct{}) (int, error) {
	deadline := time.After(browserStartWait)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if f, err := openIn(dir, "DevToolsActivePort"); err == nil {
			line, _ := bufio.NewReader(f).ReadString('\n')
			f.Close()
			if p, err := strconv.Atoi(strings.TrimSpace(line)); err == nil && p > 0 {
				return p, nil
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-died:
			return 0, errors.New("the browser exited as it started")
		case <-deadline:
			return 0, fmt.Errorf("the browser gave no DevTools port within %s", browserStartWait)
		case <-tick.C:
		}
	}
}

// stopBrowser ends the browser and everything it started, and waits until
// none of them is left. The leader (the sandbox, or Chromium itself) can exit
// before its children do, and they may still be writing the profile.
func stopBrowser(b *sessionBrowser) {
	pgid := b.cmd.Process.Pid
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
	}
	// Whatever is left of the group, leader or not, is killed now. With
	// --sandbox the browser's own processes are in the box's PID namespace
	// (--unshare-pid, and --new-session gives them a session of their own,
	// outside this group); the kernel kills them all when the box's init
	// exits, which is before the leader (bwrap) does, so waiting for the
	// leader covers them.
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	<-b.done
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(-pgid, 0); err == syscall.ESRCH {
			return
		}
	}
}

// closeBrowser ends the session's browser, if it runs.
func (s *Session) closeBrowser() {
	s.browserMu.Lock()
	b := s.browser
	s.browser = nil
	s.browserMu.Unlock()
	if b != nil {
		stopBrowser(b)
	}
}
