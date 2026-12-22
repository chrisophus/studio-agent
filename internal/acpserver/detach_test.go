package acpserver

import (
	"context"
	"encoding/json"
	"io"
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

// leaveDuringATurn starts a turn whose command waits for a while, detaches
// once the command has started, then closes the client's ends of the pipes
// as a quitting TUI does. It returns the
// session's directory, the command's work directory and a channel closed
// when Serve returns.
func leaveDuringATurn(t *testing.T) (sessDir, work string, served <-chan struct{}) {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"touch started; sleep 1; touch finished"}},
		fakellm.Step{Text: "All done while you were away."},
	)
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	conn, leave, done := servePipes(t, cfg, &recorder{})
	ctx := context.Background()
	work = t.TempDir()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: work, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("do it")}})
	}()
	waitFile(t, filepath.Join(work, "started"))
	detach(t, conn)
	leave()
	return filepath.Join(agent.Home(), "sessions", string(sess.SessionId)), work, done
}

// servePipes runs Serve over pipes for client. leave closes the client's
// ends of both pipes, as a quitting TUI does; served is closed when Serve
// returns.
func servePipes(t *testing.T, cfg *config.Config, client acp.Client) (conn *acp.ClientSideConnection, leave func(), served <-chan struct{}) {
	t.Helper()
	toAgentR, toAgentW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); toAgentW.Close(); toClientW.Close(); <-done })
	go func() { _ = Serve(ctx, cfg, toAgentR, toClientW); close(done) }()
	conn = acp.NewClientSideConnection(client, toAgentW, toClientR)
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
		t.Fatal(err)
	}
	return conn, func() { toAgentW.Close(); toClientR.Close() }, done
}

// detach asks the agent to keep running and checks its reply.
func detach(t *testing.T, conn *acp.ClientSideConnection) {
	t.Helper()
	var reply struct{ Pid int }
	raw, err := conn.CallExtension(context.Background(), DetachMethod, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(raw, &reply) != nil || reply.Pid != os.Getpid() {
		t.Fatalf("detach replied %s", raw)
	}
}

// shortLife makes a kept agent exit soon after its work is done, until the
// test's Serve has ended.
func shortLife(t *testing.T) {
	i, p, r := detachIdle, detachPoll, llm.Retries
	t.Cleanup(func() { detachIdle, detachPoll, llm.Retries = i, p, r })
	detachIdle, detachPoll = 300*time.Millisecond, 10*time.Millisecond
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("%s never appeared", path)
}

// A client that asked the agent to keep running can leave mid-turn: the
// command finishes, the model's reply is written to the session's files,
// and the agent exits once nothing has run for the grace period.
func TestDetachedTurnFinishesAfterTheClientLeaves(t *testing.T) {
	shortLife(t)
	dir, work, served := leaveDuringATurn(t)
	waitFile(t, filepath.Join(work, "finished"))
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the kept agent did not exit once its work was done")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "transcript.json"))
	if !strings.Contains(string(data), "All done while you were away.") {
		t.Errorf("the reply is not in the session's transcript:\n%s", data)
	}
}

// A permission question open when the client leaves a kept agent is
// refused as unattended: the command does not run and the turn goes on.
func TestPermissionOpenWhenTheClientLeavesIsUnattended(t *testing.T) {
	shortLife(t)
	f := fakellm.New(t, fakellm.Step{Commands: []string{"rm -r victim"}}, fakellm.Step{Text: "carried on"})
	_, _, cfg := confirmSetup(t, f, nil, nil)
	asked := make(chan struct{}, 1)
	client := &asker{recorder: &recorder{}, answer: func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		asked <- struct{}{}
		select {} // the user never answers
	}}
	conn, leave, served := servePipes(t, cfg, client)
	cwd := t.TempDir()
	exists := victim(t, cwd)
	sess := newSession(t, conn, cwd, nil)
	go func() {
		_, _ = conn.Prompt(context.Background(), acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("clean up")}})
	}()
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the command was never put to the client")
	}
	detach(t, conn)
	leave()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the kept agent did not exit")
	}
	if !exists() {
		t.Error("the command ran with no one to allow it")
	}
	var answers []any
	for _, e := range confirmEvents(t, sess.SessionId) {
		if a, ok := e["answer"]; ok {
			answers = append(answers, a)
		}
	}
	if len(answers) != 1 || answers[0] != string(agent.ConfirmUnattended) {
		t.Errorf("answers = %v, want [%s]", answers, agent.ConfirmUnattended)
	}
	data, _ := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(sess.SessionId), "transcript.json"))
	if !strings.Contains(string(data), "no one is attached") || !strings.Contains(string(data), "carried on") {
		t.Errorf("the model was not told, or the turn did not go on:\n%s", data)
	}
}

// A kept agent with no client refuses permission questions, saying why.
func TestPermissionWithNoOneAttachedIsRefused(t *testing.T) {
	s := &server{gone: true}
	if got := s.askPermission(context.Background(), "s", agent.ConfirmRequest{Command: "rm -rf x"}); got != agent.ConfirmUnattended {
		t.Errorf("answer = %q, want %q", got, agent.ConfirmUnattended)
	}
}

// A kept agent with a turn that never ends still exits after detachMax.
func TestKeptAgentExitsAfterItsLifetime(t *testing.T) {
	defer func(i, m, p time.Duration) { detachIdle, detachMax, detachPoll = i, m, p }(detachIdle, detachMax, detachPoll)
	detachIdle, detachMax, detachPoll = 50*time.Millisecond, 300*time.Millisecond, 10*time.Millisecond
	s := &server{busy: map[acp.SessionId]bool{"s": true}, sessions: map[acp.SessionId]*agent.Session{}}
	start := time.Now()
	s.keepRunning(context.Background())
	if d := time.Since(start); d < 300*time.Millisecond || d > 5*time.Second {
		t.Errorf("kept agent ran %s, want about 300ms (the idle limit must not end a busy agent)", d)
	}
}
