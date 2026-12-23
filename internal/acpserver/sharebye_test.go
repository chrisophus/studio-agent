package acpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The app quits while a page's turn runs: the page's turn is not cancelled.
func TestAppByeLeavesAPagesTurn(t *testing.T) {
	cfg := sharedConfig(t, fakellm.Step{Commands: []string{"sleep 1"}}, fakellm.Step{Text: "Done."})
	tui := sharedFirst(t, cfg)
	sid := tui.open(t.TempDir(), "")
	page := dialShared(t, `{"hub":"","after":-1}`)
	page.until("the end of the log", func(g sharedGot) bool { return g.kind == "entry" && g.seq == page.upto })
	pagePrompt(page, "p-1", sid, "work")
	tui.until("the page's turn", func(m map[string]json.RawMessage) bool {
		return string(m["method"]) == `"_studio-agent/woken_turn"` && strings.Contains(string(m["params"]), `"running":true`)
	})
	tui.w.Close()
	g := page.answer("p-1")
	if strings.Contains(string(g.msg.Result), "cancelled") {
		t.Fatalf("the page's turn was answered %s", g.msg.Result)
	}
}

// The only client says bye while a turn runs: the agent finishes it, then
// ends. With nothing running it ends at once.
func TestByeWhileATurnRuns(t *testing.T) {
	shortLife(t)
	cfg := sharedConfig(t, fakellm.Step{Commands: []string{"sleep 1"}}, fakellm.Step{Text: "Done."})
	tui, served := sharedFirstDone(t, cfg)
	sid := tui.open(t.TempDir(), "")
	tui.prompt(3, sid, "work")
	tui.until("the turn running", func(m map[string]json.RawMessage) bool {
		return string(m["method"]) == `"session/update"`
	})
	tui.w.Close()
	got := string(tui.method("_studio-agent/left")["params"])
	if !strings.Contains(got, `"stopped":false`) || !strings.Contains(got, `"running":true`) {
		t.Fatalf("the app was told %s", got)
	}
	select {
	case <-served:
		t.Fatal("the agent ended with its turn running")
	case <-time.After(300 * time.Millisecond):
	}
	start := time.Now()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent never ended after its turn")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the agent ended %v after the turn started finishing", d)
	}
}

// A bye on a hub a plain attach has replaced does not end the agent.
func TestByeOnAReplacedHub(t *testing.T) {
	s := newServer(t.Context(), sharedConfig(t))
	h := s.newHub()
	r, w := io.Pipe()
	t.Cleanup(func() { r.Close(); w.Close() })
	s.takeOver(s.newLink(s.ctx, r, io.Discard))
	if left := s.byeHub(h); left.Stopped {
		t.Fatalf("the old hub's bye ended the agent: %+v", left)
	}
	select {
	case <-s.stop:
		t.Fatal("the agent was told to stop")
	default:
	}
}

// A question open when its turn is cancelled is not shown to a client that
// joins later, and the hub drops an answer to it.
func TestCancelledTurnsQuestionIsForgotten(t *testing.T) {
	cfg := sharedConfig(t, fakellm.Step{Commands: []string{"rm -rf victim"}})
	page, _ := serveSharedPipes(t, cfg)
	work := t.TempDir()
	if err := os.Mkdir(filepath.Join(work, "victim"), 0o755); err != nil {
		t.Fatal(err)
	}
	sid := page.open(work, `,"_meta":{"confirm":"destructive","mode":"interactive"}`)
	pagePrompt(page, "a-3", sid, "clean up")
	q := page.until("the question", func(g sharedGot) bool { return g.msg.Method == "session/request_permission" })
	page.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":%q}}`, sid))
	page.answer("a-3")

	tui := joinPlain(t)
	tui.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	tui.answer("1")
	tui.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":%q,"cwd":"/","mcpServers":[]}}`, sid))
	tui.until("the load's answer", func(m map[string]json.RawMessage) bool {
		if string(m["method"]) == `"session/request_permission"` {
			t.Fatal("the app was asked a question of a turn that has ended")
		}
		return m["method"] == nil && string(m["id"]) == "2"
	})

	// A client that reads the log from the start: its answer is dropped.
	late := dialShared(t, `{"hub":"","after":-1}`)
	late.until("the end of the log", func(g sharedGot) bool { return g.kind == "entry" && g.seq == late.upto })
	late.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"outcome":{"outcome":"selected","optionId":"allow_once"}}}`, q.msg.ID))
	late.send(`{"jsonrpc":"2.0","id":"probe","method":"session/list","params":{}}`)
	late.until("the probe's answer", func(g sharedGot) bool {
		if g.sent && g.msg.Method == "" && string(g.msg.ID) == string(q.msg.ID) {
			t.Fatal("the answer to the old question was logged")
		}
		return g.kind == "entry" && !g.sent && string(g.msg.ID) == `"probe"`
	})
}

// A page sets effort to high; an app that joins is told so in the load's
// answer.
func TestLoadAnswerHasTheLatestOptions(t *testing.T) {
	page, _ := serveSharedPipes(t, sharedConfig(t))
	sid := page.open(t.TempDir(), "")
	page.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":"a-3","method":"session/set_config_option","params":{"sessionId":%q,"configId":"effort","value":"high"}}`, sid))
	page.answer("a-3")

	tui := joinPlain(t)
	tui.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	tui.answer("1")
	tui.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":%q,"cwd":"/","mcpServers":[]}}`, sid))
	var r struct {
		ConfigOptions []struct {
			ID           string `json:"id"`
			CurrentValue string `json:"currentValue"`
		} `json:"configOptions"`
	}
	if err := json.Unmarshal(tui.answer("2")["result"], &r); err != nil {
		t.Fatal(err)
	}
	for _, o := range r.ConfigOptions {
		if o.ID == "effort" {
			if o.CurrentValue != "high" {
				t.Fatalf("effort is %q in the load's answer", o.CurrentValue)
			}
			return
		}
	}
	t.Fatalf("no effort option in %+v", r)
}
