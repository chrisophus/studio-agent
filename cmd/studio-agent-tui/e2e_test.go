package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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

// drawn is the program's model as the screen sees it: every frame the program
// draws (its View) is written whole to scr. Bubble Tea v2 writes only the cells
// that changed, as cursor moves and fragments, which a test cannot read as the
// text on the screen.
type drawn struct {
	m    *model
	scr  *screen
	last string
	// accepted counts the steers the agent has queued for the running turn.
	accepted atomic.Int32
}

func (d *drawn) Init() tea.Cmd { return d.m.Init() }

func (d *drawn) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(steerAcceptedMsg); ok {
		defer d.accepted.Add(1)
	}
	_, cmd := d.m.Update(msg)
	return d, cmd
}

func (d *drawn) View() tea.View {
	v := d.m.View()
	if v.Content != d.last {
		d.last = v.Content
		_, _ = d.scr.Write([]byte(v.Content + "\n"))
	}
	return v
}

// rig runs the real agent (in process, over pipes) behind the real program,
// with a scripted model, and lets a test type at it.
type rig struct {
	t      *testing.T
	scr    *screen
	keys   io.Writer
	p      *tea.Program
	m      *model
	d      *drawn
	cwd    string
	result chan error
	llm    *fakellm.Model
	// hangUp closes the program's pipes to the agent, as the TUI does when
	// it exits.
	hangUp func()
	// served is closed when the in-process agent has ended.
	served chan struct{}
	// closeInput closes only the agent's input, as the program does: the
	// agent's replies still reach the program's end of the pipe.
	closeInput func()
}

func newRig(t *testing.T, script ...fakellm.Step) *rig {
	t.Helper()
	return newRigWith(t, t.TempDir(), options{}, script...)
}

// newRigWith keeps its sessions in home and starts the program with o (its
// cwd is a fresh directory unless o names one).
func newRigWith(t *testing.T, home string, o options, script ...fakellm.Step) *rig {
	t.Helper()
	return newRigTuned(t, home, o, nil, script...)
}

// newRigTuned is newRigWith with tune applied to the agent's config.
// Suggestions are off unless tune turns them on: each would take a step of
// the script.
func newRigTuned(t *testing.T, home string, o options, tune func(*config.Config), script ...fakellm.Step) *rig {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", home)
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, script...)
	off := false
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, MaxParallel: 4, Suggest: &off,
		Tiers: map[string]llm.Model{"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}}}
	if tune != nil {
		tune(cfg)
	}

	toAgentR, toAgentW := io.Pipe()
	fromAgentR, fromAgentW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { defer close(served); _ = acpserver.Serve(ctx, cfg, toAgentR, fromAgentW) }()

	// Cleanups run last first: the program ends, then the agent.
	t.Cleanup(func() {
		cancel()
		<-served
	})
	hangUp := func() { toAgentW.Close(); fromAgentR.Close() }
	r := startRig(t, toAgentW, fromAgentR, o, hangUp)
	r.llm = f
	r.served = served
	r.closeInput = func() { toAgentW.Close() }
	return r
}

// startRig runs the real program on a connection to an agent (to it on w,
// from it on rd), and closes the connection with hangUp when the test ends.
func startRig(t *testing.T, w io.Writer, rd io.Reader, o options, hangUp func()) *rig {
	t.Helper()
	cl := &client{send: func(tea.Msg) {}}
	connection := acp.NewClientSideConnection(cl, w, rd)
	r := &rig{t: t, scr: &screen{}, cwd: o.cwd, hangUp: hangUp}
	if r.cwd == "" {
		r.cwd = t.TempDir()
	}
	o.cwd = r.cwd
	keysR, keysW := io.Pipe()
	r.keys = keysW
	r.m = newModel(connection, o)
	r.d = &drawn{m: r.m, scr: r.scr}
	r.p = tea.NewProgram(r.d, tea.WithInput(keysR), tea.WithOutput(io.Discard), tea.WithWindowSize(100, 30))
	cl.send = r.p.Send
	r.result = make(chan error, 1)
	ran := make(chan struct{})
	go func() { _, err := r.p.Run(); r.result <- err; close(ran) }()
	r.p.Send(tea.WindowSizeMsg{Width: 100, Height: 30})
	t.Cleanup(func() {
		r.p.Kill()
		// Kill does not wait: the program must be gone before cleanups
		// that put back what it reads (jobsPoll and the like).
		select {
		case <-ran:
		case <-time.After(5 * time.Second):
			t.Error("the program did not stop")
		}
		keysW.Close()
		hangUp()
	})
	return r
}

func (r *rig) type_(s string) {
	r.t.Helper()
	if _, err := io.WriteString(r.keys, s); err != nil {
		r.t.Fatal(err)
	}
}

// waitConnected waits until the session exists: the prompt is drawn while the
// program still connects, and a line sent then is refused. The footer names
// the session's directory only once it is connected.
func (r *rig) waitConnected() {
	r.t.Helper()
	r.waitFor("Message (enter sends")
	r.waitFor(shortDir(r.cwd))
}

// waitSteerAccepted waits until the agent has queued n steers for the running
// turn, so a test that then lets the turn's command end cannot beat them.
func (r *rig) waitSteerAccepted(n int32) {
	r.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); r.d.accepted.Load() < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("the agent never accepted steer %d", n)
		}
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

// waitForAfter waits for want to be drawn after the last mark.
func (r *rig) waitForAfter(mark, want string) {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		txt := r.scr.text()
		if i := strings.LastIndex(txt, mark); i >= 0 && strings.Contains(txt[i:], want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.t.Fatalf("never saw %q after %q on screen; the last of it:\n%s", want, mark, tail(r.scr.text(), 1500))
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func TestPromptShowsCommandOutputAndReply(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"echo marker-out"}}, fakellm.Step{Text: "all done"})
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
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
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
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
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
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
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("wait for it\r")
	r.waitFor("sleep 30")
	r.waitFor("working")
	r.type_("\x1b")
	r.waitFor("stopped")
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
}

func TestHelpShowsKeys(t *testing.T) {
	r := newRig(t)
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("/help\r")
	r.waitFor("alt+enter")
}

func submitText(m *model, text string) {
	m.input.SetValue(text)
	m.submit()
}

func TestHelpScrollsToBottomWhenViewIsScrolledUp(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 36}) // the help box is 30 lines
	m.Update(connectedMsg{sid: "s"})
	for i := 0; i < 100; i++ {
		m.tr.add(entry{kind: kindNote, text: "filler"})
	}
	m.refresh()
	m.vp.GotoTop()
	submitText(m, "/help")
	if !m.vp.AtBottom() || !strings.Contains(m.vp.View(), "alt+enter") {
		t.Fatalf("help not visible:\n%s", m.vp.View())
	}
}

func TestNoSessionAndConnectingKeepInputAndSayWhy(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 36}) // the help box is 30 lines
	submitText(m, "hello")
	if m.input.Value() != "hello" || !strings.Contains(m.vp.View(), "still connecting") {
		t.Fatalf("connecting: input %q\n%s", m.input.Value(), m.vp.View())
	}
	submitText(m, "/help")
	if !strings.Contains(m.vp.View(), "alt+enter") {
		t.Fatal("/help does not work while connecting")
	}
	m.Update(connectedMsg{err: io.EOF})
	submitText(m, "hello")
	if m.input.Value() != "hello" || !strings.Contains(m.vp.View(), "no session: EOF") {
		t.Fatalf("no session: input %q\n%s", m.input.Value(), m.vp.View())
	}
	if !strings.Contains(m.statusLine(), "no session") || strings.Contains(m.statusLine(), "ready") {
		t.Fatalf("status: %q", m.statusLine())
	}
	submitText(m, "/help")
	if !strings.Contains(m.vp.View(), "alt+enter") {
		t.Fatal("/help does not work without a session")
	}
	if _, cmd := func() (tea.Model, tea.Cmd) { m.input.SetValue("/quit"); return m.submit() }(); cmd == nil {
		t.Fatal("/quit does nothing without a session")
	}
}

func TestDimUsesFaintNotColour8(t *testing.T) {
	if dim.GetForeground() != (lipgloss.NoColor{}) || !dim.GetFaint() || !italic.GetFaint() {
		t.Fatal("dim and italic should be faint with no colour")
	}
}

func TestHelpIsABoxWithEveryKeyOnItsOwnLine(t *testing.T) {
	out := newModel(nil, options{}).helpView(100)
	if strings.Contains(out, "\x1b[2m") || strings.Contains(out, "90m") || strings.Contains(out, "38;5;8") {
		t.Fatalf("help is faint or colour 8: %q", out)
	}
	lines := strings.Split(out, "\n")
	if len(lines) < 8 {
		t.Fatalf("help is %d lines:\n%s", len(lines), out)
	}
	for _, k := range []string{"Keys", "enter", "alt+enter", "esc", "ctrl+o", "pgup/pgdn", "/help", "/quit or ctrl+c", "steers"} {
		n := 0
		for _, l := range lines {
			if strings.Contains(l, k) {
				n++
			}
		}
		if n == 0 {
			t.Errorf("help does not name %q", k)
		}
	}
}

// resumeRig makes a session in one program, then opens it in another that
// shares its sessions, started with the id from resume(sid) and -C other.
func resumeRig(t *testing.T, resume func(sid string) string, other bool) (*rig, *rig) {
	home := t.TempDir()
	first := newRigWith(t, home, options{}, fakellm.Step{Text: "first answer"})
	first.waitFor(filepath.Base(first.cwd))
	first.type_("remember this\r")
	first.waitFor("first answer")
	first.waitForAfter("first answer", "done ") // the turn has ended and the history is saved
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
	// The status line may wrap a long directory now that it also names the
	// model, so wait for its last part and check the whole path in the model.
	second.waitFor(filepath.Base(first.cwd))
	if second.m.sessionCwd != first.cwd {
		t.Fatalf("directory %q, want %q", second.m.sessionCwd, first.cwd)
	}
	if string(second.m.sid) != string(first.m.sid) {
		t.Fatalf("sid %q, want %q", second.m.sid, first.m.sid)
	}
}

func TestResumeByPathAndDifferingCNotes(t *testing.T) {
	first, second := resumeRig(t, func(sid string) string { return "/some/where/sessions/" + sid + "/" }, true)
	second.waitFor("first answer")
	second.waitFor("is ignored")
	// The footer shortens a directory that does not fit, so wait for its last
	// part and check the whole path in the model.
	second.waitFor(filepath.Base(first.cwd))
	if second.m.sessionCwd != first.cwd {
		t.Fatalf("directory %q, want %q", second.m.sessionCwd, first.cwd)
	}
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

func TestCtrlBMovesARunningCommandToTheBackground(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"echo started-$((1+1)); sleep 2; echo finished-late"}}, fakellm.Step{Text: "carrying on"},
		// A turn that ends while a job runs gets a harness note and one more
		// model call (internal/agent: "You are ending your turn while job"):
		// without this step that call fails and the turn shows as failed.
		fakellm.Step{Text: "leaving it running"})
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("run it\r")
	r.waitFor("started-2") // only the running command prints this, not its echoed text
	r.type_("\x02")        // ctrl+b
	r.waitFor("moved 1 running command")
	r.waitFor("carrying on")        // the turn went on without waiting for the command
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
}

func TestQuitWithBackgroundJobsAsksFirst(t *testing.T) {
	r := newRig(t, fakellm.Step{Commands: []string{"echo started-$((1+1)); sleep 20"}}, fakellm.Step{Text: "carrying on"},
		// A turn that ends while a job runs gets a harness note and one more
		// model call (internal/agent: "You are ending your turn while job"):
		// without this step that call fails and the turn shows as failed.
		fakellm.Step{Text: "leaving it running"})
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("run it\r")
	// The echoed command text contains "started-$((1+1))", never "started-2":
	// only the running command prints it, so ctrl+b finds it in the foreground.
	r.waitFor("started-2")
	r.type_("\x02") // ctrl+b
	r.waitFor("moved 1 running command")
	r.waitFor("carrying on")
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up

	r.type_("/quit\r")
	r.waitFor("quitting stops what still runs here")
	r.waitFor("job ")
	r.type_("n")
	select {
	case <-r.result:
		t.Fatal("quit although the user said to stay")
	case <-time.After(300 * time.Millisecond):
	}

	// The screen text accumulates, so the first box still counts as "on
	// screen": give the program a moment to ask again.
	r.type_("/quit\r")
	time.Sleep(500 * time.Millisecond)
	r.type_("y")
	select {
	case <-r.result:
	case <-time.After(10 * time.Second):
		t.Fatal("did not quit after y")
	}
}

func TestQuitWithNoJobsQuitsAtOnce(t *testing.T) {
	r := newRig(t)
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("/quit\r")
	select {
	case <-r.result:
	case <-time.After(10 * time.Second):
		t.Fatal("did not quit")
	}
}

func TestSlashCompletion(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.Update(updateMsg{u: acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
		AvailableCommands: []acp.AvailableCommand{
			{Name: "mct-pr-ready", Description: "Get a PR ready"},
			{Name: "mct-plan", Description: "Plan it"},
			{Name: "alpha", Description: "Alpha"},
		}}}})
	key := func(s string) { m.key(runes(s)) }
	special := func(t rune) { m.key(tea.KeyPressMsg{Code: t}) }

	key("/")
	if n := len(m.completions()); n != 16 {
		t.Fatalf("/ matches %d, want 16", n)
	}
	if v := m.View().Content; !strings.Contains(v, "/help") {
		t.Errorf("list not shown:\n%s", v)
	}
	key("mct")
	special(tea.KeyTab) // longest common prefix
	if got := m.input.Value(); got != "/mct-p" {
		t.Errorf("tab gave %q, want /mct-p", got)
	}
	key("r")
	special(tea.KeyTab)
	if got := m.input.Value(); got != "/mct-pr-ready" {
		t.Errorf("tab gave %q", got)
	}
	m.input.SetValue("/")
	m.pick = -1
	special(tea.KeyDown)
	special(tea.KeyDown)
	special(tea.KeyUp)
	special(tea.KeyEnter) // down, down, up chose /help
	if got := m.input.Value(); got != "/help " || m.busy {
		t.Errorf("enter on a chosen entry gave %q (busy %v)", got, m.busy)
	}
	if len(m.completions()) != 0 {
		t.Error("list shown after a space")
	}
	m.input.SetValue("/nosuch")
	if len(m.completions()) != 0 {
		t.Error("no match should show no list")
	}
	m.tr.add(entry{kind: kindHelp})
	if out := m.render(); strings.Contains(out, "alpha") || !strings.Contains(out, "/quit") || !strings.Contains(out, "3 skills: type / to list them, keep typing to filter") {
		t.Errorf("help should list only own commands and a skill count:\n%s", out)
	}
}

func TestHelpWithoutSkillsHasNoCountLine(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.tr.add(entry{kind: kindHelp})
	if out := m.render(); strings.Contains(out, "skill") || !strings.Contains(out, "/quit") {
		t.Errorf("unexpected help:\n%s", out)
	}
}

func TestCompletionMatchesAnywhereStartsFirst(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.Update(updateMsg{u: acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
		AvailableCommands: []acp.AvailableCommand{{Name: "redline-setup"}, {Name: "setup-x"}}}}})
	m.input.SetValue("/SETUP")
	cs := m.completions()
	if len(cs) != 2 || cs[0].Name != "setup-x" || cs[1].Name != "redline-setup" {
		t.Errorf("completions = %v", cs)
	}
	m.key(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.input.Value(); got != "/SETUP" {
		t.Errorf("tab changed typed text to %q", got)
	}
	m.input.SetValue("/tup-")
	m.pick = -1
	m.key(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := m.input.Value(); got != "/setup-x" {
		t.Errorf("tab on a single middle match gave %q, want /setup-x", got)
	}
}

func manyCommands(m *model, n int) {
	var cs []acp.AvailableCommand
	for i := 0; i < n; i++ {
		cs = append(cs, acp.AvailableCommand{Name: fmt.Sprintf("skill-%02d", i), Description: "a skill"})
	}
	m.Update(updateMsg{u: acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{AvailableCommands: cs}}})
}

func TestCompletionListIsCappedAndFollowsTheChoice(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	manyCommands(m, 40)
	m.key(runes("/"))
	v := m.View().Content
	if h := lipgloss.Height(v); h > 24 {
		t.Errorf("view is %d lines on a 24-line screen", h)
	}
	if !strings.Contains(v, "❯ ") || !strings.Contains(v, "… 45 more") {
		t.Errorf("input box or more-line missing:\n%s", v)
	}
	for i := 0; i < 20; i++ {
		m.key(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	v = m.View().Content
	if h := lipgloss.Height(v); h > 24 {
		t.Errorf("view is %d lines after choosing", h)
	}
	if !strings.Contains(v, "/skill-06") || strings.Contains(v, "/help") || !strings.Contains(v, "❯ ") {
		t.Errorf("window does not follow the choice:\n%s", v)
	}
}

func TestUpFromNothingChosenPicksTheLast(t *testing.T) {
	m := newModel(nil, options{})
	manyCommands(m, 5)
	m.input.SetValue("/skill")
	m.key(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.pick != 4 {
		t.Errorf("up from nothing chose %d, want 4", m.pick)
	}
	m.pick = -1
	m.key(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.pick != 0 {
		t.Errorf("down from nothing chose %d, want 0", m.pick)
	}
}

func TestJobsLineShowsABackgroundedCommand(t *testing.T) {
	old := jobsPoll
	jobsPoll = 100 * time.Millisecond
	t.Cleanup(func() { jobsPoll = old })
	r := newRig(t, fakellm.Step{Commands: []string{"echo started; sleep 20"}}, fakellm.Step{Text: "carrying on"})
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("run it\r")
	r.waitFor("started")
	r.type_("\x02") // ctrl+b
	r.waitFor("carrying on")
	r.waitFor("job 1: echo started; sleep 20")
}

func TestUserMessageStartsWithPromptMark(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(connectedMsg{sid: "s"})
	for i := 0; i < 100; i++ {
		m.tr.add(entry{kind: kindNote, text: "filler"})
	}
	m.tr.add(entry{kind: kindUser, text: "hello"})
	m.tr.add(entry{kind: kindNote, text: "last line"})
	m.refresh()
	m.vp.GotoBottom()
	plain := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(m.View().Content, "")
	lines := strings.Split(plain, "\n")
	if len(lines) > 30 {
		t.Errorf("view is %d lines, more than the window's 30", len(lines))
	}
	if !strings.Contains(plain, "> hello") || strings.Contains(plain, "you hello") {
		t.Errorf("user line lacks the > mark:\n%s", plain)
	}
}

func TestAgentRepliesRenderAsMarkdown(t *testing.T) {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m.Update(connectedMsg{sid: "s"})
	m.tr.add(entry{kind: kindAgent, text: "## Plan\n\n**bold** and `code`\n\n- first\n- second\n\n| a | b |\n|---|---|\n| 1 | 2 |\n"})
	out := m.render()
	for _, raw := range []string{"##", "**", "`", "|---"} {
		if strings.Contains(out, raw) {
			t.Errorf("markdown marker %q shows in:\n%s", raw, out)
		}
	}
	for _, want := range []string{"Plan", "bold", "code", "first", "second"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q missing from:\n%s", want, out)
		}
	}
}

func scrollModel(t *testing.T) *model {
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(connectedMsg{sid: "s"})
	for i := 0; i < 100; i++ {
		m.tr.add(entry{kind: kindNote, text: "filler"})
	}
	m.refresh()
	m.vp.GotoBottom()
	return m
}

func TestWheelAndArrowKeysScrollTheConversation(t *testing.T) {
	m := scrollModel(t)
	bottom := m.vp.YOffset()
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	wheel := m.vp.YOffset()
	if wheel >= bottom {
		t.Errorf("wheel up did not scroll: %d -> %d", bottom, wheel)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.vp.YOffset() != wheel-1 {
		t.Errorf("up did not scroll one line: %d -> %d", wheel, m.vp.YOffset())
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.vp.YOffset() <= wheel-1 {
		t.Errorf("down and wheel down did not scroll back: %d", m.vp.YOffset())
	}
}

func TestArrowKeysStayWithTheCursorInAMultiLineInput(t *testing.T) {
	m := scrollModel(t)
	m.input.SetValue("one\ntwo")
	m.fitInput()
	at := m.vp.YOffset()
	m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.vp.YOffset() != at {
		t.Errorf("up scrolled the conversation from a multi-line input: %d -> %d", at, m.vp.YOffset())
	}
}

// Quitting with a fork not joined, or with main at work, asks first, though
// no job runs.
func TestQuitWithAnOpenForkOrABusyTurnAsksFirst(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Text: "the fork answers"},
		fakellm.Step{Commands: []string{"touch started; sleep 20"}},
		fakellm.Step{Text: "stopped early"})
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("main work\r")
	r.waitForAfter("first answer", "· done ")
	r.type_("/fork a side question\r")
	r.waitFor("started: forked from this conversation")
	r.type_("/agents 1\r")
	r.waitForAfter("the fork answers", "ready")
	r.type_("/main\r")
	time.Sleep(300 * time.Millisecond)

	r.type_("/quit\r")
	r.waitFor("agent 1, a fork, not joined")
	r.type_("n")
	select {
	case <-r.result:
		t.Fatal("quit although the user said to stay")
	case <-time.After(300 * time.Millisecond):
	}

	r.type_("long work\r")
	r.waitForFile("started")
	r.type_("\x04") // ctrl+d in an empty input
	r.waitFor("main's turn, at work now")
	r.type_("y")
	select {
	case <-r.result:
	case <-time.After(10 * time.Second):
		t.Fatal("did not quit after y")
	}
}
