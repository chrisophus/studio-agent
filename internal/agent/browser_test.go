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
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	t.Cleanup(s.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url, _, err := s.ensureBrowser(ctx)
	if err != nil {
		log, _ := os.ReadFile(filepath.Join(s.Dir, "browser.log"))
		t.Fatalf("%v\n%s", err, log)
	}
	run := func(command string) string {
		out, exit, _ := runBash(ctx, command, s.Meta.Cwd, "", s.sandboxPrefix(), 20, s.env(), filepath.Join(s.Dir, "out", "t.log"), nil, nil, nil)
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

func TestStopBrowserKillsHelpersThatOutliveTheMainProcess(t *testing.T) {
	// The main process exits on SIGTERM while a helper in its group ignores it.
	cmd := exec.Command("sh", "-c", `(trap '' TERM; exec sleep 300) & trap 'exit 0' TERM; while :; do sleep 0.1; done`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	b := &sessionBrowser{cmd: cmd, done: make(chan struct{})}
	go func() { _ = cmd.Wait(); close(b.done) }()
	time.Sleep(300 * time.Millisecond)
	stopBrowser(b)
	if err := syscall.Kill(-cmd.Process.Pid, 0); err == nil {
		t.Fatal("processes of the browser's group are still running after stopBrowser")
	}
}
