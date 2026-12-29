package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// fakeChromium puts a "chromium" on PATH that writes port to the
// DevToolsActivePort file of its --user-data-dir and then runs body.
func fakeChromium(t *testing.T, port, body string) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
for a in "$@"; do case $a in --user-data-dir=*) dir=${a#--user-data-dir=};; esac; done
printf '` + port + `\n/devtools/browser/x\n' > "$dir/DevToolsActivePort"
` + body + "\n"
	if err := os.WriteFile(filepath.Join(bin, "chromium"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func hasEnv(env []string, kv string) bool { return slices.Contains(env, kv) }

func TestBrowserStartsOnceAndCommandsSeeIt(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	fakeChromium(t, "4242", "exec sleep 300")
	t.Setenv("AGENT_BROWSER_CDP", "http://elsewhere:1")
	s := sandboxSession(t, t.TempDir())
	if hasEnv(s.env(), "AGENT_BROWSER_CDP=http://elsewhere:1") {
		t.Error("commands inherit the agent's own AGENT_BROWSER_CDP")
	}

	url, started, err := s.ensureBrowser(context.Background())
	if err != nil || !started || url != "http://127.0.0.1:4242" {
		t.Fatalf("ensureBrowser = %q, %v, %v", url, started, err)
	}
	if again, started, err := s.ensureBrowser(context.Background()); err != nil || started || again != url {
		t.Errorf("second ensureBrowser = %q, %v, %v; want the same browser", again, started, err)
	}
	env := s.env()
	for _, kv := range browserEnv(url) {
		if !hasEnv(env, kv) {
			t.Errorf("commands lack %s", kv)
		}
	}

	pid := s.browser.cmd.Process.Pid
	s.Close()
	if err := syscall.Kill(pid, 0); err == nil {
		t.Error("the browser still runs after Close")
	}
	if hasEnv(s.env(), BrowserEnv+"="+url) {
		t.Error("commands still name a closed browser")
	}
}

func TestBrowserThatDiesIsReported(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	fakeChromium(t, "", "echo cannot start >&2; exit 1")
	s := sandboxSession(t, t.TempDir())
	res := s.runBrowser(context.Background())
	if res.Error == "" || !strings.Contains(res.Error, "browser.log") {
		t.Fatalf("error = %q, want one that says where the output is", res.Error)
	}
	if log, _ := os.ReadFile(filepath.Join(s.Dir, "browser.log")); !strings.Contains(string(log), "cannot start") {
		t.Errorf("browser.log = %q", log)
	}
}

// A real Chromium, in the box, keeps a page that one command opened for the
// next command to find.
func TestSessionBrowserOutlivesSandboxedCommands(t *testing.T) {
	if findBrowser(os.Getenv("PATH")) == "" {
		t.Skip("no Chromium on PATH")
	}
	if findBrowser(os.Getenv("PATH")) == "" || !onPath("curl", os.Getenv("PATH")) {
		t.Skip("no curl on PATH")
	}
	// A real Chromium can be slow to start on a loaded CI runner.
	old := browserStartWait
	browserStartWait = 90 * time.Second
	t.Cleanup(func() { browserStartWait = old })
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	t.Cleanup(func() {
		// Close has its own deadline, far under the suite's.
		closed := make(chan struct{})
		go func() { s.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(45 * time.Second):
			log, _ := os.ReadFile(filepath.Join(s.Dir, "browser.log"))
			t.Errorf("waiting for the session to close (and its browser to exit) took over 45s; browser.log:\n%s", log)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	url, _, err := s.ensureBrowser(ctx)
	if err != nil {
		log, _ := os.ReadFile(filepath.Join(s.Dir, "browser.log"))
		t.Fatalf("%v\n%s", err, log)
	}
	run := func(command string) string {
		bx := box4(t, s, true)
		out, exit, _ := runBash(ctx, command, s.Meta.Cwd, "", bx, 20, s.env(), filepath.Join(s.Dir, "out", "t.log"), nil, nil, nil)
		if exit != 0 {
			t.Fatalf("%s: %s", command, out)
		}
		return out
	}
	run(`curl -sf -X PUT "$STUDIO_AGENT_BROWSER/json/new?data:text/html,kept-between-commands"`)
	if out := run(`curl -sf "$STUDIO_AGENT_BROWSER/json/list"`); !strings.Contains(out, "kept-between-commands") {
		t.Errorf("the next command does not find the page at %s:\n%s", url, out)
	}
}

func TestBrowserToolNamesInACommand(t *testing.T) {
	for cmd, want := range map[string]bool{
		"agent-browser open https://example.com":          true,
		"cd web && agent-browser snapshot -i":             true,
		"npx chrome-devtools-axi open x":                  true,
		"/var/tmp/bt/node_modules/.bin/agent-browser url": true,
		"grep agent-browser-config notes.txt":             false,
		"cat my-agent-browser.md":                         false,
		"ls":                                              false,
	} {
		if got := browserTools.MatchString(cmd); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
}

func TestACommandWithABrowserToolStartsTheBrowser(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	fakeChromium(t, "4343", "exec sleep 300")
	s := sandboxSession(t, t.TempDir())
	t.Cleanup(s.Close)
	s.browserFor(context.Background(), []llm.ToolCall{{Command: "ls"}}, Events{})
	if s.browserURL() != "" {
		t.Fatal("a command without a browser tool started the browser")
	}
	s.browserFor(context.Background(), []llm.ToolCall{{Command: "ls"}, {Command: "agent-browser open https://example.com"}}, Events{})
	if url := s.browserURL(); url != "http://127.0.0.1:4343" {
		t.Fatalf("browser = %q after a command with agent-browser", url)
	}
}

func fakePlaywright(t *testing.T, root string, revs ...string) {
	t.Helper()
	for _, r := range revs {
		d := filepath.Join(root, "chromium-"+r, "chrome-linux")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "chrome"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPlaywrightFallbackPicksNewestRevision(t *testing.T) {
	root := t.TempDir()
	fakePlaywright(t, root, "999", "1255", "1000")
	got := findPlaywrightBrowser([]string{t.TempDir(), root})
	if want := filepath.Join(root, "chromium-1255", "chrome-linux", "chrome"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPathBrowserBeatsPlaywright(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	root := t.TempDir()
	fakePlaywright(t, root, "1255")
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", root)
	fakeChromium(t, "4242", "exec sleep 300")
	s := sandboxSession(t, t.TempDir())
	t.Cleanup(s.closeBrowser)
	if res := s.runBrowser(context.Background()); res.Error != "" {
		t.Fatal(res.Error)
	}
	if got := findBrowser(commandPath()); !strings.HasSuffix(got, "/chromium") {
		t.Errorf("findBrowser = %q", got)
	}
}

func TestNoBrowserErrorNamesPaths(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	root := t.TempDir()
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", root)
	t.Setenv("PATH", t.TempDir())
	// The host may have the shared browsers (the studio's own does): look in an empty directory instead.
	was := playwrightDefault
	playwrightDefault = t.TempDir()
	t.Cleanup(func() { playwrightDefault = was })
	s := sandboxSession(t, t.TempDir())
	res := s.runBrowser(context.Background())
	if !strings.Contains(res.Error, root) || !strings.Contains(res.Error, playwrightDefault) {
		t.Fatalf("error = %q, want the searched paths", res.Error)
	}
}

// processesWith lists the pids whose command line contains substr.
func processesWith(t *testing.T, substr string) []string {
	t.Helper()
	if _, err := os.Stat("/proc/self"); err != nil {
		// No /proc (macOS): ps lists the command lines instead.
		out, err := exec.Command("ps", "-axww", "-o", "pid=,command=").Output()
		if err != nil {
			t.Fatalf("ps: %v", err)
		}
		var pids []string
		for _, l := range strings.Split(string(out), "\n") {
			if f := strings.Fields(l); len(f) > 1 && strings.Contains(l, substr) {
				pids = append(pids, f[0])
			}
		}
		return pids
	}
	ents, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	var pids []string
	for _, e := range ents {
		b, err := os.ReadFile(e)
		if err == nil && strings.Contains(string(b), substr) {
			pids = append(pids, filepath.Base(filepath.Dir(e)))
		}
	}
	return pids
}

// A browser whose leader exits at once while a child ignores SIGTERM and keeps
// the profile open: Close must not return until the child is gone too.
func TestCloseWaitsForBrowserChildren(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	fakeChromium(t, "4243", `sh -c 'trap "" TERM; while :; do sleep 1; done' child "--user-data-dir=$dir" &
trap 'exit 0' TERM
while :; do sleep 1; done`)
	s := sandboxSession(t, t.TempDir())
	if _, _, err := s.ensureBrowser(context.Background()); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(s.Dir, "browser")
	if len(processesWith(t, profile)) == 0 {
		t.Fatal("the fake browser's child is not running")
	}
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		log, _ := os.ReadFile(filepath.Join(s.Dir, "browser.log"))
		t.Fatalf("Close did not return within 30s; browser.log:\n%s", log)
	}
	if left := processesWith(t, profile); len(left) > 0 {
		t.Errorf("processes with the profile %s still run after Close: %v", profile, left)
	}
}

// A browser that dies and is started again keeps its profile, reads its own
// port, and the agent is told its page is gone.
func TestBrowserRelaunchKeepsProfileAndReadsItsOwnPort(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	bin := t.TempDir()
	// The first run writes a file to the profile and listens on 4242. The
	// second waits before it writes its port 4343, so a DevToolsActivePort left
	// by the first would be read instead, and it fails when the first's
	// Singleton lock is still there.
	script := `#!/bin/sh
for a in "$@"; do case $a in --user-data-dir=*) dir=${a#--user-data-dir=};; esac; done
if [ -e "$dir/cookie" ]; then
  # -L: the lock is a dangling symlink, which -e does not see.
  if [ -e "$dir/SingletonLock" ] || [ -L "$dir/SingletonLock" ]; then exit 3; fi
  sleep 1
  printf '4343\n/devtools/browser/y\n' > "$dir/DevToolsActivePort"
else
  echo sign-in > "$dir/cookie"
  ln -s host-1234 "$dir/SingletonLock"
  printf '4242\n/devtools/browser/x\n' > "$dir/DevToolsActivePort"
fi
exec sleep 300
`
	if err := os.WriteFile(filepath.Join(bin, "chromium"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	s := sandboxSession(t, t.TempDir())
	t.Cleanup(s.Close)

	url, started, err := s.ensureBrowser(context.Background())
	if err != nil || !started || url != "http://127.0.0.1:4242" {
		t.Fatalf("first start = %q, %v, %v", url, started, err)
	}
	first := s.browser
	_ = syscall.Kill(-first.cmd.Process.Pid, syscall.SIGKILL)
	<-first.done
	if s.browserURL() != "" {
		t.Fatal("a dead browser still has an address")
	}

	note := s.browserFor(context.Background(), []llm.ToolCall{{Command: "agent-browser open x"}}, Events{})
	if got := s.browserURL(); got != "http://127.0.0.1:4343" {
		t.Fatalf("restarted browser = %q, want the address from its own DevToolsActivePort", got)
	}
	if b, err := os.ReadFile(filepath.Join(s.Dir, "browser", "cookie")); err != nil || string(b) != "sign-in\n" {
		t.Errorf("the profile lost the first browser's file: %q, %v", b, err)
	}
	if !strings.Contains(note, "signal: killed") || !strings.Contains(note, "page you had open is gone") {
		t.Errorf("note = %q, want the exit status and that the page is gone", note)
	}
	if s.browser == first {
		t.Error("the dead browser was not replaced")
	}
}

// A restart that fails must not lose how the dead browser ended: the next
// successful start still reports it.
func TestFailedRestartKeepsThePreviousExit(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	fakeChromium(t, "4242", "exec sleep 300")
	goodPath := os.Getenv("PATH")
	s := sandboxSession(t, t.TempDir())
	t.Cleanup(s.Close)
	if _, _, err := s.ensureBrowser(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := s.browser
	_ = syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL)
	<-b.done

	t.Setenv("PATH", t.TempDir())
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", t.TempDir())
	oldDefault := playwrightDefault
	playwrightDefault = t.TempDir()
	t.Cleanup(func() { playwrightDefault = oldDefault })
	if _, started, was, err := s.startBrowser(context.Background()); err == nil || started {
		t.Fatalf("restart without a browser = %v, %v, %v; want an error", started, was, err)
	}
	t.Setenv("PATH", goodPath)
	_, started, was, err := s.startBrowser(context.Background())
	if err != nil || !started || !strings.Contains(was, "signal: killed") {
		t.Errorf("second restart = %v, %q, %v; want started with the first exit status", started, was, err)
	}
	if s.browserExited != "" {
		t.Errorf("browserExited = %q after a successful launch, want it cleared", s.browserExited)
	}
}

func TestBrowserCommandSaysItWasStartedAgain(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	fakeChromium(t, "4242", "exec sleep 300")
	s := sandboxSession(t, t.TempDir())
	t.Cleanup(s.Close)
	if res := s.runBrowser(context.Background()); res.Error != "" || strings.Contains(res.Stdout, "started again") {
		t.Fatalf("first: %+v", res)
	}
	b := s.browser
	_ = syscall.Kill(-b.cmd.Process.Pid, syscall.SIGKILL)
	<-b.done
	res := s.runBrowser(context.Background())
	if res.Error != "" || !strings.Contains(res.Stdout, "started again") || !strings.Contains(res.Stdout, "signal: killed") {
		t.Errorf("second: %+v", res)
	}
}

// A command in the box replaces the profile with a link to a directory the
// agent can reach and the box cannot: starting the browser must not delete
// the files there, and the profile becomes a real directory again.
func TestBrowserProfileLinkIsReplacedNotFollowed(t *testing.T) {
	sandboxed(t, Sandbox{})
	fakeChromium(t, "4242", "exec sleep 300")
	outside := evalOr(t.TempDir())
	keep := []string{"SingletonLock", "SingletonCookie", "DevToolsActivePort"}
	for _, n := range keep {
		mustWrite(t, filepath.Join(outside, n), "host\n")
	}
	s := sandboxSession(t, t.TempDir())
	t.Cleanup(s.Close)
	runIn(t, s, "rm -rf "+s.Dir+"/browser; ln -s "+outside+" "+s.Dir+"/browser")
	if fi, err := os.Lstat(filepath.Join(s.Dir, "browser")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the box did not leave a link as the profile: %v, %v", fi, err)
	}
	// The fake browser is outside the box's view; start it without one.
	DisableSandbox()
	if _, started, err := s.ensureBrowser(context.Background()); err != nil || !started {
		t.Fatalf("ensureBrowser = %v, %v", started, err)
	}
	for _, n := range keep {
		if _, err := os.Lstat(filepath.Join(outside, n)); err != nil {
			t.Errorf("%s outside the session was removed: %v", n, err)
		}
	}
	if fi, err := os.Lstat(filepath.Join(s.Dir, "browser")); err != nil || !fi.IsDir() {
		t.Errorf("the profile is not a real directory: %v, %v", fi, err)
	}
}

// A link swapped in after the check is not followed by the removal itself.
func TestRemoveStaleProfileFilesDoesNotFollowALink(t *testing.T) {
	session, outside := t.TempDir(), t.TempDir()
	keep := []string{"SingletonLock", "SingletonCookie", "DevToolsActivePort"}
	for _, n := range keep {
		mustWrite(t, filepath.Join(outside, n), "host\n")
	}
	if err := os.Symlink(outside, filepath.Join(session, "browser")); err != nil {
		t.Fatal(err)
	}
	removeStaleProfileFiles(session)
	for _, n := range keep {
		if _, err := os.Lstat(filepath.Join(outside, n)); err != nil {
			t.Errorf("%s outside the session was removed: %v", n, err)
		}
	}
}
