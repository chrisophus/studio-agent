package share

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The hub's first messages are in the log before a client can read it, reach
// the agent in order, and a client that sends the same one under the same key
// (a client from before the hub sent them) does not have it sent twice.
func TestHubSendsTheFirstMessages(t *testing.T) {
	h, f := rig(t, nil)
	h.Begin(OwnRequest("initialize", "initialize", map[string]int{"protocolVersion": 1}),
		OwnRequest("load:s1", "session/load", map[string]string{"sessionId": "s1"}))
	es, st, _ := h.Next(0)
	if st.Upto != 1 || len(es) != 2 || !es[0].Sent || !es[1].Sent {
		t.Fatalf("after Begin the log holds %v", lines(es))
	}
	if got := <-f.got; !strings.Contains(got, `"id":"hub:initialize"`) {
		t.Fatalf("the agent got %q first", got)
	}
	if got := <-f.got; !strings.Contains(got, `"id":"hub:load:s1"`) || !strings.Contains(got, `"session/load"`) {
		t.Fatalf("the agent got %q second", got)
	}
	if h.Send([]byte(`{"jsonrpc":"2.0","id":"a-1","method":"initialize"}`), "initialize") != nil {
		t.Fatal("send failed")
	}
	h.Send([]byte(`{"n":1}`), "")
	if got := <-f.got; got != `{"n":1}` {
		t.Fatalf("the agent got %q: a client's initialize went too", got)
	}
	// The load the hub sent opens its session, like a client's.
	f.say(`{"jsonrpc":"2.0","id":"hub:load:s1","result":{}}`)
	waitUpto(t, h, 3)
	if h.Session() != "s1" {
		t.Errorf("the hub's session is %q, want s1", h.Session())
	}
}

// A fork that asks for it has its first prompt sent by the hub when the fork
// is made, and a join its close: once, whoever is reading. Without the ask
// (the terminal app sends its own) the hub sends nothing.
func TestHubSendsWhatFollows(t *testing.T) {
	h, f := rig(t, nil)
	send := func(line string) {
		t.Helper()
		if h.Send([]byte(line), "") != nil {
			t.Fatal("send failed")
		}
		<-f.got
	}
	send(`{"jsonrpc":"2.0","id":"a-1","method":"session/fork","params":{"sessionId":"s1","_meta":{"asSub":true,"task":"count the files","then":"prompt"}}}`)
	f.say(`{"jsonrpc":"2.0","id":"a-1","result":{"sessionId":"f1"}}`)
	var p struct {
		ID     string
		Method string
		Params struct {
			SessionID string
			Prompt    []struct{ Text string }
		}
	}
	got := <-f.got
	if json.Unmarshal([]byte(got), &p) != nil || p.ID != "hub:task:f1" || p.Method != "session/prompt" || p.Params.SessionID != "f1" || len(p.Params.Prompt) != 1 || p.Params.Prompt[0].Text != "count the files" {
		t.Fatalf("after the fork the agent got %q", got)
	}
	// It is in the log, marked sent, after the fork's answer.
	es := read(t, h, 0, 3)
	if !es[2].Sent || !strings.Contains(string(es[2].Line), "hub:task:f1") {
		t.Fatalf("the log holds %v", lines(es))
	}

	send(`{"jsonrpc":"2.0","id":"a-2","method":"_studio-agent/join","params":{"sessionId":"f1","_meta":{"then":"close"}}}`)
	f.say(`{"jsonrpc":"2.0","id":"a-2","result":{"summary":"3 files"}}`)
	if got := <-f.got; !strings.Contains(got, `"id":"hub:close:f1"`) || !strings.Contains(got, `"session/close"`) {
		t.Fatalf("after the join the agent got %q", got)
	}

	// Not asked for, and a request that failed: nothing follows.
	send(`{"jsonrpc":"2.0","id":"a-3","method":"session/fork","params":{"sessionId":"s1","_meta":{"asSub":true,"task":"x"}}}`)
	f.say(`{"jsonrpc":"2.0","id":"a-3","result":{"sessionId":"f2"}}`)
	send(`{"jsonrpc":"2.0","id":"a-4","method":"_studio-agent/join","params":{"sessionId":"f2","_meta":{"then":"close"}}}`)
	f.say(`{"jsonrpc":"2.0","id":"a-4","error":{"code":-32602,"message":"no"}}`)
	send(`{"n":9}`)
	select {
	case got := <-f.got:
		t.Fatalf("the agent got %q, which nobody asked for", got)
	case <-time.After(100 * time.Millisecond):
	}
}

// What the hub reads for its clients is read only while one is joined and a
// session is open, and a reader is told of it when it changes.
func TestHubSharesWhatItReads(t *testing.T) {
	h, f := rig(t, nil)
	asked := make(chan string, 64)
	value := make(chan string, 1)
	value <- `{"jobs":[]}`
	now := `{"jobs":[]}`
	h.Share(5*time.Millisecond, func(session string) json.RawMessage {
		select {
		case now = <-value:
		default:
		}
		select {
		case asked <- session:
		default: // the test reads only the first
		}
		return json.RawMessage(now)
	})
	time.Sleep(30 * time.Millisecond)
	if len(asked) != 0 {
		t.Fatal("it was read with no session and nobody joined")
	}
	h.Begin(OwnRequest("load:s1", "session/load", map[string]string{"sessionId": "s1"}))
	<-f.got
	f.say(`{"jsonrpc":"2.0","id":"hub:load:s1","result":{}}`)
	waitUpto(t, h, 1)
	time.Sleep(30 * time.Millisecond)
	if len(asked) != 0 {
		t.Fatal("it was read with nobody joined")
	}
	h.Join(-1)
	wait := func(want string, seq int) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			_, st, changed := h.Next(2)
			if string(st.Shared) == want && st.SharedSeq == seq {
				return
			}
			select {
			case <-changed:
			case <-deadline:
				t.Fatalf("the shared state is %s (change %d), want %s (change %d)", st.Shared, st.SharedSeq, want, seq)
			}
		}
	}
	wait(`{"jobs":[]}`, 1)
	if s := <-asked; s != "s1" {
		t.Fatalf("it was read for session %q", s)
	}
	time.Sleep(30 * time.Millisecond) // read again, unchanged: no new change
	wait(`{"jobs":[]}`, 1)
	value <- `{"jobs":[1]}`
	wait(`{"jobs":[1]}`, 2)
}
