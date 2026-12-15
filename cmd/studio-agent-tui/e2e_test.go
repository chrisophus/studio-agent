package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/acpserver"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// screen is what the program has drawn, safe to read while it draws.
type screen struct {
	mu sync.Mutex
	b  bytes.Buffer
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[a-zA-Z]")

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *screen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ansi.ReplaceAllString(s.b.String(), "")
}

// rig runs the real agent (in process, over pipes) behind the real program,
// with a scripted model, and lets a test type at it.
type rig struct {
	t      *testing.T
	scr    *screen
	keys   io.Writer
	p      *tea.Program
	m      *model
	cwd    string
	result chan error
}

func newRig(t *testing.T, script ...fakellm.Step) *rig {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, script...)
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, MaxParallel: 4,
		Tiers: map[string]llm.Model{"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}}}

	toAgentR, toAgentW := io.Pipe()
	fromAgentR, fromAgentW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = acpserver.Serve(ctx, cfg, toAgentR, fromAgentW) }()

	cl := &client{send: func(tea.Msg) {}}
	connection := acp.NewClientSideConnection(cl, toAgentW, fromAgentR)
	r := &rig{t: t, scr: &screen{}, cwd: t.TempDir()}
	keysR, keysW := io.Pipe()
	r.keys = keysW
	r.m = newModel(connection, options{cwd: r.cwd})
	r.p = tea.NewProgram(r.m, tea.WithInput(keysR), tea.WithOutput(r.scr))
	cl.send = r.p.Send
	r.result = make(chan error, 1)
	go func() { _, err := r.p.Run(); r.result <- err }()
	r.p.Send(tea.WindowSizeMsg{Width: 100, Height: 30})
	t.Cleanup(func() {
		r.p.Kill()
		keysW.Close()
		toAgentW.Close()
		cancel()
		<-served
	})
	return r
}

func (r *rig) type_(s string) {
	r.t.Helper()
	if _, err := io.WriteString(r.keys, s); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) waitFor(want string) {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(r.scr.text(), want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("never saw %q on screen; the last of it:\n%s", want, tail(r.scr.text(), 1500))
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func TestPromptShowsCommandOutputAndReply(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"echo marker-out"}}, fakellm.Step{Text: "all done"})
	r.waitFor("ready")
	r.type_("hello there\r")
	r.waitFor("echo marker-out")
	r.waitFor("marker-out")
	r.waitFor("all done")
	r.waitFor("context ") // the usage update reached the status line
}

func TestDestructiveCommandAsksAndAllowRuns(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"rm -r victim"}}, fakellm.Step{Text: "removed it"})
	victim := filepath.Join(r.cwd, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	r.waitFor("ready")
	r.type_("clean up\r")
	r.waitFor("looks destructive")
	r.waitFor("waiting for you")
	if _, err := os.Stat(victim); err != nil {
		t.Fatal("the command ran before the user answered")
	}
	r.type_("y")
	r.waitFor("removed it")
	if _, err := os.Stat(victim); err == nil {
		t.Fatal("allowed once, but the directory is still there")
	}
}

func TestDestructiveCommandRejected(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"rm -r victim"}}, fakellm.Step{Text: "left it alone"})
	victim := filepath.Join(r.cwd, "victim")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	r.waitFor("ready")
	r.type_("clean up\r")
	r.waitFor("looks destructive")
	r.type_("n")
	r.waitFor("left it alone")
	if _, err := os.Stat(victim); err != nil {
		t.Fatal("rejected, but the command ran")
	}
}

func TestEscStopsARunningTurn(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"sleep 30"}})
	r.waitFor("ready")
	r.type_("wait for it\r")
	r.waitFor("sleep 30")
	r.waitFor("working")
	r.type_("\x1b")
	r.waitFor("stopped")
	r.waitFor("ready")
}

func TestHelpShowsKeys(t *testing.T) {
	r := newRig(t)
	r.waitFor("ready")
	r.type_("/help\r")
	r.waitFor("alt+enter new line")
}

func TestCtrlBMovesARunningCommandToTheBackground(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"echo started; sleep 2; echo finished-late"}}, fakellm.Step{Text: "carrying on"})
	r.waitFor("ready")
	r.type_("run it\r")
	r.waitFor("started")
	r.type_("\x02") // ctrl+b
	r.waitFor("moved 1 running command")
	r.waitFor("carrying on") // the turn went on without waiting for the command
	r.waitFor("ready")
}
