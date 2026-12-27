package acpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// startBusy starts a prompt that runs until cancelled and returns when its
// command is running.
func startBusy(t *testing.T) (conn *acp.ClientSideConnection, id acp.SessionId, done chan error) {
	t.Helper()
	cmd := "touch started; sleep 30"
	f := fakellm.New(t, fakellm.Step{Commands: []string{cmd}}, fakellm.Step{Text: "done"})
	conn, _, _ = confirmSetup(t, f, nil, choose(optReject))
	cwd := t.TempDir()
	id = newSession(t, conn, cwd, nil).SessionId
	done = make(chan error, 1)
	go func() {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(cwd, "started")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("command never started")
		}
	}
}

// A session at work on a turn loads (a client attaching to a kept agent
// does that), and the turn goes on.
func TestLoadBusySessionLoadsAndTheTurnGoesOn(t *testing.T) {
	conn, id, done := startBusy(t)
	_, err := conn.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: t.TempDir(),
		McpServers: []acp.McpServer{{Stdio: &acp.McpServerStdio{Name: "x", Command: "true", Args: []string{}, Env: []acp.EnvVariable{}}}}})
	if err != nil {
		t.Errorf("load of a busy session: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("the turn ended at the load: %v", err)
	default:
	}
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestDeleteBusySessionCancelsThenDeletes(t *testing.T) {
	conn, id, done := startBusy(t)
	start := time.Now()
	if _, err := conn.DeleteSession(context.Background(), acp.DeleteSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 20*time.Second {
		t.Error("delete waited for the command to finish")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("prompt still running 5s after delete returned")
	}
	if _, err := os.Stat(filepath.Join(agent.Home(), "sessions", string(id))); !os.IsNotExist(err) {
		t.Errorf("session directory still there: %v", err)
	}
}

func TestCloseBusySessionWaitsForPrompt(t *testing.T) {
	conn, id, done := startBusy(t)
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("prompt still running 5s after close returned")
	}
}

func TestListSessionsIsSortedAndTitled(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	f := fakellm.New(t, fakellm.Step{Text: "a"}, fakellm.Step{Text: "b"})
	conn, _ := connect(t, f)
	ctx := context.Background()
	var ids []acp.SessionId
	for _, text := range []string{"first ticket", strings.Repeat("é", 100)} {
		s, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: s.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(text)}}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, s.SessionId)
		time.Sleep(20 * time.Millisecond)
	}
	// A session whose tier has no key is still listed.
	t.Setenv("TEST_KEY", "")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(agent.Home(), "sessions", string(ids[0]), "meta.json"), old, old); err != nil {
		t.Fatal(err)
	}
	resp, err := conn.ListSessions(ctx, acp.ListSessionsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Sessions) != 2 || resp.Sessions[0].SessionId != ids[1] || resp.Sessions[1].SessionId != ids[0] {
		t.Fatalf("order: %+v", resp.Sessions)
	}
	if got := resp.Sessions[1].Title; got == nil || *got != "first ticket" {
		t.Errorf("title: %v", got)
	}
	if got := resp.Sessions[0].Title; got == nil || !strings.HasSuffix(*got, " …") || len(*got) > 130 || strings.ContainsRune(*got, '\uFFFD') {
		t.Errorf("long title: %v", got)
	}
	if resp.Sessions[0].UpdatedAt == nil {
		t.Error("no updatedAt")
	}
}

func TestTitleDoesNotSplitACharacter(t *testing.T) {
	got := title(strings.Repeat("é", 100))
	if !strings.HasSuffix(got, " …") || strings.ContainsRune(got, '\uFFFD') {
		t.Errorf("title: %q", got)
	}
}

func TestContextAndCompactMethods(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	for range 2 {
		if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := conn.CallExtension(context.Background(), ContextMethod, map[string]any{"sessionId": id})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"used"`, `"limit"`, `"window"`, `"warnAt"`, `"compactAt"`, `"messages"`, `"compactions"`, `"parts"`, `"toolOutput"`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("context answer lacks %s: %s", k, raw)
		}
	}
	raw, err = conn.CallExtension(context.Background(), CompactMethod, map[string]any{"sessionId": id})
	if err != nil || !strings.Contains(string(raw), `"skipped":"nothing to compact"`) {
		t.Errorf("compact on two turns: %s, %v", raw, err)
	}
}

func TestCompactRefusedWhileBusy(t *testing.T) {
	conn, id, done := startBusy(t)
	_, err := conn.CallExtension(context.Background(), CompactMethod, map[string]any{"sessionId": id})
	if err == nil || !strings.Contains(err.Error(), "working on a prompt") {
		t.Errorf("compact of a busy session: %v", err)
	}
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestContextAnswersWhilePromptRuns(t *testing.T) {
	var steps []fakellm.Step
	for range 6 {
		steps = append(steps, fakellm.Step{Commands: []string{"sleep 0.1"}, Usage: &fakellm.Usage{In: 100}})
	}
	steps = append(steps, fakellm.Step{Text: "done"})
	f := fakellm.New(t, steps...)
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	done := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	for n := 0; ; n++ {
		raw, err := conn.CallExtension(context.Background(), ContextMethod, map[string]any{"sessionId": id})
		if err != nil || !strings.Contains(string(raw), `"parts"`) {
			t.Fatalf("context during a prompt: %s, %v", raw, err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if n < 3 {
				t.Errorf("only %d context calls while the prompt ran", n)
			}
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// A session busy with something other than a turn (a config change, a
// compaction, a join) has no turn whose end a client would hear of: a load
// waits for it instead of reporting a woken turn that never ends.
func TestLoadWaitsForABusySessionWithNoTurn(t *testing.T) {
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t)
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	ctx := context.Background()
	s := newServer(ctx, cfg)
	created, err := s.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.SessionId
	s.mu.Lock()
	s.busy[id] = true // held, as a config change holds it; no prompt runs
	s.mu.Unlock()
	loaded := make(chan error, 1)
	go func() {
		_, err := s.LoadSession(ctx, acp.LoadSessionRequest{SessionId: id, Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
		loaded <- err
	}()
	select {
	case err := <-loaded:
		t.Fatalf("load returned while the session was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	s.mu.Lock()
	delete(s.busy, id)
	s.mu.Unlock()
	select {
	case err := <-loaded:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("load still waiting 5s after the session was released")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adopted[id] || s.waking[id] || s.busy[id] {
		t.Errorf("after the load: adopted %v, waking %v, busy %v; want all false", s.adopted[id], s.waking[id], s.busy[id])
	}
}

// A client that loads a session whose turn has not yet added its prompt to
// the conversation (it is starting MCP servers, compacting or choosing a
// tier) is still shown the prompt, after the saved conversation.
func TestLoadBeforeTheTurnAddsItsPromptShowsThePrompt(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "done"})
	conn, rec := connect(t, f)
	cwd := t.TempDir()
	ctx := context.Background()
	// An MCP server that never answers holds the turn before its prompt is added.
	hang := acp.McpServer{Stdio: &acp.McpServerStdio{Name: "hang", Command: "sh",
		Args: []string{"-c", "touch " + filepath.Join(cwd, "started") + "; sleep 30"}, Env: []acp.EnvVariable{}}}
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{hang}})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.SessionId
	done := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("file an issue please")}})
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(cwd, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the MCP server never started")
		}
	}
	rec.mu.Lock()
	rec.updates = nil
	rec.mu.Unlock()
	if _, err := conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: id, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	var user strings.Builder
	for _, u := range rec.updates {
		if u.UserMessageChunk != nil && u.UserMessageChunk.Content.Text != nil {
			user.WriteString(u.UserMessageChunk.Content.Text.Text)
		}
	}
	rec.mu.Unlock()
	if !strings.Contains(user.String(), "file an issue please") {
		t.Errorf("replayed user text = %q, want the turn's prompt", user.String())
	}
	if _, err := conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
}

// A command the person typed runs between prompts with no model call.
func TestRunMethodRunsWithoutTheModel(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	raw, err := conn.CallExtension(context.Background(), RunMethod, map[string]any{"sessionId": id, "command": "echo hi"})
	if err != nil || !strings.Contains(string(raw), `"output":"hi`) || !strings.Contains(string(raw), `"exit":0`) {
		t.Fatalf("run: %s, %v", raw, err)
	}
	if f.Requests() != 0 {
		t.Errorf("the model was called %d times", f.Requests())
	}
	if _, err := conn.CallExtension(context.Background(), RunMethod, map[string]any{"sessionId": id, "command": "  "}); err == nil {
		t.Error("a blank command ran")
	}
}

func TestRunMethodRefusedWhileBusy(t *testing.T) {
	conn, id, done := startBusy(t)
	_, err := conn.CallExtension(context.Background(), RunMethod, map[string]any{"sessionId": id, "command": "echo hi"})
	if err == nil || !strings.Contains(err.Error(), "working on a prompt") {
		t.Errorf("run on a busy session: %v", err)
	}
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
}

// Undo is refused while a turn runs, on the session itself and on another one
// in the same directory.
func TestUndoRefusedWhileWorking(t *testing.T) {
	conn, id, done := startBusy(t)
	if _, err := conn.CallExtension(context.Background(), UndoMethod, map[string]any{"sessionId": id}); err == nil || !strings.Contains(err.Error(), "is working in this directory") {
		t.Errorf("undo: %v", err)
	}
	// The turn writes in the session's directory until it ends.
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
}

// startCompaction fills a session with turns, then starts a compaction whose
// model call hangs, and returns when that call is under way.
func startCompaction(t *testing.T) (conn *acp.ClientSideConnection, id acp.SessionId, f *fakellm.Model, done chan error) {
	t.Helper()
	var steps []fakellm.Step
	for range 8 {
		steps = append(steps, fakellm.Step{Text: "ok"})
	}
	steps = append(steps, fakellm.Step{Text: "never", Delay: time.Hour})
	f = fakellm.New(t, steps...).Then(fakellm.Step{Text: "ok"})
	conn, _, _ = confirmSetup(t, f, nil, choose(optReject))
	id = newSession(t, conn, t.TempDir(), nil).SessionId
	for range 8 {
		if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
			t.Fatal(err)
		}
	}
	done = make(chan error, 1)
	go func() {
		_, err := conn.CallExtension(context.Background(), CompactMethod, map[string]any{"sessionId": id})
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); f.Requests() < 9; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("compaction never called the model")
		}
	}
	return conn, id, f, done
}

func messageCount(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId) string {
	t.Helper()
	raw, err := conn.CallExtension(context.Background(), ContextMethod, map[string]any{"sessionId": id})
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Messages json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &c); err != nil || len(c.Messages) == 0 {
		t.Fatalf("context answer: %s, %v", raw, err)
	}
	return string(c.Messages)
}

func TestCancelStopsACompaction(t *testing.T) {
	conn, id, _, done := startCompaction(t)
	before := messageCount(t, conn, id)
	start := time.Now()
	if err := conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "compaction failed") {
			t.Errorf("cancelled compaction: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("compaction still running 10s after session/cancel")
	}
	if time.Since(start) > 5*time.Second {
		t.Error("cancel was slow")
	}
	if got := messageCount(t, conn, id); got != before {
		t.Errorf("transcript changed: %s, was %s", got, before)
	}
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("again")}}); err != nil {
		t.Errorf("prompt after a cancelled compaction: %v", err)
	}
}

func TestCloseDoesNotWaitForACompaction(t *testing.T) {
	conn, id, _, done := startCompaction(t)
	closed := make(chan error, 1)
	go func() {
		_, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id})
		closed <- err
	}()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("close waited for the model call")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("compaction still running after close")
	}
}

// A load during a compaction waits for it, as it did before the compaction
// could be cancelled.
func TestLoadWaitsForACompaction(t *testing.T) {
	conn, id, _, done := startCompaction(t)
	loaded := make(chan error, 1)
	go func() {
		_, err := conn.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
		loaded <- err
	}()
	select {
	case err := <-loaded:
		t.Fatalf("load returned during the compaction: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
	select {
	case err := <-loaded:
		if err != nil {
			t.Errorf("load after the compaction: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("load never finished")
	}
}
