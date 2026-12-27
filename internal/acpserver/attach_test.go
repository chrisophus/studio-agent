package acpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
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
)

// attachRec is a recorder that also hears it was replaced by another client.
type attachRec struct {
	*recorder
	once     sync.Once
	detached chan struct{}
}

func newAttachRec() *attachRec {
	return &attachRec{recorder: &recorder{}, detached: make(chan struct{})}
}

func (a *attachRec) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == DetachedMethod {
		a.once.Do(func() { close(a.detached) })
		return nil, nil
	}
	return a.recorder.HandleExtensionMethod(ctx, method, params)
}

func (a *attachRec) wokenSeen() []bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]bool(nil), a.woken...)
}

// shortHome is a home short enough for a Unix socket path (about 100 bytes
// at most), which a test's TempDir on macOS is not.
func shortHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("STUDIO_AGENT_HOME", dir)
	return dir
}

// keptMidTurn starts a turn whose command runs for a while, detaches once it
// has started and leaves. It returns the session, its directory, the
// command's work directory and a channel closed when Serve returns.
func keptMidTurn(t *testing.T, command string) (id acp.SessionId, sessDir, work string, served <-chan struct{}) {
	t.Helper()
	return keptSteps(t,
		fakellm.Step{Commands: []string{command}},
		fakellm.Step{Text: "All done while you were away."},
	)
}

// keptSteps is keptMidTurn for a turn of the given model replies; the turn
// must create the file "started" in its work directory.
func keptSteps(t *testing.T, steps ...fakellm.Step) (id acp.SessionId, sessDir, work string, served <-chan struct{}) {
	t.Helper()
	shortLife(t)
	llm.Retries = 0
	shortHome(t)
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, steps...)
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
	return sess.SessionId, filepath.Join(agent.Home(), "sessions", string(sess.SessionId)), work, done
}

// dial attaches a client to the agent that holds the session in dir.
func dial(t *testing.T, dir string, client acp.Client) (*acp.ClientSideConnection, net.Conn) {
	t.Helper()
	h, ok := agent.ReadHolder(dir)
	if !ok {
		t.Fatalf("no live agent named in %s", dir)
	}
	if h.PID != os.Getpid() {
		t.Fatalf("holder pid %d, want %d", h.PID, os.Getpid())
	}
	c, err := net.Dial("unix", h.Socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	conn := acp.NewClientSideConnection(client, c, c)
	if _, err := conn.Initialize(context.Background(), acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
		t.Fatal(err)
	}
	return conn, c
}

// An agent names itself in its session from the start, kept or not: a
// second client of the session finds it and takes it over, and no second
// agent is started on the session. The first client is told.
func TestAgentNotKeptIsFoundByASecondClient(t *testing.T) {
	shortLife(t)
	shortHome(t)
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t)
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	first := newAttachRec()
	conn, _, served := servePipes(t, cfg, first)
	work := t.TempDir()
	sess, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: work, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(agent.Home(), "sessions", string(sess.SessionId))
	second, c := dial(t, dir, newAttachRec())
	if _, err := second.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: sess.SessionId, Cwd: work, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatalf("the second client could not open the session: %v", err)
	}
	select {
	case <-first.detached:
	case <-time.After(5 * time.Second):
		t.Fatal("the first client was not told that another one attached")
	}
	// The second client did not ask to keep the agent: it ends with it.
	c.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent went on after its last client left")
	}
	if _, ok := agent.ReadHolder(dir); ok {
		t.Error("the session still names an agent")
	}
}

// A client that attaches to a kept agent mid-turn gets the conversation so
// far, hears of the running turn as a woken one, and sees it end. When it
// then leaves without asking to keep the agent, the agent exits and its
// socket and agent.json go.
func TestAttachMidTurnGetsTheReplayAndTheTurnsEnd(t *testing.T) {
	id, dir, work, served := keptMidTurn(t, "touch started; sleep 1; touch finished")
	rec := newAttachRec()
	conn, c := dial(t, dir, rec)
	if _, err := conn.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: work, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatalf("load of the running session: %v", err)
	}
	rec.mu.Lock()
	replayed := rec.text.String()
	rec.mu.Unlock()
	if w := rec.wokenSeen(); len(w) == 0 || !w[0] {
		t.Errorf("woken = %v right after the load, want [true]", w)
	}
	waitFile(t, filepath.Join(work, "finished"))
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if w := rec.wokenSeen(); len(w) == 2 && !w[1] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("woken = %v, want [true false]", rec.wokenSeen())
		}
	}
	rec.mu.Lock()
	text := rec.text.String()
	rec.mu.Unlock()
	if !strings.Contains(text, "All done while you were away.") {
		t.Errorf("the turn's reply did not reach the attached client: %q (replayed %q)", text, replayed)
	}
	h, _ := agent.ReadHolder(dir)
	c.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not exit when the attached client left")
	}
	if _, err := os.Stat(filepath.Join(dir, agent.HolderFile)); !os.IsNotExist(err) {
		t.Errorf("agent.json is still there: %v", err)
	}
	if _, err := os.Stat(h.Socket); !os.IsNotExist(err) {
		t.Errorf("the socket is still there: %v", err)
	}
}

// A second client that attaches takes the agent over: the first is told
// and its connection ends, and the agent goes on.
func TestSecondAttachTakesOver(t *testing.T) {
	id, dir, work, served := keptMidTurn(t, "touch started; sleep 1; touch finished")
	first := newAttachRec()
	conn1, _ := dial(t, dir, first)
	if _, err := conn1.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: work, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	second := newAttachRec()
	conn2, c2 := dial(t, dir, second)
	select {
	case <-first.detached:
	case <-time.After(5 * time.Second):
		t.Fatal("the first client was not told another attached")
	}
	select {
	case <-conn1.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the first client's connection did not end")
	}
	select {
	case <-served:
		t.Fatal("the agent exited when its first attached client was replaced")
	default:
	}
	if _, err := conn2.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: work, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	waitFile(t, filepath.Join(work, "finished"))
	c2.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not exit when the second client left")
	}
}

// A session that another live agent holds is not loaded a second time.
func TestSessionHeldByAnotherAgentIsRefused(t *testing.T) {
	home := shortHome(t)
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, fakellm.Step{Text: "hi"})
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	conn, _, _ := servePipes(t, cfg, &recorder{})
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "sessions", string(sess.SessionId))
	other, _, _ := servePipes(t, cfg, &recorder{})
	// The parent process (go test) stands in for another live agent.
	sock := filepath.Join(agent.AgentsDir(), fmt.Sprintf("%d.sock", os.Getppid()))
	if err := os.MkdirAll(agent.AgentsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := agent.WriteHolder(dir, agent.Holder{PID: os.Getppid(), Socket: sock}); err != nil {
		t.Fatal(err)
	}
	_, err = other.LoadSession(ctx, acp.LoadSessionRequest{SessionId: sess.SessionId, Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err == nil || !strings.Contains(err.Error(), "held by an agent still running") {
		t.Errorf("load of a session another agent holds: %v", err)
	}
	l, err := other.ListSessions(ctx, acp.ListSessionsRequest{})
	if err != nil || len(l.Sessions) != 1 || !strings.Contains(string(l.Sessions[0].Meta["agent"]), fmt.Sprintf(`"pid":%d`, os.Getppid())) {
		t.Errorf("session/list does not name the agent holding the session: %+v %v", l, err)
	}
	ln.Close()
	if _, err := other.LoadSession(ctx, acp.LoadSessionRequest{SessionId: sess.SessionId, Cwd: t.TempDir(), McpServers: []acp.McpServer{}}); err != nil {
		t.Errorf("load once that agent's socket is gone: %v", err)
	}
}

// A client that stopped reading must not keep another from attaching: its
// full connection blocks the agent's writes, and the takeover closes it
// after a moment all the same.
func TestAttachTakesOverFromAClientThatStoppedReading(t *testing.T) {
	old := detachNotifyWait
	detachNotifyWait = 200 * time.Millisecond
	pe := agent.ProgressEvery
	agent.ProgressEvery = 20 * time.Millisecond
	t.Cleanup(func() { detachNotifyWait = old; agent.ProgressEvery = pe })
	// Each update carries all the output so far, so the first client's
	// connection fills up quickly.
	id, dir, work, _ := keptMidTurn(t, "touch started; for i in $(seq 12); do head -c 100000 /dev/zero | tr '\\0' x; sleep 0.25; done; touch finished")
	h, ok := agent.ReadHolder(dir)
	if !ok {
		t.Fatal("no live agent")
	}
	c, err := net.Dial("unix", h.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	load, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/load",
		"params": acp.LoadSessionRequest{SessionId: id, Cwd: work, McpServers: []acp.McpServer{}}})
	init, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}})
	if _, err := c.Write(append(append(init, '\n'), append(load, '\n')...)); err != nil {
		t.Fatal(err)
	}
	// It never reads. Let the output fill its connection.
	time.Sleep(1500 * time.Millisecond)

	rec := newAttachRec()
	conn, _ := dial(t, dir, rec)
	loaded := make(chan error, 1)
	go func() {
		_, err := conn.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: work, McpServers: []acp.McpServer{}})
		loaded <- err
	}()
	select {
	case err := <-loaded:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second client's load was not answered while the first one stopped reading")
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		rec.mu.Lock()
		text := rec.text.String()
		rec.mu.Unlock()
		if strings.Contains(text, "All done while you were away.") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the turn's reply did not reach the second client")
		}
	}
}

// A client that loads a session mid-turn is sent each call once: the saved
// ones by the replay, the finished and the running one of the reply at work
// by the registry.
func TestLoadMidTurnSendsEachCallOnce(t *testing.T) {
	id, dir, work, _ := keptSteps(t,
		fakellm.Step{Commands: []string{"true"}},
		fakellm.Step{Commands: []string{"true", "touch started; sleep 2"}},
		fakellm.Step{Text: "All done while you were away."},
	)
	rec := newAttachRec()
	conn, _ := dial(t, dir, rec)
	if _, err := conn.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: work, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	count := map[acp.ToolCallId]int{}
	var order []acp.ToolCallId
	for _, u := range rec.updates {
		if u.ToolCall != nil {
			if count[u.ToolCall.ToolCallId] == 0 {
				order = append(order, u.ToolCall.ToolCallId)
			}
			count[u.ToolCall.ToolCallId]++
		}
	}
	if len(order) != 3 {
		t.Fatalf("tool calls shown = %v, want three different ones", order)
	}
	for id, n := range count {
		if n != 1 {
			t.Errorf("call %s was started %d times, want once", id, n)
		}
	}
}

// promptUntilKeyError prompts until the turn fails for the missing key (a
// refusal because the last turn still runs is tried again) and returns the
// error's text.
func promptUntilKeyError(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId) string {
	t.Helper()
	var last error
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, last = conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("again")}})
		if last != nil && strings.Contains(last.Error(), "is not set") {
			return last.Error()
		}
	}
	t.Fatalf("no missing-key error; last: %v", last)
	return ""
}

// A client that attaches to a kept agent whose key is gone from its
// environment is told the agent keeps the environment it started with.
func TestKeptAgentMissingKeyNamesTheAgentAndHowToStopIt(t *testing.T) {
	id, dir, work, _ := keptMidTurn(t, "touch started; sleep 1; touch finished")
	conn, _ := dial(t, dir, newAttachRec())
	if _, err := conn.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: work, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_KEY", "")
	msg := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(promptUntilKeyError(t, conn, id))
	for _, want := range []string{fmt.Sprintf("pid %d", os.Getpid()), "kept running since " + startedAt.Format(time.RFC3339), "studio-agent stop <session>", "TEST_KEY is not set"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error lacks %q:\n%s", want, msg)
		}
	}
}

// An agent that was not kept gives the plain error.
func TestUnkeptAgentMissingKeyIsPlain(t *testing.T) {
	shortLife(t)
	shortHome(t)
	t.Setenv("TEST_KEY", "")
	f := fakellm.New(t)
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	conn, _, _ := servePipes(t, cfg, &recorder{})
	sess, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	msg := promptUntilKeyError(t, conn, sess.SessionId)
	if strings.Contains(msg, "kept running") || strings.Contains(msg, "studio-agent stop") {
		t.Errorf("an agent that was not kept names its environment:\n%s", msg)
	}
}
