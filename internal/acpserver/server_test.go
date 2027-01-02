package acpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/version"
)

// recorder is an ACP client that keeps what the agent sends it.
type recorder struct {
	mu      sync.Mutex
	text    strings.Builder
	thought strings.Builder
	started []string
	ended   []acp.ToolCallStatus
	updates []acp.SessionUpdate
	woken   []bool
	steered []string
	status  []string
}

// HandleExtensionMethod records the server's woken-turn, steered and status
// notices.
func (r *recorder) HandleExtensionMethod(_ context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		Running  bool
		SteerIDs []string `json:"steerIds"`
		Status   string   `json:"status"`
	}
	if json.Unmarshal(params, &p) != nil {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch method {
	case WokenTurnMethod:
		r.woken = append(r.woken, p.Running)
	case SteeredMethod:
		r.steered = append(r.steered, p.SteerIDs...)
	case StatusMethod:
		r.status = append(r.status, p.Status)
	}
	return nil, nil
}

func (r *recorder) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := n.Update
	r.updates = append(r.updates, u)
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
	rec := &recorder{}
	return connectClient(t, cfg, rec), rec
}

// connectClient is connectWith with a client of the test's own.
func connectClient(t *testing.T, cfg *config.Config, client acp.Client) *acp.ClientSideConnection {
	t.Helper()
	return connectCaps(t, cfg, client, acp.ClientCapabilities{})
}

// connectCaps is connectClient with the capabilities the client declares.
func connectCaps(t *testing.T, cfg *config.Config, client acp.Client, caps acp.ClientCapabilities) *acp.ClientSideConnection {
	t.Helper()
	toAgentR, toAgentW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); toAgentW.Close(); toClientW.Close() })
	go func() { _ = Serve(ctx, cfg, toAgentR, toClientW) }()
	conn := acp.NewClientSideConnection(client, toAgentW, toClientR)
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber, ClientCapabilities: caps}); err != nil {
		t.Fatal(err)
	}
	return conn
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
	// The two calls run at the same time, so either may end first.
	ended := map[acp.ToolCallStatus]int{}
	for _, st := range rec.ended {
		ended[st]++
	}
	if len(rec.ended) != 2 || ended[acp.ToolCallStatusCompleted] != 1 || ended[acp.ToolCallStatusFailed] != 1 {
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

// A prompt after a cancel carries on in the same session: the studio's Interrupt
// cancels a turn and the person's next message must continue the conversation.
func TestPromptAfterCancelContinuesTheSession(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"sleep 30"}}, fakellm.Step{Text: "carrying on"})
	conn, rec := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(400 * time.Millisecond)
		_ = conn.Cancel(ctx, acp.CancelNotification{SessionId: sess.SessionId})
	}()
	resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("first request")}})
	if err != nil || resp.StopReason != acp.StopReasonCancelled {
		t.Fatalf("first prompt: %v, %v", resp.StopReason, err)
	}
	resp, err = conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("second request")}})
	if err != nil || resp.StopReason != acp.StopReasonEndTurn {
		t.Fatalf("prompt after the cancel: %v, %v", resp.StopReason, err)
	}
	rec.mu.Lock()
	text := rec.text.String()
	rec.mu.Unlock()
	if !strings.Contains(text, "carrying on") {
		t.Errorf("the agent said %q", text)
	}
	msgs := strings.Join(f.Messages(1), "\n")
	if !strings.Contains(msgs, "first request") || !strings.Contains(msgs, "second request") {
		t.Errorf("the request after the cancel lost the conversation: %q", msgs)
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

// A spent usage limit is not retried, and the error names it and carries its
// class in data.
func TestUsageLimitIsNamedInTheError(t *testing.T) {
	retries, base := llm.Retries, llm.RetryBase
	t.Cleanup(func() { llm.Retries, llm.RetryBase = retries, base })
	llm.Retries, llm.RetryBase = 3, time.Millisecond
	f := fakellm.New(t, fakellm.Step{Status: 400, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC."}}`})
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
		Class string `json:"errorClass"`
	}
	if err := json.Unmarshal(re.Data, &data); err != nil || data.Class != "usage_limit" {
		t.Errorf("data = %s", re.Data)
	}
	if !strings.Contains(re.Message, "has reached its usage limit") || !strings.Contains(re.Message, "access returns on 2027-01-01 at 00:00 UTC.") {
		t.Errorf("message = %q", re.Message)
	}
	if f.Requests() != 1 {
		t.Errorf("%d requests, want 1", f.Requests())
	}
}

// OpenRouter's in-flight budget 402 is a class of its own: not retried, named
// plainly with the retry hint and without the raw metadata, and the session
// takes another prompt afterwards.
func TestInFlightBudgetIsNamedInTheError(t *testing.T) {
	retries, base := llm.Retries, llm.RetryBase
	t.Cleanup(func() { llm.Retries, llm.RetryBase = retries, base })
	llm.Retries, llm.RetryBase = 3, time.Millisecond
	f := fakellm.New(t,
		fakellm.Step{Status: 402, Header: map[string]string{"Retry-After": "120"},
			Body: `{"error":{"code":402,"message":"budget","metadata":{"reason":"in_flight_budget_exhausted","raw":"SECRET-DETAIL"}}}`},
		fakellm.Step{Text: "back"},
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
		Class string `json:"errorClass"`
	}
	if err := json.Unmarshal(re.Data, &data); err != nil || data.Class != "in_flight_budget" {
		t.Errorf("data = %s", re.Data)
	}
	if !strings.Contains(re.Message, "retry in 120 seconds") || strings.Contains(re.Message, "SECRET-DETAIL") || strings.Contains(re.Message, "model API returned") {
		t.Errorf("message = %q", re.Message)
	}
	if f.Requests() != 1 {
		t.Errorf("%d requests, want 1 (no automatic replay)", f.Requests())
	}
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("again")}}); err != nil {
		t.Errorf("the session did not resume: %v", err)
	}
}

// costUSD is the session's total and promptCostUSD the prompt's own, with
// what helpers spent during it.
func TestPromptCost(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "one"},
		// A helper's ledger line, as `ask` would leave it.
		fakellm.Step{Commands: []string{`echo '{"kind":"ask","cost":0.5}' >> "$STUDIO_AGENT_SESSION/ledger.jsonl"`}},
		fakellm.Step{Text: "two"},
	)
	conn, _ := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	costs := func(resp acp.PromptResponse) (total, prompt float64) {
		_ = json.Unmarshal(resp.Meta["costUSD"], &total)
		_ = json.Unmarshal(resp.Meta["promptCostUSD"], &prompt)
		return total, prompt
	}
	var totals, prompts []float64
	for _, text := range []string{"first", "second"} {
		resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
		if err != nil {
			t.Fatal(err)
		}
		total, prompt := costs(resp)
		totals, prompts = append(totals, total), append(prompts, prompt)
		// The prompt's own numbers. The fake model reads 100 of its 115
		// input tokens from the cache; there is no decision model, so no
		// check is flagged.
		var modelS, commandS, share float64
		var tier string
		_ = json.Unmarshal(resp.Meta["modelSeconds"], &modelS)
		_ = json.Unmarshal(resp.Meta["commandSeconds"], &commandS)
		_ = json.Unmarshal(resp.Meta["cacheReadShare"], &share)
		_ = json.Unmarshal(resp.Meta["tier"], &tier)
		if modelS <= 0 || (text == "second") != (commandS > 0) || math.Abs(share-100.0/115) > 1e-9 || tier != "strong" ||
			string(resp.Meta["checksFlagged"]) != "[]" {
			t.Errorf("%s prompt _meta: %v", text, resp.Meta)
		}
	}
	if prompts[0] <= 0 || prompts[0] != totals[0] {
		t.Errorf("first prompt: cost %v, session %v", prompts[0], totals[0])
	}
	// The second prompt made two model calls, each costing what the first
	// prompt's one did, and its helper spent 0.5.
	if want := 2*prompts[0] + 0.5; math.Abs(prompts[1]-want) > 1e-9 {
		t.Errorf("second prompt cost %v, want %v", prompts[1], want)
	}
	if math.Abs(totals[1]-(prompts[0]+prompts[1])) > 1e-9 {
		t.Errorf("session cost %v, prompts %v", totals[1], prompts)
	}
}

func TestPromptTimeLimitFromMeta(t *testing.T) {
	soon := time.Now().Add(2 * time.Minute).UTC().Format(time.RFC3339)
	for _, tc := range []struct {
		name string
		meta map[string]any
		left bool
		note string
	}{
		{"none", nil, false, "false"},
		{"timeLimitS", map[string]any{"timeLimitS": 120}, true, "true"},
		{"deadline", map[string]any{"deadline": soon}, true, "true"},
	} {
		f := fakellm.New(t, fakellm.Step{Commands: []string{"true"}}, fakellm.Step{Text: "done"})
		conn, _ := connect(t, f)
		ctx := context.Background()
		sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Meta: meta(tc.meta), Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := f.Messages(1)[2]
		if has := strings.Contains(got, " min left"); has != tc.left {
			t.Errorf("%s: footer has time left = %v: %s", tc.name, has, got)
		}
		if string(resp.Meta["timeLimitNoteShown"]) != tc.note {
			t.Errorf("%s: timeLimitNoteShown = %s", tc.name, resp.Meta["timeLimitNoteShown"])
		}
	}
}

func TestPromptDeadlineMeta(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	parse := func(m string) (time.Time, error) {
		var raw map[string]json.RawMessage
		_ = json.Unmarshal([]byte(m), &raw)
		return promptDeadline(raw, now)
	}
	if d, err := parse(`{"timeLimitS": 90}`); err != nil || !d.Equal(now.Add(90*time.Second)) {
		t.Errorf("timeLimitS: %v %v", d, err)
	}
	if d, err := parse(`{"deadline": "2026-12-04T10:15:00Z", "timeLimitS": 3600}`); err != nil || !d.Equal(now.Add(15*time.Minute)) {
		t.Errorf("both should take the earlier: %v %v", d, err)
	}
	if d, err := parse(`{}`); err != nil || !d.IsZero() {
		t.Errorf("none: %v %v", d, err)
	}
	for _, bad := range []string{`{"deadline": "tomorrow"}`, `{"deadline": 5}`, `{"timeLimitS": 0}`, `{"timeLimitS": "5"}`} {
		if _, err := parse(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// describe is an update in a line, for comparing the order of updates.
func describe(u acp.SessionUpdate) string {
	text := func(c acp.ContentBlock) string {
		switch {
		case c.Text != nil:
			return c.Text.Text
		case c.Image != nil:
			return "image " + c.Image.MimeType
		}
		return "?"
	}
	switch {
	case u.UserMessageChunk != nil:
		return "user: " + text(u.UserMessageChunk.Content)
	case u.AgentMessageChunk != nil:
		return "agent: " + text(u.AgentMessageChunk.Content)
	case u.AgentThoughtChunk != nil:
		return "thought: " + text(u.AgentThoughtChunk.Content)
	case u.ToolCall != nil:
		return "call " + string(u.ToolCall.ToolCallId) + ": " + u.ToolCall.Title
	case u.ToolCallUpdate != nil:
		st, _ := u.ToolCallUpdate.Status.Value()
		out := ""
		if c, ok := u.ToolCallUpdate.Content.Value(); ok && len(c) > 0 && c[0].Content != nil {
			out = text(c[0].Content.Content)
		}
		return "result " + string(u.ToolCallUpdate.ToolCallId) + " " + string(st) + ": " + strings.SplitN(out, "\n", 2)[0]
	}
	if u.AvailableCommandsUpdate != nil {
		return fmt.Sprintf("commands: %d", len(u.AvailableCommandsUpdate.AvailableCommands))
	}
	return "other"
}

// session/load replays the conversation before it answers; session/resume
// sends nothing.
func TestLoadReplaysResumeDoesNot(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Thinking: "let me look", Text: "Looking.", Commands: []string{"echo hi", "exit 3"}},
		fakellm.Step{Text: "Done."},
	)
	conn, _ := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{
		acp.ImageBlock("aW1n", "image/png"), acp.TextBlock("look around")}}); err != nil {
		t.Fatal(err)
	}

	// A new process, as the studio starts one per turn. The home has no
	// skills, so the replay ends with an empty commands update.
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	conn2, rec2 := connectWith(t, cfg)
	loaded, err := conn2.LoadSession(ctx, acp.LoadSessionRequest{SessionId: sess.SessionId, Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	// The reply says what the session has used so far.
	var usage struct {
		Used int64   `json:"used"`
		Size int64   `json:"size"`
		Cost float64 `json:"costUSD"`
	}
	if err := json.Unmarshal(loaded.Meta["usage"], &usage); err != nil || usage.Used == 0 || usage.Size == 0 || usage.Cost == 0 {
		t.Errorf("load reply _meta.usage = %s (%v), want the context size, its limit and the cost", loaded.Meta["usage"], err)
	}
	rec2.mu.Lock()
	var got []string
	for _, u := range rec2.updates {
		got = append(got, describe(u))
	}
	rec2.mu.Unlock()
	want := []string{
		"user: image image/png",
		"user: look around",
		"thought: let me look",
		"agent: Looking.",
		"call call_1_0: echo hi",
		"call call_1_1: exit 3",
		"result call_1_0 completed: hi",
		"result call_1_1 failed: [exit code: 3]",
		"agent: Done.",
		"commands: 0",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("replay:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	conn3, rec3 := connectWith(t, cfg)
	if _, err := conn3.ResumeSession(ctx, acp.ResumeSessionRequest{SessionId: sess.SessionId, Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	rec3.mu.Lock()
	defer rec3.mu.Unlock()
	if len(rec3.updates) != 0 {
		t.Errorf("resume sent %d updates", len(rec3.updates))
	}
}

// initialize says the agent never asks for permission, so a driver can tell
// that from a request that has not come yet.
func TestInitializeSaysNoPermissionRequests(t *testing.T) {
	toAgentR, toAgentW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); toAgentW.Close(); toClientW.Close() })
	go func() { _ = Serve(ctx, &config.Config{}, toAgentR, toClientW) }()
	conn := acp.NewClientSideConnection(&recorder{}, toAgentW, toClientR)
	resp, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(resp.Meta["requestsPermission"]); got != "false" {
		t.Errorf("_meta.requestsPermission = %q, want false", got)
	}
	if got := string(resp.Meta["steer"]); got != "true" {
		t.Errorf("_meta.steer = %q, want true", got)
	}
	v := version.Get()
	if resp.AgentInfo == nil || resp.AgentInfo.Version != v.String() {
		t.Errorf("agentInfo = %+v, want version %q", resp.AgentInfo, v.String())
	}
	if got := string(resp.Meta["commit"]); got != `"`+v.Commit+`"` {
		t.Errorf("_meta.commit = %s, want %q", got, v.Commit)
	}
	if got := string(resp.Meta["modified"]); got != fmt.Sprint(v.Modified) {
		t.Errorf("_meta.modified = %s", got)
	}
}

func TestLabelsFromNewSessionMetaSurviveAFork(t *testing.T) {
	f := fakellm.New(t)
	conn, _ := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{},
		Meta: acp.Meta{"ticket": json.RawMessage(`"T-5"`), "requester": json.RawMessage(`"ann"`), "project": json.RawMessage(`3`), "extra": json.RawMessage(`"no"`)}})
	if err != nil {
		t.Fatal(err)
	}
	fork, err := conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: sess.SessionId, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []acp.SessionId{sess.SessionId, fork.SessionId} {
		data, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(id), "meta.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m agent.Meta
		if err := json.Unmarshal(data, &m); err != nil || len(m.Labels) != 2 || m.Labels["ticket"] != "T-5" || m.Labels["requester"] != "ann" {
			t.Errorf("labels of %s: %v, %v", id, m.Labels, err)
		}
	}
}

func TestForkTakesTheClientsMCPServers(t *testing.T) {
	f := fakellm.New(t)
	conn, _ := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	mine := acp.McpServer{Stdio: &acp.McpServerStdio{Name: "mine", Command: "/bin/true", Args: []string{}, Env: []acp.EnvVariable{}}}
	fork, err := conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: sess.SessionId, Cwd: t.TempDir(), McpServers: []acp.McpServer{mine}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := conn.CallExtension(ctx, MCPMethod, map[string]any{"sessionId": fork.SessionId})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"name":"mine"`) {
		t.Errorf("the fork's MCP servers: %s", raw)
	}
}

// prompt runs one prompt in a new session and returns the updates it sent.
func promptUpdates(t *testing.T, conn *acp.ClientSideConnection, rec *recorder, text string) (acp.PromptResponse, []acp.SessionUpdate) {
	t.Helper()
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
	if err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return resp, append([]acp.SessionUpdate(nil), rec.updates...)
}

// toolText is the text of a tool call update's content, and whether it has
// a status (the final update does, a progress update does not).
func toolText(u acp.SessionUpdate) (text string, final bool) {
	c, ok := u.ToolCallUpdate.Content.Value()
	if ok && len(c) > 0 && c[0].Content != nil && c[0].Content.Content.Text != nil {
		text = c[0].Content.Content.Text.Text
	}
	_, final = u.ToolCallUpdate.Status.Value()
	return text, final
}

func TestCommandOutputStreamsWhileItRuns(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"for i in 1 2 3 4 5; do echo line$i; sleep 1; done"}},
		fakellm.Step{Text: "done"},
	)
	conn, rec := connect(t, f)
	_, updates := promptUpdates(t, conn, rec, "go")
	var progress []string
	final, finalSeen := "", false
	for _, u := range updates {
		if u.ToolCallUpdate == nil {
			continue
		}
		text, isFinal := toolText(u)
		if finalSeen {
			t.Errorf("an update after the final one: %q", text)
		}
		if isFinal {
			final, finalSeen = text, true
		} else {
			progress = append(progress, text)
		}
	}
	if !finalSeen || final != "line1\nline2\nline3\nline4\nline5\n[exit code: 0]" {
		t.Fatalf("final output %q", final)
	}
	if len(progress) < 3 {
		t.Fatalf("%d progress updates, want several: %q", len(progress), progress)
	}
	// Each update has all the output so far: the one before it, extended,
	// and never more than the final output.
	prev := ""
	for _, p := range progress {
		if p == "" || len(p) <= len(prev) || !strings.HasPrefix(p, prev) || !strings.HasPrefix(final, p) {
			t.Errorf("progress %q after %q (final %q)", p, prev, final)
		}
		prev = p
	}
}

func TestSilentCommandSendsNoProgress(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"sleep 2.5"}}, fakellm.Step{Text: "done"})
	conn, rec := connect(t, f)
	_, updates := promptUpdates(t, conn, rec, "go")
	n := 0
	for _, u := range updates {
		if u.ToolCallUpdate != nil {
			n++
			if _, final := toolText(u); !final {
				t.Errorf("a progress update from a silent command")
			}
		}
	}
	if n != 1 {
		t.Errorf("%d tool call updates, want only the final one", n)
	}
}

func TestUsageUpdateAfterEachModelCall(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"true"}}, fakellm.Step{Text: "done"})
	conn, rec := connect(t, f)
	resp, updates := promptUpdates(t, conn, rec, "go")
	var costs []float64
	var kinds []string
	for _, u := range updates {
		switch {
		case u.UsageUpdate != nil:
			c := u.UsageUpdate.Cost
			if c == nil || c.Currency != "USD" || u.UsageUpdate.Used <= 0 {
				t.Fatalf("usage update %+v", u.UsageUpdate)
			}
			costs = append(costs, c.Amount)
			kinds = append(kinds, "usage")
		case u.ToolCall != nil:
			kinds = append(kinds, "call")
		case u.ToolCallUpdate != nil:
			kinds = append(kinds, "result")
		}
	}
	// One after the reply that called the command, one after the answer.
	if got := strings.Join(kinds, " "); got != "call usage result usage" && got != "usage call result usage" {
		t.Errorf("updates: %s", got)
	}
	if len(costs) != 2 || costs[0] <= 0 || costs[1] <= costs[0] {
		t.Fatalf("costs %v", costs)
	}
	var total float64
	_ = json.Unmarshal(resp.Meta["costUSD"], &total)
	if math.Abs(total-costs[1]) > 1e-9 {
		t.Errorf("response costUSD %v, last update %v", total, costs[1])
	}
}

func TestReplyIsWrittenWhenInputEndsAtOnce(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	cfg := &config.Config{Main: "strong", Tiers: map[string]llm.Model{"strong": {}}}
	var out strings.Builder
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}` + "\n")
	if err := Serve(context.Background(), cfg, in, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"id":1`) || !strings.Contains(out.String(), "studio-agent") {
		t.Fatalf("no reply to initialize: %q", out.String())
	}
}

// autoConfig is a config whose main tier is auto, with strong and medium fakes.
func autoConfig(t *testing.T, strong, medium *fakellm.Model, d *fakellm.Decisions) *config.Config {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "auto", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: strong.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
		"medium": {API: "anthropic", BaseURL: medium.URL(), KeyEnv: "TEST_KEY", Model: "claude-sonnet-5-5"},
	}}
	if d != nil {
		cfg.Decision = &config.Decision{API: "decisions", URL: d.URL(), KeyEnv: "TEST_KEY", Model: "decision-3.0", PerM: 100}
	}
	return cfg
}

func promptOnce(t *testing.T, conn *acp.ClientSideConnection, meta acp.Meta) acp.SessionId {
	t.Helper()
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}, Meta: meta})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("rename x")}}); err != nil {
		t.Fatal(err)
	}
	return sess.SessionId
}

// tierCalls counts the decision calls that asked for a tier.
func tierCalls(d *fakellm.Decisions) int {
	_, names := d.Calls()
	n := 0
	for _, q := range names {
		for _, name := range q {
			if name == "large_task" {
				n++
			}
		}
	}
	return n
}

func sessionFile(t *testing.T, id acp.SessionId, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(id), name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestMainAutoChoosesByDecisionModel(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "strong"})
	medium := fakellm.New(t, fakellm.Step{Text: "medium"})
	d := fakellm.NewDecisions(t, map[string]float64{"large_task": 0.1})
	conn, _ := connectWith(t, autoConfig(t, strong, medium, d))
	id := promptOnce(t, conn, nil)
	if n := tierCalls(d); n != 1 {
		t.Fatalf("tier decision calls: %d", n)
	}
	if medium.Requests() != 1 || strong.Requests() != 0 {
		t.Fatalf("requests: medium %d, strong %d", medium.Requests(), strong.Requests())
	}
	if ev := sessionFile(t, id, "events.jsonl"); !strings.Contains(ev, `"type":"tier"`) || !strings.Contains(ev, `"tier":"medium"`) {
		t.Errorf("events: %s", ev)
	}
}

func TestMetaTierWinsOverMainAuto(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "strong"})
	medium := fakellm.New(t, fakellm.Step{Text: "medium"})
	d := fakellm.NewDecisions(t, map[string]float64{"large_task": 0.1})
	conn, _ := connectWith(t, autoConfig(t, strong, medium, d))
	promptOnce(t, conn, acp.Meta{"tier": json.RawMessage(`"strong"`)})
	if n := tierCalls(d); n != 0 {
		t.Fatalf("decision model was asked for a tier %d times", n)
	}
	if strong.Requests() != 1 || medium.Requests() != 0 {
		t.Fatalf("requests: medium %d, strong %d", medium.Requests(), strong.Requests())
	}
}

func TestMainAutoWithoutDecisionModelRunsStrong(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "strong"})
	medium := fakellm.New(t, fakellm.Step{Text: "medium"})
	conn, _ := connectWith(t, autoConfig(t, strong, medium, nil))
	id := promptOnce(t, conn, nil)
	if strong.Requests() != 1 || medium.Requests() != 0 {
		t.Fatalf("requests: medium %d, strong %d", medium.Requests(), strong.Requests())
	}
	if ev := sessionFile(t, id, "events.jsonl"); !strings.Contains(ev, "no decision model") || !strings.Contains(ev, `"tier":"strong"`) {
		t.Errorf("events: %s", ev)
	}
}

// A session's prompt mode: _meta.mode, else the config's mode, else task.
func TestSessionPromptMode(t *testing.T) {
	for _, tc := range []struct {
		name, cfgMode, meta, want string
		bad                       bool
	}{
		{"absent", "", "", agent.ModeTask, false},
		{"task", "", `"task"`, agent.ModeTask, false},
		{"interactive", "", `"interactive"`, agent.ModeInteractive, false},
		{"config", agent.ModeInteractive, "", agent.ModeInteractive, false},
		{"meta over config", agent.ModeInteractive, `"task"`, agent.ModeTask, false},
		{"unknown", "", `"chat"`, "", true},
		{"not a string", "", `3`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			llm.Retries = 0
			t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
			t.Setenv("TEST_KEY", "k")
			f := fakellm.New(t)
			cfg := &config.Config{Main: "strong", Mode: tc.cfgMode, Tiers: map[string]llm.Model{
				"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
			}}
			conn, _ := connectWith(t, cfg)
			req := acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}}
			if tc.meta != "" {
				req.Meta = acp.Meta{"mode": json.RawMessage(tc.meta)}
			}
			sess, err := conn.NewSession(context.Background(), req)
			if tc.bad {
				if err == nil {
					t.Fatal("bad mode accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(sess.SessionId), "meta.json"))
			if err != nil {
				t.Fatal(err)
			}
			var m agent.Meta
			if err := json.Unmarshal(data, &m); err != nil || m.Mode != tc.want {
				t.Errorf("mode %q, want %q (%v)", m.Mode, tc.want, err)
			}
			if got := strings.Contains(m.System, "working with a person"); got != (tc.want == agent.ModeInteractive) {
				t.Errorf("interactive text present = %v", got)
			}
		})
	}
}

func TestMCPServersFromSessionNew(t *testing.T) {
	var in []acp.McpServer
	raw := `[{"name":"fs","command":"/bin/fs","args":["-x"],"env":[{"name":"K","value":"v"}]},
	{"type":"http","name":"web","url":"http://h/mcp","headers":[{"name":"A","value":"b"}]},
	{"type":"sse","name":"old","url":"http://h/sse","headers":[]}]`
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	got := mcpServers(in)
	if len(got) != 3 || got[0].Transport() != "stdio" || got[0].Command != "/bin/fs" || got[0].Env[0].Value != "v" ||
		got[1].Transport() != "http" || got[1].URL != "http://h/mcp" || got[1].Headers[0].Name != "A" || got[2].Transport() != "sse" {
		t.Errorf("servers: %+v", got)
	}
}

// A fresh session that names the one it continues starts without that
// conversation, is told it is on disk, and can reach it from its commands.
func TestNewSessionContinuesAPreviousOne(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "First round done."},
		fakellm.Step{Commands: []string{"echo prev=$STUDIO_AGENT_PREVIOUS"}},
		fakellm.Step{Text: "Second round done."},
	)
	conn, _ := connect(t, f)
	ctx := context.Background()
	first := promptOnce(t, conn, nil)
	prevDir := filepath.Join(agent.Home(), "sessions", string(first))

	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{},
		Meta: acp.Meta{"previousSession": json.RawMessage(`"` + string(first) + `"`)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("next round")}}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Messages(1)); n != 1 {
		t.Errorf("the fresh session's first request had %d messages, want 1 (nothing carried over)", n)
	}
	sys := f.System(1)
	if !strings.Contains(sys, "continues an earlier one") || !strings.Contains(sys, "$STUDIO_AGENT_PREVIOUS") {
		t.Errorf("system prompt does not point at the earlier session:\n%s", sys)
	}
	if strings.Contains(sys, prevDir) {
		t.Errorf("system prompt names the directory itself, so it differs per session:\n%s", sys)
	}
	if strings.Contains(f.System(0), "continues an earlier one") {
		t.Errorf("a session that continues none is told it does")
	}
	if got := strings.Join(f.Messages(2), "\n"); !strings.Contains(got, "prev="+prevDir) {
		t.Errorf("the command did not see $STUDIO_AGENT_PREVIOUS=%s:\n%s", prevDir, got)
	}
	var m agent.Meta
	if err := json.Unmarshal([]byte(sessionFile(t, sess.SessionId, "meta.json")), &m); err != nil || m.Previous != prevDir {
		t.Errorf("meta.json previous = %q (%v), want %q", m.Previous, err, prevDir)
	}
}

func TestNewSessionRefusesAPreviousSessionItLacks(t *testing.T) {
	conn, _ := connect(t, fakellm.New(t))
	ctx := context.Background()
	for _, raw := range []string{`"nope"`, `"../x"`, `7`} {
		_, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{},
			Meta: acp.Meta{"previousSession": json.RawMessage(raw)}})
		if err == nil {
			t.Errorf("previousSession %s was accepted", raw)
		}
	}
	if _, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{},
		Meta: acp.Meta{"previousSession": json.RawMessage(`""`)}}); err != nil {
		t.Errorf("an empty previousSession is refused: %v", err)
	}
}

func TestNewSessionRefusesAMissingDirectory(t *testing.T) {
	conn, _ := connect(t, fakellm.New(t))
	cwd := filepath.Join(t.TempDir(), "missing")
	_, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
	if err == nil || !strings.Contains(err.Error(), cwd+" does not exist") {
		t.Errorf("new session in a missing directory: %v", err)
	}
}
