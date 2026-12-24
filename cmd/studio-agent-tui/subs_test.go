package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"
)

// fakeAgent declares (or not) the sub-agents method and records what the TUI sends.
type fakeAgent struct {
	mu      sync.Mutex
	declare bool
	inits   []acp.InitializeRequest
	prompts []acp.PromptRequest
	cancels []acp.SessionId
	subs    string // the answer to _studio-agent/subs
	forks   []acp.UnstableForkSessionRequest
	// forkMeta is the _meta of the answer to session/fork.
	forkMeta acp.Meta
	// forkErr, when set, fails the first session/fork with that message.
	forkErr string
	// jobs is the answer to _studio-agent/jobs; stops records job_stop params.
	jobs  string
	stops []any
}

func (f *fakeAgent) Initialize(_ context.Context, r acp.InitializeRequest) (acp.InitializeResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inits = append(f.inits, r)
	resp := acp.InitializeResponse{}
	if f.declare {
		resp.Meta = acp.Meta{"subs": json.RawMessage(`"_studio-agent/subs"`)}
	}
	return resp, nil
}
func (f *fakeAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	return acp.NewSessionResponse{SessionId: "main"}, nil
}
func (f *fakeAgent) LoadSession(context.Context, acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	return acp.LoadSessionResponse{}, nil
}
func (f *fakeAgent) UnstableForkSession(_ context.Context, r acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forks = append(f.forks, r)
	if f.forkErr != "" && len(f.forks) == 1 {
		return acp.UnstableForkSessionResponse{}, errors.New(f.forkErr)
	}
	return acp.UnstableForkSessionResponse{SessionId: "fork1", Meta: f.forkMeta}, nil
}
func (f *fakeAgent) ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	return acp.ListSessionsResponse{}, nil
}
func (f *fakeAgent) Prompt(_ context.Context, r acp.PromptRequest) (acp.PromptResponse, error) {
	f.mu.Lock()
	f.prompts = append(f.prompts, r)
	f.mu.Unlock()
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}
func (f *fakeAgent) SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	return acp.SetSessionConfigOptionResponse{}, nil
}
func (f *fakeAgent) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, nil
}
func (f *fakeAgent) Cancel(_ context.Context, r acp.CancelNotification) error {
	f.mu.Lock()
	f.cancels = append(f.cancels, r.SessionId)
	f.mu.Unlock()
	return nil
}
func (f *fakeAgent) CallExtension(_ context.Context, method string, p any) (json.RawMessage, error) {
	if method == subsMethod {
		return json.RawMessage(f.subs), nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if method == "_studio-agent/jobs" && f.jobs != "" {
		return json.RawMessage(f.jobs), nil
	}
	if method == "_studio-agent/job_stop" {
		f.stops = append(f.stops, p)
		f.jobs = strings.Replace(f.jobs, `"state":"running"`, `"state":"stopped"`, 1)
		return json.RawMessage(`{"stopped":4}`), nil
	}
	return json.RawMessage(`{}`), nil
}

const twoSubs = `{"subs":[
{"sessionId":"s1","task":"read the docs","state":"running","turns":1,"costUSD":0.01},
{"sessionId":"s2","task":"write the tests","state":"running","turns":0,"costUSD":0}]}`

// subRig connects a model to a fake agent and feeds it the sub-agents' list.
func subRig(t *testing.T, declare bool) (*model, *fakeAgent) {
	t.Helper()
	f := &fakeAgent{declare: declare, subs: twoSubs}
	m := newModel(f, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.connect()())
	if m.sid != "main" {
		t.Fatalf("not connected: %q", m.sid)
	}
	if cmd := m.fetchSubs(); cmd != nil {
		m.Update(cmd())
	}
	return m, f
}

func text(m *model, tr *transcript) string {
	var b strings.Builder
	for _, e := range tr.entries {
		b.WriteString(e.text + "\n")
	}
	return b.String()
}

func typeLine(m *model, s string) tea.Cmd {
	m.input.SetValue(s)
	_, cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter})
	return cmd
}

// updateWith runs cmd and gives the model what it returns, each message of
// a batch but the readout's ticks.
func updateWith(m *model, cmd tea.Cmd) {
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			if c != nil {
				updateWith(m, c)
			}
		}
		return
	}
	if _, tick := msg.(workTickMsg); !tick {
		m.Update(msg)
	}
}

// runCmd runs cmd, and each command of a batch it returns (a tick waits
// workEvery, short in tests).
func runCmd(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			runCmd(c)
		}
	}
}

func TestSubsRoutedByID(t *testing.T) {
	m, f := subRig(t, true)
	if string(f.inits[0].ClientCapabilities.Meta["subSessions"]) != "true" {
		t.Error("initialize does not ask for subSessions")
	}
	m.Update(updateMsg{u: acp.UpdateAgentMessageText("main says hi"), sid: "main"})
	m.Update(updateMsg{u: acp.UpdateAgentMessageText("sub one says hi"), sid: "s1"})
	main := text(m, &m.tr)
	if !strings.Contains(main, "main says hi") || strings.Contains(main, "sub one") {
		t.Errorf("main transcript:\n%s", main)
	}
	if !strings.Contains(main, "agent 1 started: read the docs") || !strings.Contains(main, "agent 2 started: write the tests") {
		t.Errorf("no start lines:\n%s", main)
	}
	if got := text(m, &m.subs[0].tr); !strings.Contains(got, "sub one says hi") {
		t.Errorf("sub transcript:\n%s", got)
	}
	if v := m.View().Content; !strings.Contains(v, "agent 1: read the docs · agent 2: write the tests") {
		t.Errorf("no agents line:\n%s", v)
	}

	f.subs = `{"subs":[{"sessionId":"s1","task":"read the docs","state":"done","turns":4,"costUSD":0.03},
{"sessionId":"s2","task":"write the tests","state":"cancelled","turns":1,"costUSD":0}]}`
	m.Update(m.fetchSubs()())
	main = text(m, &m.tr)
	if !strings.Contains(main, "agent 1 done · 4 turns · $0.03") || !strings.Contains(main, "agent 2 stopped · 1 turn · $0.00") {
		t.Errorf("no end lines:\n%s", main)
	}
	if strings.Contains(m.View().Content, "agent 1: read") {
		t.Error("the line stays after the agents ended")
	}
}

func TestAgentsSwitchSteerContinueAndCancel(t *testing.T) {
	m, f := subRig(t, true)
	runCmd(typeLine(m, "/agents 1"))
	if m.viewing == nil || m.viewing.id != "s1" {
		t.Fatal("did not switch")
	}
	if !strings.Contains(m.statusLine(), "agent 1 ·") || !strings.Contains(m.input.Placeholder, "agent 1") {
		t.Errorf("status %q placeholder %q", m.statusLine(), m.input.Placeholder)
	}
	runCmd(typeLine(m, "look closer"))
	if p := f.prompts[0]; p.SessionId != "s1" || string(p.Meta["steer"]) != "true" {
		t.Errorf("running: %+v", p)
	}
	m.viewing.state = "done"
	runCmd(typeLine(m, "again"))
	if p := f.prompts[1]; p.SessionId != "s1" || p.Meta != nil {
		t.Errorf("ended: %+v", p)
	}
	m.key(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl}) // ignored
	m.viewing.state = "running"
	m.key(tea.KeyPressMsg{Code: tea.KeyEscape})
	for i := 0; i < 100 && len(f.cancelsCopy()) == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if c := f.cancelsCopy(); len(c) != 1 || c[0] != "s1" {
		t.Errorf("cancels %v", c)
	}
	// main's turn ends while a sub-agent is on screen
	m.Update(turnDoneMsg{})
	if !strings.Contains(m.statusLine(), "main is ready") {
		t.Errorf("status %q", m.statusLine())
	}
	runCmd(typeLine(m, "/main"))
	if m.viewing != nil {
		t.Error("/main did not go back")
	}
}

func (f *fakeAgent) cancelsCopy() []acp.SessionId {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]acp.SessionId(nil), f.cancels...)
}

func TestAgentsListChooseAndPermissionSwitchesBack(t *testing.T) {
	m, _ := subRig(t, true)
	runCmd(typeLine(m, "/agents"))
	v := m.View().Content
	for _, want := range []string{"main", "agent 1 · running · 1 turn · $0.01 · read the docs", "agent 2 · running"} {
		if !strings.Contains(v, want) {
			t.Errorf("list lacks %q:\n%s", want, v)
		}
	}
	m.key(tea.KeyPressMsg{Code: tea.KeyDown})
	m.key(tea.KeyPressMsg{Code: tea.KeyDown})
	m.key(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.viewing == nil || m.viewing.n != 2 || m.agentsOpen {
		t.Fatalf("enter did not switch to agent 2: %+v", m.viewing)
	}
	runCmd(typeLine(m, "/agents"))
	m.key(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.agentsOpen || m.viewing == nil {
		t.Error("esc should close the list and stay")
	}
	m.Update(permMsg{req: acp.RequestPermissionRequest{SessionId: "main"}, reply: make(chan acp.RequestPermissionResponse, 1)})
	if m.viewing != nil {
		t.Error("permission for main did not switch back")
	}
}

func TestNoSubAgentsWithoutTheMethod(t *testing.T) {
	m, _ := subRig(t, false)
	if m.fetchSubs() != nil || m.agentsLine() != "" {
		t.Error("sub-agents shown for an agent without the method")
	}
	runCmd(typeLine(m, "/agents"))
	if !strings.Contains(text(m, &m.tr), "no sub-agents") {
		t.Errorf("no note:\n%s", text(m, &m.tr))
	}
}

func TestStalePollDoesNotEndASubAgentWeContinued(t *testing.T) {
	m, f := subRig(t, true)
	f.subs = `{"subs":[{"sessionId":"s1","task":"read the docs","state":"done","turns":4,"costUSD":0.03},
{"sessionId":"s2","task":"write the tests","state":"done","turns":1,"costUSD":0}]}`
	m.Update(m.fetchSubs()())
	ends := func() int { return strings.Count(text(m, &m.tr), "agent 1 done") }
	if ends() != 1 {
		t.Fatalf("setup: %d end lines", ends())
	}
	runCmd(typeLine(m, "/agents 1"))
	sb := m.viewing
	m.input.SetValue("go on")
	_, cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter}) // a new turn; not run yet: the turn is still going
	if sb.pending != 1 {
		t.Fatalf("pending %d", sb.pending)
	}
	m.Update(m.fetchSubs()()) // a stale poll: still "done"
	if ends() != 1 || sb.state != "running" || !strings.Contains(m.statusLine(), "working") {
		t.Errorf("stale poll changed the state: %q, %d end lines, %q", sb.state, ends(), m.statusLine())
	}
	runCmd(typeLine(m, "and this"))
	if len(f.prompts) != 1 || string(f.prompts[0].Meta["steer"]) != "true" {
		t.Errorf("second enter was not a steer: %+v", f.prompts)
	}
	updateWith(m, cmd) // the turn returns
	if sb.state != "done" || ends() != 1 {
		t.Errorf("after the turn: %q, %d end lines", sb.state, ends())
	}
	f.subs = strings.ReplaceAll(f.subs, `"state":"done","turns":4`, `"state":"running","turns":4`)
	m.Update(m.fetchSubs()()) // a poll issued before the turn ended
	if sb.state != "done" {
		t.Errorf("stale running poll restarted it: %q", sb.state)
	}
	f.subs = strings.ReplaceAll(f.subs, `"state":"running","turns":4`, `"state":"done","turns":5`)
	m.Update(m.fetchSubs()())
	if ends() != 1 {
		t.Errorf("end line repeated: %d", ends())
	}
	m.agentsOpen = true
	if v := m.agentsListView(); !strings.Contains(v, "agent 1 · done · 5 turns") {
		t.Errorf("/agents after the follow-up: %q", v)
	}
}

// A running sub-agent on screen shows the same readout as main: the time
// its turn has run and the tokens streamed in, ticking each second.
func TestRunningSubAgentShowsTimeAndTokens(t *testing.T) {
	m, _ := subRig(t, true)
	runCmd(typeLine(m, "/agents 1"))
	sb := m.viewing
	if sb == nil || sb.state != "running" {
		t.Fatalf("not viewing a running agent: %+v", sb)
	}
	m.Update(updateMsg{u: acp.UpdateAgentMessageText(strings.Repeat("x", 400)), sid: "s1"})
	m.Update(updateMsg{u: acp.UpdateAgentMessageText(strings.Repeat("y", 400)), sid: "main"}) // not the sub's
	sb.since = time.Now().Add(-75 * time.Second)
	if got := m.activityText(); !strings.Contains(got, "agent 1 working… (1m 15s · ↓ 100 tokens · esc stops)") {
		t.Errorf("status %q", got)
	}
	if m.busy {
		t.Fatal("main is busy")
	}
	if _, cmd := m.Update(workTickMsg{gen: m.workGen}); cmd == nil {
		t.Error("the readout stops ticking while only the sub-agent runs")
	}

	// A new turn in the sub-agent starts the readout again.
	sb.state = "done"
	runCmd(typeLine(m, "again"))
	if got := m.activityText(); !strings.Contains(got, "agent 1 working… (0s · esc stops)") {
		t.Errorf("status after a new turn %q", got)
	}
}

// A sub-agent first seen through its updates counts its turn from then.
func TestSubAgentSeenByItsUpdatesShowsItsTime(t *testing.T) {
	m, _ := subRig(t, true)
	gen := m.workGen
	_, cmd := m.Update(updateMsg{u: acp.UpdateAgentMessageText("hello"), sid: "s9"})
	sb := m.subByID("s9")
	if sb == nil || sb.state != "running" {
		t.Fatalf("no running sub-agent: %+v", sb)
	}
	if sb.since.IsZero() || cmd == nil || m.workGen == gen {
		t.Errorf("since %v, cmd %v, gen %d→%d: the readout does not start", sb.since, cmd != nil, gen, m.workGen)
	}
	runCmd(typeLine(m, "/agents "+fmt.Sprint(sb.n)))
	if got := m.activityText(); !strings.Contains(got, fmt.Sprintf("agent %d working… (0s · ↓ 1 tokens · esc stops", sb.n)) {
		t.Errorf("status %q", got)
	}
}
