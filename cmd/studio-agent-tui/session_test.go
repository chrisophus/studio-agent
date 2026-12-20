package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// cfgAgent offers (or not) the config options and the context methods.
type cfgAgent struct {
	fakeAgent
	offer   bool
	cmu     sync.Mutex
	sets    []acp.SetSessionConfigOptionValueId
	news    []acp.NewSessionRequest
	calls   []string
	params  []any
	model   string
	effort  string
	trim    string // _meta.trim of the set response
	closed  []acp.SessionId
	join    string // the answer to _studio-agent/join
	joinErr error
}

func (f *cfgAgent) options() []acp.SessionConfigOption {
	if !f.offer {
		return nil
	}
	mk := func(id string, cur string, vals ...acp.SessionConfigSelectOption) acp.SessionConfigOption {
		u := acp.SessionConfigSelectOptionsUngrouped(vals)
		o := acp.NewSessionConfigOptionSelect(acp.SessionConfigValueId(cur), acp.SessionConfigSelectOptions{Ungrouped: &u})
		o.Select.Id = acp.SessionConfigId(id)
		return o
	}
	return []acp.SessionConfigOption{
		mk("model", f.model,
			acp.SessionConfigSelectOption{Value: "strong", Name: "strong: claude-opus-5-5"},
			acp.SessionConfigSelectOption{Value: "cheap", Name: "cheap: claude-haiku-5-5"}),
		mk("effort", f.effort,
			acp.SessionConfigSelectOption{Value: "default", Name: "default"},
			acp.SessionConfigSelectOption{Value: "high", Name: "high"}),
	}
}

func (f *cfgAgent) Initialize(ctx context.Context, r acp.InitializeRequest) (acp.InitializeResponse, error) {
	resp, err := f.fakeAgent.Initialize(ctx, r)
	if f.offer {
		resp.Meta = acp.Meta{"context": json.RawMessage("true"), "compact": json.RawMessage("true")}
	}
	return resp, err
}
func (f *cfgAgent) NewSession(_ context.Context, r acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.news = append(f.news, r)
	id := acp.SessionId("main")
	if len(f.news) > 1 {
		id = "second"
	}
	return acp.NewSessionResponse{SessionId: id, ConfigOptions: f.options()}, nil
}
func (f *cfgAgent) SetSessionConfigOption(_ context.Context, r acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.sets = append(f.sets, *r.ValueId)
	if r.ValueId.ConfigId == "model" {
		f.model = string(r.ValueId.Value)
	} else {
		f.effort = string(r.ValueId.Value)
	}
	resp := acp.SetSessionConfigOptionResponse{ConfigOptions: f.options()}
	if f.trim != "" {
		resp.Meta = acp.Meta{"trim": json.RawMessage(f.trim)}
	}
	return resp, nil
}
func (f *cfgAgent) CallExtension(_ context.Context, method string, p any) (json.RawMessage, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.calls, f.params = append(f.calls, method), append(f.params, p)
	switch method {
	case joinMethod:
		return json.RawMessage(f.join), f.joinErr
	case contextMethod:
		return json.RawMessage(`{"used":42000,"limit":300000,"warnAt":200000,"compactAt":250000,"messages":12,"compactions":1,
"parts":{"system":{"tokens":3000},"user":{"tokens":5000},"assistant":{"tokens":9000},"toolOutput":{"tokens":24000},"reasoning":{"tokens":1000}}}`), nil
	case compactMethod:
		return json.RawMessage(`{"before":212000,"after":38000,"by":"x","costUSD":0.04}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func cfgRig(t *testing.T, offer bool) (*model, *cfgAgent) {
	t.Helper()
	f := &cfgAgent{offer: offer, model: "strong", effort: "high"}
	m := newModel(f, options{cwd: "/work"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.connect()())
	return m, f
}

// runLine types a line and delivers the answer of its command.
func runLine(m *model, line string) {
	if cmd := typeLine(m, line); cmd != nil {
		m.Update(cmd())
	}
}

func TestStatusLineModelAndEffort(t *testing.T) {
	m, _ := cfgRig(t, true)
	if s := m.statusLine(); !strings.Contains(s, "ready · opus-5-5 high") {
		t.Errorf("status: %q", s)
	}
	f := &cfgAgent{offer: true, model: "cheap", effort: "default"}
	m.Update(updateMsg{sid: "main", u: acp.SessionUpdate{ConfigOptionUpdate: &acp.SessionConfigOptionUpdate{ConfigOptions: f.options()}}})
	if s := m.statusLine(); !strings.Contains(s, "haiku-5-5") || strings.Contains(s, "default") || strings.Contains(s, "high") {
		t.Errorf("status after update: %q", s)
	}
}

func TestModelCommand(t *testing.T) {
	m, f := cfgRig(t, true)
	f.trim = `{"before":212000,"after":38000,"by":"x","costUSD":0.04}`
	runLine(m, "/model cheap")
	if len(f.sets) != 1 || f.sets[0].ConfigId != "model" || f.sets[0].Value != "cheap" || f.sets[0].SessionId != "main" || f.sets[0].Meta != nil {
		t.Fatalf("sets: %+v", f.sets)
	}
	if got := text(m, &m.tr); !strings.Contains(got, "model: opus-5-5 → haiku-5-5 · context 212k → 38k · $0.04") {
		t.Errorf("note: %s", got)
	}
	runLine(m, "/model strong keep")
	if string(f.sets[1].Meta["trim"]) != "false" {
		t.Errorf("keep: %+v", f.sets[1])
	}
	if got := text(m, &m.tr); !strings.Contains(got, "· context kept") {
		t.Errorf("note: %s", got)
	}
	f.trim = `{"error":"boom"}`
	runLine(m, "/model cheap")
	if got := text(m, &m.tr); !strings.Contains(got, "· trim failed: boom") {
		t.Errorf("note: %s", got)
	}
}

func TestModelList(t *testing.T) {
	m, f := cfgRig(t, true)
	runLine(m, "/model")
	if v := m.View(); !strings.Contains(v, "✓ strong: claude-opus-5-5") || !strings.Contains(v, "cheap: claude-haiku-5-5") {
		t.Errorf("list:\n%s", v)
	}
	m.key(tea.KeyMsg{Type: tea.KeyDown})
	_, cmd := m.key(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(cmd())
	if len(f.sets) != 1 || f.sets[0].Value != "cheap" || f.sets[0].Meta != nil {
		t.Fatalf("sets: %+v", f.sets)
	}
	runLine(m, "/model")
	_, cmd = m.key(tea.KeyMsg{Type: tea.KeyUp})
	_, cmd = m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})
	m.Update(cmd())
	if len(f.sets) != 2 || f.sets[1].Value != "strong" || string(f.sets[1].Meta["trim"]) != "false" {
		t.Fatalf("sets: %+v", f.sets)
	}
	runLine(m, "/effort")
	m.key(tea.KeyMsg{Type: tea.KeyEsc})
	if m.sess.pickKind != "" || len(f.sets) != 2 {
		t.Error("esc did not close the list")
	}
	runLine(m, "/effort default")
	if f.sets[2].ConfigId != "effort" || f.sets[2].Value != "default" {
		t.Errorf("sets: %+v", f.sets)
	}
}

func TestModelCompletion(t *testing.T) {
	m, _ := cfgRig(t, true)
	m.input.SetValue("/model ch")
	cs := m.completions()
	if len(cs) != 1 || cs[0].Name != "model cheap" {
		t.Errorf("completions: %+v", cs)
	}
}

func TestContextAndCompact(t *testing.T) {
	m, f := cfgRig(t, true)
	runLine(m, "/context")
	got := text(m, &m.tr)
	for _, want := range []string{"42k of 300k tokens (14%)", "warning at 200k", "12 messages · 1 compactions", "system", "user", "assistant", "tool output", "reasoning", "█"} {
		if !strings.Contains(got, want) {
			t.Errorf("context lacks %q:\n%s", want, got)
		}
	}
	cmd := typeLine(m, "/compact keep the test names")
	if s := m.statusLine(); !strings.Contains(s, "compacting") {
		t.Errorf("status: %q", s)
	}
	m.Update(cmd())
	p, _ := json.Marshal(f.params[len(f.params)-1])
	if !strings.Contains(string(p), `"note":"keep the test names"`) {
		t.Errorf("params: %s", p)
	}
	if got := text(m, &m.tr); !strings.Contains(got, "context 212k → 38k · $0.04") {
		t.Errorf("note: %s", got)
	}
}

func TestClear(t *testing.T) {
	m, f := cfgRig(t, true)
	m.tr.add(entry{kind: kindUser, text: "hello"})
	runLine(m, "/model cheap")
	f.sets = nil
	runLine(m, "/clear")
	if len(f.news) != 2 || f.news[1].Cwd != "/work" {
		t.Fatalf("news: %+v", f.news)
	}
	if len(f.sets) != 2 || f.sets[0].SessionId != "second" || f.sets[0].Value != "cheap" || f.sets[1].ConfigId != "effort" || f.sets[1].Value != "high" {
		t.Errorf("sets: %+v", f.sets)
	}
	got := text(m, &m.tr)
	if m.sid != "second" || strings.Contains(got, "hello") || !strings.Contains(got, "-resume main") {
		t.Errorf("sid %s, transcript:\n%s", m.sid, got)
	}
	m.busy = true
	runLine(m, "/clear")
	if len(f.news) != 2 {
		t.Error("cleared while busy")
	}
}

func TestNoOptionsNoMethods(t *testing.T) {
	m, f := cfgRig(t, false)
	if s := m.statusLine(); strings.Contains(s, "5-5") {
		t.Errorf("status: %q", s)
	}
	for _, c := range []string{"/model", "/model cheap", "/effort", "/context", "/compact"} {
		n := len(m.tr.entries)
		runLine(m, c)
		if len(m.tr.entries) != n+1 {
			t.Errorf("%s: want one note, got %d", c, len(m.tr.entries)-n)
		}
	}
	if len(f.sets) != 0 || len(f.calls) != 0 || len(f.prompts) != 0 {
		t.Errorf("sent: %+v %v %v", f.sets, f.calls, f.prompts)
	}
}

func (f *cfgAgent) LoadSession(context.Context, acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	return acp.LoadSessionResponse{ConfigOptions: f.options()}, nil
}
func (f *cfgAgent) CloseSession(_ context.Context, r acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	f.cmu.Lock()
	defer f.cmu.Unlock()
	f.closed = append(f.closed, r.SessionId)
	return acp.CloseSessionResponse{}, nil
}

func TestResumedSessionHasOptions(t *testing.T) {
	f := &cfgAgent{offer: true, model: "cheap", effort: "high"}
	m := newModel(f, options{cwd: "/work", resume: "old"})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.connect()())
	if s := m.statusLine(); !strings.Contains(s, "haiku-5-5 high") {
		t.Errorf("status: %q", s)
	}
	runLine(m, "/model strong")
	if len(f.sets) != 1 {
		t.Errorf("sets: %+v", f.sets)
	}
}

func TestWorkingRefusesMessagesAndCommands(t *testing.T) {
	m, f := cfgRig(t, true)
	m.sess.working = "compacting"
	for _, c := range []string{"hello", "/model cheap", "/effort high", "/compact", "/clear"} {
		n := len(m.tr.entries)
		m.input.SetValue(c)
		_, cmd := m.key(tea.KeyMsg{Type: tea.KeyEnter})
		if cmd != nil {
			t.Errorf("%s: sent something", c)
		}
		if m.input.Value() != c {
			t.Errorf("%s: input was cleared", c)
		}
		if len(m.tr.entries) != n+1 || !strings.Contains(m.tr.entries[n].text, "wait for compacting to finish") {
			t.Errorf("%s: no note", c)
		}
	}
	if len(f.sets) != 0 || len(f.news) != 1 || len(f.prompts) != 0 {
		t.Error("something was sent")
	}
}

func TestSessionCommandsInSubView(t *testing.T) {
	m, f := cfgRig(t, true)
	m.subsOn = true
	m.applySubs([]subJSON{{SessionId: "s1", Task: "t", State: "running"}})
	m.switchTo(m.subs[0])
	for _, c := range []string{"/model cheap", "/effort high", "/context", "/compact", "/clear"} {
		cmd := typeLine(m, c)
		if cmd != nil {
			t.Errorf("%s: sent something", c)
		}
		if got := text(m, &m.subs[0].tr); !strings.Contains(got, "this applies to the main session; /main switches back") {
			t.Errorf("%s: no note:\n%s", c, got)
		}
	}
	if len(f.sets) != 0 || len(f.calls) != 0 || len(f.prompts) != 0 || len(f.news) != 1 {
		t.Error("something was sent")
	}
}

func TestClearClosesTheOldSession(t *testing.T) {
	m, f := cfgRig(t, true)
	m.running = []string{"job 1: sleep 100"}
	runLine(m, "/clear")
	if len(f.closed) != 1 || f.closed[0] != "main" {
		t.Errorf("closed: %v", f.closed)
	}
	if got := text(m, &m.tr); !strings.Contains(got, "its background jobs were stopped") {
		t.Errorf("note: %s", got)
	}
}
