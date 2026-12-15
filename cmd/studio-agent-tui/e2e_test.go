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
	return newRigWith(t, t.TempDir(), options{}, script...)
}

// newRigWith keeps its sessions in home and starts the program with o (its
// cwd is a fresh directory unless o names one).
func newRigWith(t *testing.T, home string, o options, script ...fakellm.Step) *rig {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", home)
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
	r := &rig{t: t, scr: &screen{}, cwd: o.cwd}
	if r.cwd == "" {
		r.cwd = t.TempDir()
	}
	o.cwd = r.cwd
	keysR, keysW := io.Pipe()
	r.keys = keysW
	r.m = newModel(connection, o)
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

// resumeRig makes a session in one program, then opens it in another that
// shares its sessions, started with the id from resume(sid) and -C other.
func resumeRig(t *testing.T, resume func(sid string) string, other bool) (*rig, *rig) {
	home := t.TempDir()
	first := newRigWith(t, home, options{}, fakellm.Step{Text: "first answer"})
	first.waitFor("ready")
	first.type_("remember this\r")
	first.waitFor("first answer")
	sid := string(first.m.sid)
	o := options{resume: resume(sid)}
	if other {
		o.cwd, o.cwdSet = t.TempDir(), true
	}
	return first, newRigWith(t, home, o, fakellm.Step{Text: "unused"})
}

func TestResumeByIDShowsConversationAndItsDirectory(t *testing.T) {
	first, second := resumeRig(t, func(sid string) string { return sid }, false)
	second.waitFor("first answer")
	second.waitFor(first.cwd)
	if string(second.m.sid) != string(first.m.sid) {
		t.Fatalf("sid %q, want %q", second.m.sid, first.m.sid)
	}
}

func TestResumeByPathAndDifferingCNotes(t *testing.T) {
	first, second := resumeRig(t, func(sid string) string { return "/some/where/sessions/" + sid + "/" }, true)
	second.waitFor("first answer")
	second.waitFor("is ignored")
	second.waitFor(first.cwd)
}

func TestSessionID(t *testing.T) {
	for in, want := range map[string]string{"abc": "abc", "/h/sessions/abc": "abc", "/h/sessions/abc/": "abc"} {
		if got := sessionID(in); got != want {
			t.Errorf("sessionID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestListPrintsSessionsNewestFirst(t *testing.T) {
	first, _ := resumeRig(t, func(sid string) string { return sid }, false)
	var buf bytes.Buffer
	if err := listSessions(context.Background(), first.m.conn, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(buf.String(), string(first.m.sid)) || !strings.Contains(buf.String(), "remember this") {
		t.Fatalf("list: %q", buf.String())
	}
}
