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

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/share"
)

// plainClient is a client that speaks plain ACP, as the terminal app does,
// through share.Adapt.
type plainClient struct {
	t     *testing.T
	w     io.WriteCloser
	lines chan map[string]json.RawMessage
	done  chan error
	seen  []string // the methods and answers it read, for a failure's text
}

// halfWriter closes only the writing half of its connection.
type halfWriter struct{ *net.UnixConn }

func (h halfWriter) Close() error { return h.CloseWrite() }

func startPlain(t *testing.T, hubIn io.WriteCloser, hubOut io.Reader) *plainClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &plainClient{t: t, w: inW, lines: make(chan map[string]json.RawMessage, 1024), done: make(chan error, 1)}
	go func() {
		err := share.Adapt(context.Background(), inR, outW, hubIn, hubOut, os.Getpid(), "sock")
		outW.Close()
		c.done <- err
	}()
	go func() {
		defer close(c.lines)
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			var m map[string]json.RawMessage
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				c.lines <- m
			}
		}
	}()
	t.Cleanup(func() { inW.Close() })
	return c
}

// joinPlain connects a plain client to the agent's sharing socket.
func joinPlain(t *testing.T) *plainClient {
	t.Helper()
	conn, err := net.Dial("unix", agent.SharedSocket(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return startPlain(t, halfWriter{conn.(*net.UnixConn)}, conn)
}

func (c *plainClient) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.w, line+"\n"); err != nil {
		c.t.Fatalf("write %s: %v", line, err)
	}
}

// until reads lines until one fits; a nil line is the end of the output.
func (c *plainClient) until(what string, fits func(m map[string]json.RawMessage) bool) map[string]json.RawMessage {
	c.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case m, ok := <-c.lines:
			if !ok {
				c.t.Fatalf("the output ended before %s; read %v (adapter: %v)", what, c.seen, func() error {
					select {
					case e := <-c.done:
						return e
					default:
						return nil
					}
				}())
			}
			c.seen = append(c.seen, trimLine(m))
			if fits(m) {
				return m
			}
		case <-timeout:
			c.t.Fatalf("no %s; read %v", what, c.seen)
		}
	}
}

func trimLine(m map[string]json.RawMessage) string {
	if v, ok := m["method"]; ok {
		return string(v)
	}
	return "answer " + string(m["id"])
}

func (c *plainClient) answer(id string) map[string]json.RawMessage {
	c.t.Helper()
	return c.until("the answer to "+id, func(m map[string]json.RawMessage) bool {
		return m["method"] == nil && string(m["id"]) == id
	})
}

func (c *plainClient) method(name string) map[string]json.RawMessage {
	c.t.Helper()
	return c.until(name, func(m map[string]json.RawMessage) bool { return string(m["method"]) == `"`+name+`"` })
}

// updateText is the text of a session/update's message chunk of this kind,
// or "".
func updateText(m map[string]json.RawMessage, kind string) string {
	var p struct {
		Update struct {
			Kind    string `json:"sessionUpdate"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if string(m["method"]) != `"session/update"` || json.Unmarshal(m["params"], &p) != nil || p.Update.Kind != kind {
		return ""
	}
	return p.Update.Content.Text
}

// reply waits for the agent's reply, which comes in chunks.
func (c *plainClient) reply(text string) {
	c.t.Helper()
	var got string
	c.until("the reply "+text, func(m map[string]json.RawMessage) bool {
		got += updateText(m, "agent_message_chunk")
		return got == text
	})
}

// sharedFirst runs ServeShared with the plain client as its first client.
func sharedFirst(t *testing.T, cfg *config.Config) *plainClient {
	c, _ := sharedFirstDone(t, cfg)
	return c
}

// sharedFirstDone is sharedFirst, and the channel closed when ServeShared
// has returned.
func sharedFirstDone(t *testing.T, cfg *config.Config) (*plainClient, <-chan struct{}) {
	t.Helper()
	toAgentR, toAgentW := io.Pipe()
	toClientR, toClientW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); toAgentW.Close(); toClientR.Close(); <-done })
	go func() {
		err := ServeShared(ctx, cfg, toAgentR, toClientW, Shared{})
		toAgentR.CloseWithError(fmt.Errorf("the agent is gone: %v", err))
		toClientW.Close()
		close(done)
	}()
	return startPlain(t, toAgentW, toClientR), done
}

func (c *plainClient) open(work, meta string) string {
	c.t.Helper()
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	c.answer("1")
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":%q,"mcpServers":[]%s}}`, work, meta))
	var r struct{ SessionID string }
	_ = json.Unmarshal(c.answer("2")["result"], &r)
	if r.SessionID == "" {
		c.t.Fatal("session/new gave no session")
	}
	return r.SessionID
}

func (c *plainClient) prompt(id int, sid, text string) {
	c.t.Helper()
	c.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":%q}]}}`, id, sid, text))
}

func pagePrompt(p *sharer, id, sid, text string) {
	p.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"method":"session/prompt","params":{"sessionId":%q,"prompt":[{"type":"text","text":%q}]}}`, id, sid, text))
}

// The terminal app is on a session and a page opens it: the terminal app
// goes on (it is not told "attached elsewhere"), a prompt of either shows
// in both, and so does the reply.
func TestTerminalAppStaysWhenAPageJoins(t *testing.T) {
	cfg := sharedConfig(t, fakellm.Step{Text: "From the app."}, fakellm.Step{Text: "From the page."})
	tui := sharedFirst(t, cfg)
	sid := tui.open(t.TempDir(), "")
	tui.prompt(3, sid, "hello from the app")
	tui.reply("From the app.")
	tui.answer("3")

	page := dialShared(t, `{"hub":"","after":-1}`)
	page.until("the app's prompt in the log", func(g sharedGot) bool { return g.sent && g.msg.Method == "session/prompt" })
	page.until("the end of the log", func(g sharedGot) bool { return g.kind == "entry" && g.seq == page.upto })

	pagePrompt(page, "p-1", sid, "hello from the page")
	// The app shows the page's prompt as a prompt, and a turn that runs.
	if m := tui.until("the page's prompt", func(m map[string]json.RawMessage) bool { return updateText(m, "user_message_chunk") != "" }); updateText(m, "user_message_chunk") != "hello from the page" {
		t.Fatalf("the page's prompt shows as %s", m["params"])
	}
	tui.reply("From the page.")
	tui.until("the end of the page's turn", func(m map[string]json.RawMessage) bool {
		return string(m["method"]) == `"_studio-agent/woken_turn"` && strings.Contains(string(m["params"]), `"running":false`)
	})
	page.answer("p-1")
	// Neither was pushed off: the app is not told it is attached elsewhere,
	// and another prompt of its own still goes through.
	tui.prompt(4, sid, "again")
	tui.until("its next answer", func(m map[string]json.RawMessage) bool {
		if string(m["method"]) == `"_studio-agent/detached"` {
			t.Fatal("the app was told it is attached elsewhere")
		}
		return m["method"] == nil && string(m["id"]) == "4"
	})
}

// A page has a session open and the terminal app resumes it: the pages stay
// connected, the app is given the history once, from the log, and what it
// sends reaches the page.
func TestTerminalAppJoinsASessionPagesHaveOpen(t *testing.T) {
	cfg := sharedConfig(t, fakellm.Step{Text: "First."}, fakellm.Step{Text: "Second."})
	page, _ := serveSharedPipes(t, cfg)
	sid := page.open(t.TempDir(), "")
	pagePrompt(page, "a-3", sid, "one")
	page.answer("a-3")

	tui := joinPlain(t)
	tui.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	tui.answer("1")
	tui.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":%q,"cwd":"/","mcpServers":[]}}`, sid))
	var user, agentText string
	tui.until("the load's answer", func(m map[string]json.RawMessage) bool {
		user += updateText(m, "user_message_chunk")
		agentText += updateText(m, "agent_message_chunk")
		return m["method"] == nil && string(m["id"]) == "2"
	})
	if got := user + "|" + agentText; got != "one|First." {
		t.Fatalf("the history was %q, want the conversation once", got)
	}
	// The page was not told anything: its log holds no second load.
	tui.prompt(3, sid, "two")
	tui.reply("Second.")
	tui.answer("3")
	page.until("the app's prompt", func(g sharedGot) bool { return g.sent && strings.Contains(string(g.msg.Params), `"two"`) })
	// The app's ids have a prefix of its own in the log.
	page.until("the answer to the app's prompt", func(g sharedGot) bool {
		return g.kind == "entry" && !g.sent && g.msg.Method == "" && strings.HasSuffix(string(g.msg.ID), `:3"`)
	})
}

// A question reaches the app and the page; when the page answers, the app
// is told to take its question back.
func TestQuestionAnsweredInAnotherClientGoesAway(t *testing.T) {
	cfg := sharedConfig(t,
		fakellm.Step{Commands: []string{"sleep 0.2; rm -rf victim"}},
		fakellm.Step{Text: "Removed."},
	)
	tui := sharedFirst(t, cfg)
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "victim"), 0o755); err != nil {
		t.Fatal(err)
	}
	sid := tui.open(work, `,"_meta":{"confirm":"destructive","mode":"interactive"}`)
	page := dialShared(t, `{"hub":"","after":-1}`)
	page.until("the end of the log", func(g sharedGot) bool { return g.kind == "entry" && g.seq == page.upto })
	tui.prompt(3, sid, "clean up")
	q := tui.method("session/request_permission")
	var asked struct {
		ToolCall struct {
			ID string `json:"toolCallId"`
		} `json:"toolCall"`
	}
	_ = json.Unmarshal(q["params"], &asked)
	pq := page.until("the question", func(g sharedGot) bool { return g.msg.Method == "session/request_permission" })
	page.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"selected","optionId":"allow_once"}}}`, pq.msg.ID))
	tui.until("the question taken back", func(m map[string]json.RawMessage) bool {
		return string(m["method"]) == `"_studio-agent/answered"` && strings.Contains(string(m["params"]), `"toolCallId":"`+asked.ToolCall.ID+`"`)
	})
	tui.answer("3")
}

// The app quitting ends the agent if nobody else is there, and leaves it
// running for the page that is.
func TestTerminalAppQuitting(t *testing.T) {
	left := func(c *plainClient) string {
		m := c.method("_studio-agent/left")
		return string(m["params"])
	}
	t.Run("alone", func(t *testing.T) {
		tui := sharedFirst(t, sharedConfig(t))
		tui.open(t.TempDir(), "")
		tui.w.Close()
		if got := left(tui); !strings.Contains(got, `"stopped":true`) {
			t.Fatalf("the app that quit alone was told %s", got)
		}
		if err := <-tui.done; err != nil {
			t.Fatal(err)
		}
		waitGone(t, agent.SharedSocket(os.Getpid()))
	})
	t.Run("with a page", func(t *testing.T) {
		tui := sharedFirst(t, sharedConfig(t))
		tui.open(t.TempDir(), "")
		page := dialShared(t, `{"hub":"","after":-1}`)
		page.until("the end of the log", func(g sharedGot) bool { return g.kind == "entry" && g.seq == page.upto })
		tui.w.Close()
		if got := left(tui); !strings.Contains(got, `"stopped":false`) || !strings.Contains(got, `"viewers":1`) {
			t.Fatalf("the app that quit with a page there was told %s", got)
		}
		// The agent still answers the page.
		page.send(`{"jsonrpc":"2.0","id":"p-1","method":"session/list","params":{}}`)
		page.answer("p-1")
	})
	t.Run("keeping it", func(t *testing.T) {
		tui := sharedFirst(t, sharedConfig(t))
		tui.open(t.TempDir(), "")
		tui.send(`{"jsonrpc":"2.0","id":9,"method":"_studio-agent/detach","params":{}}`)
		if m := tui.answer("9"); !strings.Contains(string(m["result"]), `"pid"`) {
			t.Fatalf("detach was answered %s", m["result"])
		}
		tui.w.Close()
		if err := <-tui.done; err != nil {
			t.Fatal(err)
		}
		page := dialShared(t, `{"hub":"","after":-1}`)
		page.until("the end of the log", func(g sharedGot) bool { return g.kind == "entry" && g.seq == page.upto })
	})
}

func waitGone(t *testing.T, path string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
	}
	t.Fatalf("%s was left behind", path)
}
