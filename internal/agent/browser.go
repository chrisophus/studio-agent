package agent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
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
func (s *Session) browserFor(ctx context.Context, calls []llm.ToolCall, ev Events) {
	if s.browserURL() != "" || !slices.ContainsFunc(calls, func(c llm.ToolCall) bool {
		return c.Bad == "" && browserTools.MatchString(c.Command)
	}) || findBrowser(commandPath()) == "" {
		return
	}
	_, started, err := s.ensureBrowser(ctx)
	f := map[string]any{"started": started, "auto": true}
	if err != nil {
		f["error"] = err.Error()
		if ev.Thought != nil {
			ev.Thought(fmt.Sprintf("The session's browser did not start: %v\n", err))
		}
	}
	s.mcpEvent("browser", f)
}

// browserStartWait is how long a starting browser has to say its port.
var browserStartWait = 20 * time.Second

type sessionBrowser struct {
	cmd  *exec.Cmd
	url  string
	done chan struct{}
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
	url, started, err := s.ensureBrowser(ctx)
	f := map[string]any{"started": started}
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
	return HelperResult{Stdout: fmt.Sprintf(`browser: %s (headless Chromium, %s; it lasts the session)
Commands from the next one on have %s, AGENT_BROWSER_CDP and CHROME_DEVTOOLS_AXI_BROWSER_URL set to it, so agent-browser and chrome-devtools-axi use it.
In this same command, pass it yourself: agent-browser --cdp %s open <url>
`, url, verb, BrowserEnv, url)}
}

// ensureBrowser starts the session's browser unless it runs, and returns its
// address and whether this call started it.
func (s *Session) ensureBrowser(ctx context.Context) (string, bool, error) {
	// Before the lock, which env takes too.
	env := s.env()
	s.browserMu.Lock()
	defer s.browserMu.Unlock()
	if b := s.browser; b != nil {
		select {
		case <-b.done:
			s.browser = nil // it died: start another
		default:
			return b.url, false, nil
		}
	}
	bin := findBrowser(commandPath())
	if bin == "" {
		roots := playwrightRoots()
		if bin = findPlaywrightBrowser(roots); bin == "" {
			return "", false, fmt.Errorf("no Chromium on PATH (looked for %s) or in %s (looked for chromium-*/chrome-linux*/chrome)",
				strings.Join(browserNames, ", "), strings.Join(roots, ", "))
		}
	}
	dir := filepath.Join(s.Dir, "browser")
	// A profile left by an earlier run of the session would hold its port.
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", false, err
	}
	bx, boxErr := s.sandboxBox()
	if boxErr != nil {
		return "", false, boxErr
	}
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
	startErr := cmd.Start()
	bx.close()
	if startErr != nil {
		return "", false, fmt.Errorf("starting %s: %w", bin, startErr)
	}
	b := &sessionBrowser{cmd: cmd, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(b.done) }()
	port, err := waitDevToolsPort(ctx, dir, b.done)
	if err != nil {
		stopBrowser(b)
		return "", false, fmt.Errorf("%w (its output is in %s)", err, filepath.Join(s.Dir, "browser.log"))
	}
	b.url = "http://127.0.0.1:" + strconv.Itoa(port)
	s.browser = b
	return b.url, true, nil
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
