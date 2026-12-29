package acpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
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

// sharer is one sharing client: it writes the protocol's lines and reads
// the agent's.
type sharer struct {
	t     *testing.T
	w     io.WriteCloser
	lines chan map[string]json.RawMessage
	hub   string
	upto  int64
	last  int64           // the last entry read
	state json.RawMessage // the last state line read, which an earlier wait may have passed over
}

// line is what the agent wrote: its one key and that key's value, with the
// entry's message for a log entry.
type sharedGot struct {
	kind string
	seq  int64
	sent bool
	msg  struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
		Params json.RawMessage `json:"params"`
	}
	raw map[string]json.RawMessage
}

func newSharer(t *testing.T, r io.Reader, w io.WriteCloser, hello string) *sharer {
	t.Helper()
	c := &sharer{t: t, w: w, lines: make(chan map[string]json.RawMessage, 256), last: -1}
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(r)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var m map[string]json.RawMessage
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				c.lines <- m
			}
		}
	}()
	c.write(hello)
	return c
}

// dialShared connects a sharing client to the agent's socket.
func dialShared(t *testing.T, hello string) *sharer {
	t.Helper()
	conn, err := net.Dial("unix", agent.SharedSocket(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return newSharer(t, conn, conn, hello)
}

func (c *sharer) write(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.w, line+"\n"); err != nil {
		c.t.Fatalf("write %s: %v", line, err)
	}
}

// send passes a JSON-RPC message to the agent.
func (c *sharer) send(msg string) { c.write(`{"send":` + msg + `}`) }

// next is the agent's next line; kind "end" when the connection closed.
func (c *sharer) next() sharedGot {
	c.t.Helper()
	select {
	case m, ok := <-c.lines:
		if !ok {
			return sharedGot{kind: "end"}
		}
		g := sharedGot{raw: m}
		switch {
		case m["hello"] != nil:
			g.kind = "hello"
			var h struct {
				Hub  string
				Upto int64
			}
			_ = json.Unmarshal(m["hello"], &h)
			c.hub, c.upto = h.Hub, h.Upto
		case m["seq"] != nil:
			g.kind = "entry"
			_ = json.Unmarshal(m["seq"], &g.seq)
			_ = json.Unmarshal(m["sent"], &g.sent)
			_ = json.Unmarshal(m["msg"], &g.msg)
			c.last = g.seq
		default:
			for _, k := range []string{"answer", "notice", "state", "gone", "closed"} {
				if m[k] != nil {
					g.kind = k
				}
			}
			if g.kind == "state" {
				c.state = m["state"]
			}
		}
		return g
	case <-time.After(10 * time.Second):
		c.t.Fatal("the agent wrote nothing")
		return sharedGot{}
	}
}

// stateThat is the newest state the agent told that fits: the last one read,
// which a wait for something else may have passed over, or the next that fits.
// The agent tells a state once, when it changes, so it cannot be waited for
// only from here on.
func (c *sharer) stateThat(what string, fits func(state string) bool) json.RawMessage {
	c.t.Helper()
	if c.state != nil && fits(string(c.state)) {
		return c.state
	}
	return c.until(what, func(g sharedGot) bool { return g.kind == "state" && fits(string(g.raw["state"])) }).raw["state"]
}

// until reads lines until one fits, and returns it.
func (c *sharer) until(what string, fits func(sharedGot) bool) sharedGot {
	c.t.Helper()
	for {
		g := c.next()
		if fits(g) {
			return g
		}
		if g.kind == "end" || g.kind == "closed" || g.kind == "gone" {
			c.t.Fatalf("the connection ended (%s) before %s", g.kind, what)
		}
	}
}

// answer waits for the answer to the request with this id.
func (c *sharer) answer(id string) sharedGot {
	c.t.Helper()
	return c.until("the answer to "+id, func(g sharedGot) bool {
		return g.kind == "entry" && !g.sent && g.msg.Method == "" && string(g.msg.ID) == `"`+id+`"`
	})
}

// serveShared runs ServeShared with a first client. served is closed when
// it returns.
func serveSharedPipes(t *testing.T, cfg *config.Config) (first *sharer, served <-chan struct{}) {
	t.Helper()
	toAgentR, toAgentW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); toAgentW.Close(); toClientR.Close(); <-done })
	go func() {
		// With no socket ServeShared returns before it reads: the pipes
		// are closed so that the test fails, and does not wait for ever.
		err := ServeShared(ctx, cfg, toAgentR, toClientW, Shared{})
		toAgentR.CloseWithError(fmt.Errorf("the agent is gone: %v", err))
		toClientW.Close()
		close(done)
	}()
	first = newSharer(t, toClientR, toAgentW, `{"hub":"","after":-1}`)
	// The log starts with the hub's own greeting of the agent (and, when the
	// agent was quick, its answer).
	if g := first.next(); g.kind != "hello" || first.hub == "" || first.upto < 0 {
		t.Fatalf("the first line was %v", g.raw)
	}
	return first, done
}

// open greets the agent and starts a session in work; it returns the
// session's id.
func (c *sharer) open(work, meta string) string {
	c.t.Helper()
	c.send(`{"jsonrpc":"2.0","id":"a-1","method":"initialize","params":{"protocolVersion":1}}`)
	c.answer("a-1")
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a-2","method":"session/new","params":{"cwd":%q,"mcpServers":[]%s}}`, work, meta))
	var r struct{ SessionID string }
	_ = json.Unmarshal(c.answer("a-2").msg.Result, &r)
	if r.SessionID == "" {
		c.t.Fatal("session/new gave no session")
	}
	return r.SessionID
}

func sharedConfig(t *testing.T, steps ...fakellm.Step) *config.Config {
	t.Helper()
	old := llm.Retries
	llm.Retries = 0
	t.Cleanup(func() { llm.Retries = old })
	shortHome(t)
	t.Setenv("TEST_KEY", "k")
	f := fakellm.New(t, steps...)
	return &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
}

// Two clients share one agent: the second reads the log the first made,
// from the start, each sees what the other sends, and one that comes back
// reads on from where it stopped.
func TestSharingClientsReadOneLog(t *testing.T) {
	cfg := sharedConfig(t, fakellm.Step{Text: "First."}, fakellm.Step{Text: "Second."})
	a, _ := serveSharedPipes(t, cfg)
	sid := a.open(t.TempDir(), "")
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a-3","method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"one"}]}}`, sid))
	a.answer("a-3")

	b := dialShared(t, `{"hub":"","after":-1}`)
	if g := b.next(); g.kind != "hello" || b.hub != a.hub || b.upto != a.last {
		t.Fatalf("the second client's hello was %v, want hub %s upto %d", g.raw, a.hub, a.last)
	}
	// The log from the start: what a sent, marked so, and the answers.
	if g := b.next(); g.seq != 0 || !g.sent || g.msg.Method != "initialize" {
		t.Fatalf("the log starts with %v", g.raw)
	}
	b.answer("a-3")
	if b.last != a.last {
		t.Fatalf("the second client read up to %d, the first to %d", b.last, a.last)
	}

	// b prompts; a sees the prompt as sent, and its answer.
	b.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"b-1","method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"two"}]}}`, sid))
	a.until("b's prompt", func(g sharedGot) bool { return g.sent && string(g.msg.ID) == `"b-1"` })
	a.answer("b-1")
	b.answer("b-1")

	// A client that comes back reads only what it has not.
	mark := a.last - 1
	c := dialShared(t, fmt.Sprintf(`{"hub":%q,"after":%d}`, a.hub, mark))
	if g := c.next(); g.kind != "hello" {
		t.Fatalf("got %v", g.raw)
	}
	if g := c.next(); g.kind != "entry" || g.seq != mark+1 {
		t.Fatalf("the client that came back read %v first, want entry %d", g.raw, mark+1)
	}
	// A hub the agent does not have is gone.
	d := dialShared(t, `{"hub":"nope","after":3}`)
	if g := d.next(); g.kind != "gone" {
		t.Fatalf("an unknown hub: %v", g.raw)
	}
}

// A call is answered to the client that made it and stays out of the log.
func TestSharedCallIsPrivate(t *testing.T) {
	a, _ := serveSharedPipes(t, sharedConfig(t))
	a.open(t.TempDir(), "")
	b := dialShared(t, `{"hub":"","after":-1}`)
	b.until("the log's end", func(g sharedGot) bool { return g.kind == "entry" && g.seq == a.last })
	b.write(`{"call":"c1","method":"session/list","params":{}}`)
	g := b.until("the answer", func(g sharedGot) bool { return g.kind == "answer" })
	var ans struct {
		Result struct {
			Sessions []json.RawMessage `json:"sessions"`
		} `json:"result"`
	}
	if string(g.raw["answer"]) != `"c1"` || json.Unmarshal(g.raw["msg"], &ans) != nil || len(ans.Result.Sessions) != 1 {
		t.Fatalf("the call's answer was %v", g.raw)
	}
	// Nothing of it reached the other client: up to what a sends now, it
	// reads no entry with the hub's own id for the call. (The agent may say
	// something of its own meanwhile, such as its list of commands.)
	a.send(`{"jsonrpc":"2.0","id":"a-9","method":"session/list","params":{}}`)
	a.until("its own request", func(g sharedGot) bool {
		if g.kind == "entry" && strings.Contains(string(g.msg.ID), "hub-") {
			t.Fatalf("the first client read the call: %v", g.raw)
		}
		return g.kind == "entry" && g.sent && string(g.msg.ID) == `"a-9"`
	})
}

// A permission question asked while no client is connected waits for one,
// a watcher is told of it, and the answer of the client that comes lets the
// command run.
func TestQuestionWaitsForASharingClient(t *testing.T) {
	cfg := sharedConfig(t,
		fakellm.Step{Commands: []string{"touch started; sleep 0.3; rm -rf victim"}},
		fakellm.Step{Text: "Removed."},
	)
	a, _ := serveSharedPipes(t, cfg)
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "victim"), 0o755); err != nil {
		t.Fatal(err)
	}
	sid := a.open(work, `,"_meta":{"confirm":"destructive","mode":"interactive"}`)
	w := dialShared(t, fmt.Sprintf(`{"hub":%q,"watch":true}`, a.hub))
	if g := w.next(); g.kind != "hello" {
		t.Fatalf("the watcher's first line was %v", g.raw)
	}
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a-3","method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":"clean up"}]}}`, sid))
	a.until("the prompt in the log", func(g sharedGot) bool { return g.sent && string(g.msg.ID) == `"a-3"` })
	// The only client reading the log leaves before the question.
	a.w.Close()

	g := w.until("the notice", func(g sharedGot) bool { return g.kind == "notice" })
	var n struct{ Kind, Title, Session string }
	_ = json.Unmarshal(g.raw["notice"], &n)
	if n.Kind != "ask" || n.Session != sid || !strings.Contains(n.Title, "clean up") {
		t.Fatalf("the notice was %s", g.raw["notice"])
	}
	if _, err := os.Stat(filepath.Join(work, "victim")); err != nil {
		t.Fatal("the command ran before anyone answered")
	}

	b := dialShared(t, `{"hub":"","after":-1}`)
	q := b.until("the question", func(g sharedGot) bool { return g.msg.Method == "session/request_permission" })
	b.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"selected","optionId":"allow_once"}}}`, q.msg.ID))
	if g := b.answer("a-3"); len(g.msg.Error) > 0 {
		t.Fatalf("the turn failed: %s", g.msg.Error)
	}
	if _, err := os.Stat(filepath.Join(work, "victim")); !os.IsNotExist(err) {
		t.Error("the allowed command did not run")
	}
}

// A shared agent nobody is connected to exits once it has been idle, though
// its hub is still its client.
func TestSharedAgentExitsWhenIdleAndAlone(t *testing.T) {
	shortLife(t)
	a, served := serveSharedPipes(t, sharedConfig(t))
	a.open(t.TempDir(), "")
	select {
	case <-served:
		t.Fatal("the agent exited while a client was connected")
	case <-time.After(3 * detachIdle):
	}
	a.w.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent never exited")
	}
	if _, err := os.Stat(agent.SharedSocket(os.Getpid())); !os.IsNotExist(err) {
		t.Error("the sharing socket was left behind")
	}
}

// A client that attaches the plain way takes the agent from the hub: the
// sharing clients are told, and the next one gets a new hub.
func TestPlainAttachTakesTheAgentFromTheHub(t *testing.T) {
	a, _ := serveSharedPipes(t, sharedConfig(t))
	sid := a.open(t.TempDir(), "")
	dir, err := sessionDir(acp.SessionId(sid))
	if err != nil {
		t.Fatal(err)
	}
	h, ok := agent.ReadHolder(dir)
	if !ok {
		t.Fatal("the shared agent is not recorded as holding its session")
	}
	plain, err := net.Dial("unix", h.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	a.until("the hub's end", func(g sharedGot) bool { return g.kind == "closed" })

	b := dialShared(t, `{"hub":"","after":-1}`)
	// The new hub's log starts with what the hub sends itself: the greeting,
	// and the load of the session the agent holds. No client has to.
	if g := b.next(); g.kind != "hello" || b.hub == a.hub || b.upto < 1 {
		t.Fatalf("after the takeover a sharing client got %v (the old hub was %s)", g.raw, a.hub)
	}
	if g := b.next(); !g.sent || g.msg.Method != "initialize" {
		t.Fatalf("the new hub's log starts with %v", g.raw)
	}
	load := b.next()
	var p struct{ SessionID, Cwd string }
	if _ = json.Unmarshal(load.msg.Params, &p); !load.sent || load.msg.Method != "session/load" || p.SessionID != sid || p.Cwd == "" {
		t.Fatalf("the new hub's second message was %v", load.raw)
	}
	if g := b.answer("hub:load:" + sid); len(g.msg.Error) > 0 {
		t.Fatalf("the hub's load failed: %s", g.msg.Error)
	}
	// And one that comes back to the old hub is told it is gone.
	c := dialShared(t, fmt.Sprintf(`{"hub":%q,"after":0}`, a.hub))
	if g := c.next(); g.kind != "gone" {
		t.Fatalf("the old hub: %v", g.raw)
	}
}

// A shared agent that holds no session has nothing to come back to: alone,
// it exits long before one that holds a session would.
func TestSharedAgentWithNoSessionExitsSoon(t *testing.T) {
	e, p := detachEmpty, detachPoll
	t.Cleanup(func() { detachEmpty, detachPoll = e, p })
	detachEmpty, detachPoll = 200*time.Millisecond, 10*time.Millisecond
	a, served := serveSharedPipes(t, sharedConfig(t))
	a.send(`{"jsonrpc":"2.0","id":"a-1","method":"initialize","params":{"protocolVersion":1}}`)
	a.answer("a-1")
	select {
	case <-served:
		t.Fatal("the agent exited while a client was connected")
	case <-time.After(3 * detachEmpty):
	}
	a.w.Close()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent with no session never exited")
	}
}

// The hub does what no one client owns: it has greeted the agent before a
// client reads the log, sends a fork its first prompt and closes it after a
// join when the request asks for that, and tells its clients of the
// session's sub-agents and jobs.
func TestHubDoesWhatNoClientOwns(t *testing.T) {
	old := sharedEvery
	sharedEvery = 10 * time.Millisecond
	t.Cleanup(func() { sharedEvery = old })
	cfg := sharedConfig(t, fakellm.Step{Text: "Looked."}, fakellm.Step{Text: "It is fine."})
	a, _ := serveSharedPipes(t, cfg)
	// The greeting is the hub's: it asked for sub-agents as sessions.
	if g := a.next(); !g.sent || string(g.msg.ID) != `"hub:initialize"` {
		t.Fatalf("the log starts with %v", g.raw)
	}
	a.answer("hub:initialize")
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a-1","method":"session/new","params":{"cwd":%q,"mcpServers":[]}}`, t.TempDir()))
	var made struct{ SessionID string }
	_ = json.Unmarshal(a.answer("a-1").msg.Result, &made)
	sid := made.SessionID

	b := dialShared(t, `{"hub":"","after":-1}`)
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a-2","method":"session/fork","params":{"sessionId":%q,"cwd":"/","mcpServers":[],"_meta":{"sideThread":true,"asSub":true,"task":"look","then":"prompt"}}}`, sid))
	_ = json.Unmarshal(a.answer("a-2").msg.Result, &made)
	fork := made.SessionID
	if fork == "" || fork == sid {
		t.Fatalf("the fork is %q", fork)
	}
	// Both clients read the prompt the hub sent, once, and its answer.
	for _, c := range []*sharer{a, b} {
		g := c.until("the fork's first prompt", func(g sharedGot) bool { return g.sent && g.msg.Method == "session/prompt" })
		if string(g.msg.ID) != `"hub:task:`+fork+`"` || !strings.Contains(string(g.msg.Params), `"look"`) {
			t.Fatalf("the fork's first prompt was %v", g.raw)
		}
		if g := c.answer("hub:task:" + fork); len(g.msg.Error) > 0 {
			t.Fatalf("the prompt failed: %s", g.msg.Error)
		}
	}
	// The clients are told of the fork without asking.
	st := b.stateThat("the state", func(s string) bool { return strings.Contains(s, fork) })
	var state struct {
		Subs []struct {
			SessionID string `json:"sessionId"`
			Fork      bool   `json:"fork"`
		} `json:"subs"`
		Jobs []json.RawMessage `json:"jobs"`
	}
	if err := json.Unmarshal(st, &state); err != nil || len(state.Subs) != 1 || !state.Subs[0].Fork || state.Jobs == nil {
		t.Fatalf("the state was %s (%v)", st, err)
	}

	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a-3","method":"_studio-agent/join","params":{"sessionId":%q,"parentSessionId":%q,"_meta":{"then":"close"}}}`, fork, sid))
	if g := a.answer("a-3"); len(g.msg.Error) > 0 {
		t.Fatalf("the join failed: %s", g.msg.Error)
	}
	if g := a.answer("hub:close:" + fork); len(g.msg.Error) > 0 {
		t.Fatalf("the close failed: %s", g.msg.Error)
	}
	b.stateThat("the state without the fork", func(s string) bool { return !strings.Contains(s, fork) })
}

// A client that starts a new session and closes the old one takes the hub's
// clients with it: what they are told of sub-agents and jobs is the new
// session's, though the hub still names the one it was opened for.
func TestSharedStateFollowsTheSessionClientsMovedTo(t *testing.T) {
	s := newServer(t.Context(), sharedConfig(t))
	first, err := s.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.NewSession(t.Context(), acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseSession(t.Context(), acp.CloseSessionRequest{SessionId: first.SessionId}); err != nil {
		t.Fatal(err)
	}
	if s.main != second.SessionId {
		t.Fatalf("the agent's main session is %q, want the new one %q", s.main, second.SessionId)
	}
	if got := string(s.sharedState(string(first.SessionId))); got != `{"jobs":[],"subs":[]}` {
		t.Fatalf("asked for the closed session, the state was %s", got)
	}
	// With none open, the clients are told there is nothing.
	if _, err := s.CloseSession(t.Context(), acp.CloseSessionRequest{SessionId: second.SessionId}); err != nil {
		t.Fatal(err)
	}
	if got := string(s.sharedState(string(second.SessionId))); s.main != "" || got != `{"jobs":[],"subs":[]}` {
		t.Fatalf("with no session open main is %q and the state %s", s.main, got)
	}
}
