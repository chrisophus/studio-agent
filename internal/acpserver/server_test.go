package acpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// recorder is an ACP client that keeps what the agent sends it.
type recorder struct {
	mu      sync.Mutex
	text    strings.Builder
	thought strings.Builder
	started []string
	ended   []acp.ToolCallStatus
}

func (r *recorder) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := n.Update
	switch {
	case u.AgentMessageChunk != nil && u.AgentMessageChunk.Content.Text != nil:
		r.text.WriteString(u.AgentMessageChunk.Content.Text.Text)
	case u.AgentThoughtChunk != nil && u.AgentThoughtChunk.Content.Text != nil:
		r.thought.WriteString(u.AgentThoughtChunk.Content.Text.Text)
	case u.ToolCall != nil:
		r.started = append(r.started, u.ToolCall.Title)
	case u.ToolCallUpdate != nil:
		if s, ok := u.ToolCallUpdate.Status.Value(); ok {
			r.ended = append(r.ended, s)
		}
	}
	return nil
}

func (r *recorder) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, nil
}
func (r *recorder) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}
func (r *recorder) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, nil
}
func (r *recorder) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, nil
}
func (r *recorder) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, nil
}
func (r *recorder) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, nil
}
func (r *recorder) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, nil
}
func (r *recorder) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, nil
}
func (r *recorder) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, nil
}
func (r *recorder) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, nil
}

// connect starts the agent's ACP server and returns a client connected to it.
func connect(t *testing.T, f *fakellm.Model) (*acp.ClientSideConnection, *recorder) {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	return connectWith(t, cfg)
}

// connectWith is connect with a config of the test's own.
func connectWith(t *testing.T, cfg *config.Config) (*acp.ClientSideConnection, *recorder) {
	t.Helper()
	toAgentR, toAgentW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); toAgentW.Close(); toClientW.Close() })
	go func() { _ = Serve(ctx, cfg, toAgentR, toClientW) }()
	rec := &recorder{}
	conn := acp.NewClientSideConnection(rec, toAgentW, toClientR)
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
		t.Fatal(err)
	}
	return conn, rec
}

func TestPromptOverACP(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Thinking: "hm", Text: "Working. ", Commands: []string{"echo hi", "false"}},
		fakellm.Step{Text: "All done."},
		fakellm.Step{Text: "Second answer."},
	)
	conn, rec := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{},
		SystemPrompt: &acp.SystemPrompt{Mode: acp.SystemPromptModeAppend, Content: []acp.ContentBlock{acp.TextBlock("STUDIO RULES")}}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("do it")}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != acp.StopReasonEndTurn {
		t.Errorf("stop = %s", resp.StopReason)
	}
	if resp.Usage == nil || resp.Usage.OutputTokens != 40 || resp.Usage.InputTokens != 230 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	rec.mu.Lock()
	if got := rec.text.String(); got != "Working. All done." {
		t.Errorf("text = %q", got)
	}
	if rec.thought.String() != "hm" {
		t.Errorf("thought = %q", rec.thought.String())
	}
	if len(rec.started) != 2 || rec.started[0] != "echo hi" {
		t.Errorf("started = %v", rec.started)
	}
	if len(rec.ended) != 2 || rec.ended[0] != acp.ToolCallStatusCompleted || rec.ended[1] != acp.ToolCallStatusFailed {
		t.Errorf("ended = %v", rec.ended)
	}
	rec.mu.Unlock()
	if sys := f.System(0); !strings.HasPrefix(sys, "You are a coding agent.") || !strings.HasSuffix(sys, "STUDIO RULES") {
		t.Errorf("system prompt = %q", sys)
	}

	// A second prompt continues the same conversation.
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("and?")}}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Messages(2)); n != 5 {
		t.Errorf("third request had %d messages, want 5", n)
	}
}

func TestCancelOverACP(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"sleep 30"}})
	conn, _ := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		_ = conn.Cancel(ctx, acp.CancelNotification{SessionId: sess.SessionId})
	}()
	start := time.Now()
	resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("wait")}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != acp.StopReasonCancelled || time.Since(start) > 10*time.Second {
		t.Errorf("stop = %s after %s", resp.StopReason, time.Since(start))
	}
}

func TestOverrideSystemPromptIsRefused(t *testing.T) {
	conn, _ := connect(t, fakellm.New(t))
	_, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{},
		SystemPrompt: &acp.SystemPrompt{Mode: acp.SystemPromptModeOverride, Content: []acp.ContentBlock{acp.TextBlock("x")}}})
	if err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Errorf("err = %v", err)
	}
}

// A prompt the model API fails in the middle of still reports what it spent,
// in the JSON-RPC error's data.
func TestFailedPromptReportsSpend(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"true"}},
		fakellm.Step{Status: 400, Body: `{"error":"no"}`},
	)
	conn, _ := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	var re *acp.RequestError
	if !errors.As(err, &re) {
		t.Fatalf("err = %v", err)
	}
	var data struct {
		Error   string    `json:"error"`
		Usage   acp.Usage `json:"usage"`
		CostUSD float64   `json:"costUSD"`
		Turns   int       `json:"turns"`
	}
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("data %s: %v", re.Data, err)
	}
	if !strings.Contains(data.Error, "400") || data.Usage.InputTokens != 115 || data.Usage.OutputTokens != 20 || data.CostUSD <= 0 || data.Turns != 1 {
		t.Errorf("data = %s", re.Data)
	}
}
