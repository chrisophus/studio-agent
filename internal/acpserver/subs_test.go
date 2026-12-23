package acpserver

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// idRecorder counts the updates it gets under each session id.
type idRecorder struct {
	recorder
	idMu sync.Mutex
	ids  map[acp.SessionId]int
}

func (r *idRecorder) SessionUpdate(ctx context.Context, n acp.SessionNotification) error {
	r.idMu.Lock()
	if r.ids == nil {
		r.ids = map[acp.SessionId]int{}
	}
	if n.Update.AvailableCommandsUpdate == nil {
		r.ids[n.SessionId]++
	}
	r.idMu.Unlock()
	return r.recorder.SessionUpdate(ctx, n)
}

func (r *idRecorder) count(id acp.SessionId) int {
	r.idMu.Lock()
	defer r.idMu.Unlock()
	return r.ids[id]
}

func (r *idRecorder) others(id acp.SessionId) []acp.SessionId {
	r.idMu.Lock()
	defer r.idMu.Unlock()
	var out []acp.SessionId
	for k := range r.ids {
		if k != id {
			out = append(out, k)
		}
	}
	return out
}

// realBinary puts a studio-agent built from this repository on PATH, so that
// commands the model runs can start helpers.
func realBinary(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	out, err := exec.Command("go", "build", "-o", filepath.Join(bin, "studio-agent"), "../../cmd/studio-agent").CombinedOutput()
	if err != nil {
		t.Fatalf("building studio-agent: %v\n%s", err, out)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(agent.SetExecutable(func() (string, error) { return filepath.Join(bin, "studio-agent"), nil }))
	t.Setenv("STUDIO_AGENT_CONFIG", filepath.Join(t.TempDir(), "absent.json"))
}

func subSetup(t *testing.T, caps bool, script ...fakellm.Step) (*acp.ClientSideConnection, *idRecorder, *fakellm.Model, acp.NewSessionResponse, string) {
	t.Helper()
	realBinary(t)
	f := fakellm.New(t, script...)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
		"medium": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	rec := &idRecorder{}
	var c acp.ClientCapabilities
	if caps {
		c.Meta = meta(map[string]any{"subSessions": true})
	}
	conn := connectCaps(t, cfg, rec, c)
	cwd := t.TempDir()
	return conn, rec, f, newSession(t, conn, cwd, nil), cwd
}

type subRow struct {
	SessionId string  `json:"sessionId"`
	Task      string  `json:"task"`
	Tier      string  `json:"tier"`
	State     string  `json:"state"`
	Turns     int     `json:"turns"`
	CostUSD   float64 `json:"costUSD"`
	StartedAt string  `json:"startedAt"`
	Fork      bool    `json:"fork"`
	Number    int     `json:"number"`
}

func listSubs(t *testing.T, conn *acp.ClientSideConnection, parent acp.SessionId) []subRow {
	t.Helper()
	raw, err := conn.CallExtension(context.Background(), SubsMethod, map[string]any{"sessionId": parent})
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Subs []subRow }
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out.Subs
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

const subWait = "touch started; while [ ! -f go ]; do sleep 0.05; done"

func promptAsync(conn *acp.ClientSideConnection, id acp.SessionId, text string) chan error {
	done := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
		done <- err
	}()
	return done
}

func TestSubAgentIsASession(t *testing.T) {
	conn, rec, f, sess, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent sub "look around"`}},
		fakellm.Step{Commands: []string{subWait}},
		fakellm.Step{Text: "sub reply"},
		fakellm.Step{Text: "parent done"},
		fakellm.Step{Text: "continued reply"},
	)
	parent := sess.SessionId
	done := promptAsync(conn, parent, "go")
	waitFor(t, "the sub-agent's command", func() bool { _, err := os.Stat(filepath.Join(cwd, "started")); return err == nil })
	subs := listSubs(t, conn, parent)
	if len(subs) != 1 || subs[0].State != "running" || subs[0].Task != "look around" || subs[0].Tier != "medium" {
		t.Fatalf("subs while running: %+v", subs)
	}
	sub := acp.SessionId(subs[0].SessionId)
	if sub == parent {
		t.Fatal("sub-agent has its parent's id")
	}
	waitFor(t, "updates under the sub-agent's id", func() bool { return rec.count(sub) > 0 })
	list, err := conn.ListSessions(context.Background(), acp.ListSessionsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Sessions {
		if s.SessionId == sub {
			t.Error("session/list shows the sub-agent")
		}
	}
	// A steer reaches the sub-agent's next model call.
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: sub, Prompt: []acp.ContentBlock{acp.TextBlock("turn left")}, Meta: meta(map[string]any{"steer": true})}); err != nil {
		t.Fatalf("steer: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if msgs := f.Messages(2); !strings.Contains(msgs[len(msgs)-1], "turn left") {
		t.Errorf("the sub-agent's next call lacks the steer: %v", msgs)
	}
	subs = listSubs(t, conn, parent)
	if len(subs) != 1 || subs[0].State != "done" || subs[0].Turns < 1 || subs[0].CostUSD <= 0 {
		t.Fatalf("subs after: %+v", subs)
	}
	data, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(sub), "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m agent.Meta
	if err := json.Unmarshal(data, &m); err != nil || m.Parent != string(parent) {
		t.Errorf("meta.json parent = %q (%v)", m.Parent, err)
	}
	events, _ := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(parent), agent.EventsFile))
	if !strings.Contains(string(events), `"type":"sub_start"`) || !strings.Contains(string(events), `"type":"sub_end"`) {
		t.Errorf("parent's events lack sub_start/sub_end: %s", events)
	}

	// A prompt to the ended sub-agent runs a turn; the parent pays, is not told.
	dir := filepath.Join(agent.Home(), "sessions", string(parent))
	before, parentUpdates := agent.LedgerCost(dir), rec.count(parent)
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: sub, Prompt: []acp.ContentBlock{acp.TextBlock("one more thing")}}); err != nil {
		t.Fatal(err)
	}
	if after := agent.LedgerCost(dir); after <= before {
		t.Errorf("parent's ledger did not grow: %v -> %v", before, after)
	}
	if rec.count(parent) != parentUpdates {
		t.Error("the parent got updates from the sub-agent's new turn")
	}
	if got := listSubs(t, conn, parent); got[0].State != "done" {
		t.Errorf("state after continued turn: %+v", got)
	}
}

func TestSubAgentCancel(t *testing.T) {
	conn, _, f, sess, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent sub "wait"`}},
		fakellm.Step{Commands: []string{subWait}},
		fakellm.Step{Text: "parent done"},
	)
	parent := sess.SessionId
	done := promptAsync(conn, parent, "go")
	waitFor(t, "the sub-agent's command", func() bool { _, err := os.Stat(filepath.Join(cwd, "started")); return err == nil })
	sub := acp.SessionId(listSubs(t, conn, parent)[0].SessionId)
	if err := conn.Cancel(context.Background(), acp.CancelNotification{SessionId: sub}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	msgs := f.Messages(2)
	if !strings.Contains(msgs[len(msgs)-1], "the sub-agent was stopped by the user before it finished; do not start it again unless asked") {
		t.Errorf("parent's command result: %v", msgs)
	}
	events, _ := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(parent), agent.EventsFile))
	if !strings.Contains(string(events), `"by":"driver"`) || !strings.Contains(string(events), `"stop":"cancelled"`) {
		t.Errorf("sub_end lacks by driver: %s", events)
	}
	if got := listSubs(t, conn, parent); got[0].State != "cancelled" {
		t.Errorf("state: %+v", got)
	}
}

func TestParentCancelKeepsTheOldSubAgentText(t *testing.T) {
	conn, _, _, sess, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent sub "wait"`}},
		fakellm.Step{Commands: []string{subWait}},
		fakellm.Step{Text: "parent done"},
	)
	parent := sess.SessionId
	done := promptAsync(conn, parent, "go")
	waitFor(t, "the sub-agent's command", func() bool { _, err := os.Stat(filepath.Join(cwd, "started")); return err == nil })
	if err := conn.Cancel(context.Background(), acp.CancelNotification{SessionId: parent}); err != nil {
		t.Fatal(err)
	}
	<-done
	// Close the session so the sub-agent stops writing before the temp dir is removed.
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: parent}); err != nil {
		t.Fatal(err)
	}
	events, _ := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(parent), agent.EventsFile))
	if strings.Contains(string(events), `"by":"driver"`) {
		t.Errorf("by driver on a parent cancel: %s", events)
	}
}

func TestSubAgentInvisibleWithoutCapability(t *testing.T) {
	conn, rec, _, sess, _ := subSetup(t, false,
		fakellm.Step{Commands: []string{`studio-agent sub "look around"`}},
		fakellm.Step{Text: "sub reply"},
		fakellm.Step{Text: "parent done"},
	)
	prompt(t, conn, sess.SessionId, "go")
	if o := rec.others(sess.SessionId); len(o) > 0 {
		t.Errorf("updates under other session ids: %v", o)
	}
	if got := listSubs(t, conn, sess.SessionId); len(got) != 0 {
		t.Errorf("subs: %+v", got)
	}
}

func TestClosingTheParentStopsAContinuedSubAgentTurn(t *testing.T) {
	conn, _, _, sess, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent sub "quick"`}},
		fakellm.Step{Text: "sub reply"},
		fakellm.Step{Text: "parent done"},
		fakellm.Step{Commands: []string{"touch continued; while [ ! -f never ]; do sleep 0.05; done"}},
	)
	parent := sess.SessionId
	prompt(t, conn, parent, "go")
	sub := acp.SessionId(listSubs(t, conn, parent)[0].SessionId)
	type result struct {
		resp acp.PromptResponse
		err  error
	}
	got := make(chan result, 1)
	go func() {
		resp, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: sub, Prompt: []acp.ContentBlock{acp.TextBlock("again")}})
		got <- result{resp, err}
	}()
	waitFor(t, "the continued turn's command", func() bool { _, err := os.Stat(filepath.Join(cwd, "continued")); return err == nil })
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: parent}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if r.err != nil || r.resp.StopReason != acp.StopReasonCancelled {
			t.Fatalf("continued prompt: %+v, %v", r.resp, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the sub-agent's turn did not end after CloseSession returned")
	}
	// Nothing writes to the sub-agent's directory any more.
	dir := filepath.Join(agent.Home(), "sessions", string(sub))
	snapshot := func() string {
		var b strings.Builder
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			fi, _ := e.Info()
			b.WriteString(e.Name() + " " + fi.ModTime().String() + "\n")
		}
		return b.String()
	}
	before := snapshot()
	time.Sleep(300 * time.Millisecond)
	if after := snapshot(); after != before {
		t.Errorf("the sub-agent's directory changed after the close:\n%s\n--\n%s", before, after)
	}
}

func TestListShowsSubAgentsOnlyWithTheCapability(t *testing.T) {
	for _, caps := range []bool{false, true} {
		conn, _, _, sess, _ := subSetup(t, caps,
			fakellm.Step{Commands: []string{`studio-agent sub "look"`}},
			fakellm.Step{Text: "sub reply"},
			fakellm.Step{Text: "parent done"},
		)
		prompt(t, conn, sess.SessionId, "go")
		list, err := conn.ListSessions(context.Background(), acp.ListSessionsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if want := 2; caps == false && len(list.Sessions) != want {
			t.Errorf("without the capability the list has %d sessions, want %d", len(list.Sessions), want)
		}
		if caps && len(list.Sessions) != 1 {
			t.Errorf("with the capability the list has %d sessions, want 1", len(list.Sessions))
		}
	}
}

func TestClosingASubAgentByItsOwnIdForgetsIt(t *testing.T) {
	conn, _, _, sess, _ := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent sub "look"`}},
		fakellm.Step{Text: "sub reply"},
		fakellm.Step{Text: "parent done"},
	)
	prompt(t, conn, sess.SessionId, "go")
	sub := acp.SessionId(listSubs(t, conn, sess.SessionId)[0].SessionId)
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: sub}); err != nil {
		t.Fatal(err)
	}
	if got := listSubs(t, conn, sess.SessionId); len(got) != 0 {
		t.Errorf("a closed sub-agent is still listed: %+v", got)
	}
}

func TestContextMethodWorksOnASubAgent(t *testing.T) {
	conn, _, _, sess, _ := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent sub "look"`}},
		fakellm.Step{Text: "sub reply"},
		fakellm.Step{Text: "parent done"},
	)
	prompt(t, conn, sess.SessionId, "go")
	sub := listSubs(t, conn, sess.SessionId)[0].SessionId
	raw, err := conn.CallExtension(context.Background(), ContextMethod, map[string]any{"sessionId": sub})
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	if err := json.Unmarshal(raw, &info); err != nil || len(info) == 0 {
		t.Errorf("context of a sub-agent: %s (%v)", raw, err)
	}
}

// A fork asked for as a sub-agent is listed with the session it was copied
// from; a plain fork is not.
func TestForkAsSubIsListed(t *testing.T) {
	conn, _, _, parent, cwd := subSetup(t, true)
	ctx := context.Background()
	plain, err := conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: parent.SessionId, Cwd: cwd, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := listSubs(t, conn, parent.SessionId); len(got) != 0 {
		t.Fatalf("a plain fork is listed: %v (%s)", got, plain.SessionId)
	}
	fork, err := conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: parent.SessionId, Cwd: cwd, McpServers: []acp.McpServer{},
		Meta: acp.Meta{"asSub": json.RawMessage("true"), "task": json.RawMessage(`"look elsewhere"`)}})
	if err != nil {
		t.Fatal(err)
	}
	got := listSubs(t, conn, parent.SessionId)
	if len(got) != 1 || got[0].SessionId != string(fork.SessionId) || got[0].Task != "fork: look elsewhere" || got[0].State != "done" || !got[0].Fork {
		t.Errorf("subs: %+v", got)
	}
}

// A fork that was neither joined nor closed is listed again, and can be
// joined, after the agent restarts and the parent is resumed; one that was
// joined or closed is not.
func TestForksSurviveARestart(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "the parent answers"},
		fakellm.Step{Text: "the fork found the cause"},
		fakellm.Step{Text: "NOTE: the cause is in parse.go"},
	)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	var caps acp.ClientCapabilities
	caps.Meta = meta(map[string]any{"subSessions": true})
	conn := connectCaps(t, cfg, &idRecorder{}, caps)
	cwd := t.TempDir()
	parent := newSession(t, conn, cwd, nil).SessionId
	send(t, conn, parent, "main work")
	ctx := context.Background()
	asSub := func(task string) acp.SessionId {
		r, err := conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{},
			Meta: acp.Meta{"asSub": json.RawMessage("true"), "sideThread": json.RawMessage("true"), "task": json.RawMessage(strconv.Quote(task))}})
		if err != nil {
			t.Fatal(err)
		}
		return r.SessionId
	}
	open, closed := asSub("open one"), asSub("closed one")
	send(t, conn, open, "why does it fail?")
	if _, err := conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: closed}); err != nil {
		t.Fatal(err)
	}
	before := listSubs(t, conn, parent)
	if len(before) != 1 || before[0].Number == 0 {
		t.Fatalf("subs before the restart: %+v", before)
	}

	// The agent restarts: a new server over the same sessions on disk.
	conn2 := connectCaps(t, cfg, &idRecorder{}, caps)
	if _, err := conn2.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	got := listSubs(t, conn2, parent)
	if len(got) != 1 || got[0].SessionId != string(open) || got[0].State != "done" || !got[0].Fork || !strings.HasPrefix(got[0].Task, "fork: ") {
		t.Fatalf("subs after the restart: %+v", got)
	}
	if got[0].Number != before[0].Number {
		t.Errorf("restored fork is agent %d, was %d", got[0].Number, before[0].Number)
	}
	later, err := conn2.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{}, Meta: acp.Meta{"asSub": json.RawMessage("true"), "task": json.RawMessage(`"later"`)}})
	if err != nil {
		t.Fatal(err)
	}
	var laterN int
	if err := json.Unmarshal(later.Meta["agentNumber"], &laterN); err != nil || laterN <= before[0].Number {
		t.Errorf("a fork after the restart is agent %d (%v), want above %d", laterN, err, before[0].Number)
	}
	// Closed again, so the joined-fork check below sees only the joined one.
	if _, err := conn2.CloseSession(ctx, acp.CloseSessionRequest{SessionId: later.SessionId}); err != nil {
		t.Fatal(err)
	}
	r, err := join(t, conn2, map[string]any{"sessionId": open, "parentSessionId": parent})
	if err != nil || r.Delivered != "conversation" || !strings.Contains(r.Summary, "NOTE: the cause is in parse.go") {
		t.Fatalf("join after the restart: %+v (%v)", r, err)
	}

	// A joined fork is not listed by yet another restart.
	conn3 := connectCaps(t, cfg, &idRecorder{}, caps)
	if _, err := conn3.LoadSession(ctx, acp.LoadSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	if got := listSubs(t, conn3, parent); len(got) != 0 {
		t.Errorf("a joined fork is listed again: %+v", got)
	}
}

func TestRestoredForkCloseSticks(t *testing.T) {
	llm.Retries = 0
	f := fakellm.New(t, fakellm.Step{Text: "the parent answers"})
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	var caps acp.ClientCapabilities
	caps.Meta = meta(map[string]any{"subSessions": true})
	conn := connectCaps(t, cfg, &idRecorder{}, caps)
	cwd := t.TempDir()
	parent := newSession(t, conn, cwd, nil).SessionId
	send(t, conn, parent, "main work")
	ctx := context.Background()
	r, err := conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{},
		Meta: acp.Meta{"asSub": json.RawMessage("true"), "sideThread": json.RawMessage("true"), "task": json.RawMessage(`"x"`)}})
	if err != nil {
		t.Fatal(err)
	}
	conn2 := connectCaps(t, cfg, &idRecorder{}, caps)
	if _, err := conn2.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	if got := listSubs(t, conn2, parent); len(got) != 1 {
		t.Fatalf("restored forks: %+v", got)
	}
	if _, err := conn2.CloseSession(ctx, acp.CloseSessionRequest{SessionId: r.SessionId}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn2.Prompt(ctx, acp.PromptRequest{SessionId: r.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("more")}}); err == nil {
		t.Error("a closed restored fork still takes a prompt")
	}
	conn3 := connectCaps(t, cfg, &idRecorder{}, caps)
	if _, err := conn3.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	if got := listSubs(t, conn3, parent); len(got) != 0 {
		t.Errorf("a closed fork is listed again: %+v", got)
	}
}

// An agent number is never reused in a session: not after the fork ended, and
// not after the agent restarted (a new server on the same home).
func TestAgentNumbersSurviveARestart(t *testing.T) {
	conn, _, f, parent, cwd := subSetup(t, true)
	ctx := context.Background()
	asSub := func(c *acp.ClientSideConnection, id acp.SessionId, task string) subRow {
		t.Helper()
		fork, err := c.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: id, Cwd: cwd, McpServers: []acp.McpServer{},
			Meta: acp.Meta{"asSub": json.RawMessage("true"), "task": json.RawMessage(`"` + task + `"`)}})
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := json.Unmarshal(fork.Meta["agentNumber"], &n); err != nil {
			t.Fatalf("the fork reply has no agentNumber: %v", fork.Meta)
		}
		for _, r := range listSubs(t, c, id) {
			if r.SessionId == string(fork.SessionId) {
				if r.Number != n {
					t.Errorf("listed as agent %d, the fork reply said %d", r.Number, n)
				}
				return r
			}
		}
		t.Fatalf("fork %s not listed", fork.SessionId)
		return subRow{}
	}
	if got := asSub(conn, parent.SessionId, "one"); got.Number != 1 {
		t.Errorf("first fork is agent %d", got.Number)
	}
	if got := asSub(conn, parent.SessionId, "two"); got.Number != 2 {
		t.Errorf("second fork is agent %d", got.Number)
	}

	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	conn2 := connectCaps(t, cfg, &idRecorder{}, acp.ClientCapabilities{Meta: meta(map[string]any{"subSessions": true})})
	if _, err := conn2.LoadSession(ctx, acp.LoadSessionRequest{SessionId: parent.SessionId, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	// The forks were never joined or closed: listed again, with their numbers.
	if got := listSubs(t, conn2, parent.SessionId); len(got) != 2 || got[0].Number != 1 || got[1].Number != 2 {
		t.Fatalf("a restarted agent lists %v", got)
	}
	if got := asSub(conn2, parent.SessionId, "three"); got.Number != 3 {
		t.Errorf("the fork after a restart is agent %d, want 3", got.Number)
	}
}

// A fork made before agent numbers were recorded is listed again with a number
// of its own, which no fork made afterwards shares.
func TestRestoredForkWithoutANumberGetsOne(t *testing.T) {
	llm.Retries = 0
	f := fakellm.New(t, fakellm.Step{Text: "the parent answers"})
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	var caps acp.ClientCapabilities
	caps.Meta = meta(map[string]any{"subSessions": true})
	conn := connectCaps(t, cfg, &idRecorder{}, caps)
	cwd := t.TempDir()
	parent := newSession(t, conn, cwd, nil).SessionId
	send(t, conn, parent, "main work")
	ctx := context.Background()
	r, err := conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{},
		Meta: acp.Meta{"asSub": json.RawMessage("true"), "sideThread": json.RawMessage("true"), "task": json.RawMessage(`"x"`)}})
	if err != nil {
		t.Fatal(err)
	}
	// The parent's log as an older build left it: no sub_number events.
	log := filepath.Join(agent.Home(), "sessions", string(parent), agent.EventsFile)
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" && !strings.Contains(l, `"sub_number"`) {
			kept = append(kept, l)
		}
	}
	if err := os.WriteFile(log, []byte(strings.Join(kept, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn2 := connectCaps(t, cfg, &idRecorder{}, caps)
	if _, err := conn2.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	got := listSubs(t, conn2, parent)
	if len(got) != 1 || got[0].SessionId != string(r.SessionId) || got[0].Number <= 0 {
		t.Fatalf("restored forks: %+v", got)
	}
	later, err := conn2.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{}, Meta: acp.Meta{"asSub": json.RawMessage("true"), "task": json.RawMessage(`"later"`)}})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := json.Unmarshal(later.Meta["agentNumber"], &n); err != nil || n == got[0].Number || n <= 0 {
		t.Errorf("a fork after the restore is agent %d (%v), the restored one is %d", n, err, got[0].Number)
	}
}
