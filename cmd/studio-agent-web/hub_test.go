package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const sess = "20260101-000000-abc"

// wantNext reads the next event and checks it.
func wantNext(t *testing.T, ev events, name, data string) {
	t.Helper()
	if n, d := ev.next(t); n != name || d != data {
		t.Fatalf("got %q %q, want %q %q", n, d, name, data)
	}
}

// silent is an agent that answers nothing by itself.
func silent(string) []string { return nil }

// A page that was away reads on from where it stopped, on the same agent;
// a page that opens the session later reads the whole log, on the same
// agent too.
func TestPageComesBackToTheSameAgent(t *testing.T) {
	s, srv, started := rigWith(t, silent)
	ev, hangUp, conn := open(t, srv, "?session="+sess)
	f := <-started
	f.say(`{"n":0}`)
	wantNext(t, ev, "", `{"n":0}`)
	hangUp()
	// The page is gone; the agent goes on, and what it says is kept.
	f.say(`{"n":1}`)
	post(t, srv, conn, `{"n":2}`)
	waitLog(t, s, conn, 3)
	select {
	case <-f.closed:
		t.Fatal("the agent's input was closed when the page left")
	default:
	}

	ev, _, again := open(t, srv, "?conn="+conn+"&after=0")
	if again != conn {
		t.Fatalf("resumed on %q, want %q", again, conn)
	}
	wantNext(t, ev, "", `{"n":1}`)
	wantNext(t, ev, "sent", `{"n":2}`)

	// Another page, by the session: the same hub, from the start.
	ev2, _, conn2 := open(t, srv, "?session="+sess)
	if conn2 != conn || len(started) != 0 {
		t.Fatalf("a second page got its own agent (conn %q, %d started)", conn2, len(started))
	}
	wantNext(t, ev2, "", `{"n":0}`)
	wantNext(t, ev2, "", `{"n":1}`)
	wantNext(t, ev2, "sent", `{"n":2}`)
	// Both hear what comes next.
	f.say(`{"n":3}`)
	wantNext(t, ev, "", `{"n":3}`)
	wantNext(t, ev2, "", `{"n":3}`)

	// A connection the server does not know is gone for good.
	resp, err := http.Get(srv.URL + "/api/stream?token=" + token(t, srv) + "&conn=nope&after=0")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Errorf("an unknown connection: status %d, want 410", resp.StatusCode)
	}
}

// waitLog waits for the hub's log to hold n entries.
func waitLog(t *testing.T, s *server, conn string, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		h := s.hubs[conn]
		s.mu.Unlock()
		if h != nil {
			h.mu.Lock()
			have := int(h.first) + len(h.log)
			h.mu.Unlock()
			if have >= n {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the log never held %d entries", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func theHub(t *testing.T, s *server, conn string) *hub {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hubs[conn]
	if h == nil {
		t.Fatal("the hub is gone")
	}
	return h
}

// A hub nobody looks at keeps its agent while a turn runs and for a while
// after, then lets it go.
func TestHubLetsItsAgentGoWhenIdleAndAlone(t *testing.T) {
	s, srv, started := rigWith(t, silent)
	_, hangUp, conn := open(t, srv, "?session="+sess)
	f := <-started
	post(t, srv, conn, `{"jsonrpc":"2.0","id":"a-1","method":"session/prompt","params":{"sessionId":"`+sess+`","prompt":[{"type":"text","text":"go"}]}}`)
	hangUp()
	h := theHub(t, s, conn)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		gone := h.viewers == 0
		h.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the page never left")
		}
	}
	// A turn runs: kept, however long idleAlone has passed.
	s.reap(time.Now().Add(idleAlone + time.Minute))
	theHub(t, s, conn)
	// The turn ends: kept a while, then let go.
	f.say(`{"jsonrpc":"2.0","id":"a-1","result":{"stopReason":"end_turn"}}`)
	waitLog(t, s, conn, 2)
	s.reap(time.Now().Add(idleAlone / 2))
	theHub(t, s, conn)
	s.reap(time.Now().Add(idleAlone + time.Minute))
	select {
	case <-f.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent's input was not closed")
	}
	s.mu.Lock()
	n := len(s.hubs)
	s.mu.Unlock()
	if n != 0 {
		t.Errorf("%d hubs left", n)
	}
}

// A running command's output so far replaces the update before it, and a
// log past its limit loses its start: a page that needs the start is told
// there is a gap, and one that opens the session gets a new agent.
func TestLogKeepsOnlyTheLastOutputAndIsBounded(t *testing.T) {
	s, srv, started := rigWith(t, silent)
	_, _, conn := open(t, srv, "?session="+sess)
	f := <-started
	up := func(text, status string) string {
		st := ""
		if status != "" {
			st = `,"status":"` + status + `"`
		}
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + sess + `","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1"` + st + `,"content":"` + text + `"}}}`
	}
	f.say(up("a", ""))
	f.say(up("ab", ""))
	f.say(up("abc", "completed"))
	waitLog(t, s, conn, 3)
	h := theHub(t, s, conn)
	h.mu.Lock()
	var kept []string
	for _, e := range h.log {
		if e.line != nil {
			kept = append(kept, string(e.line))
		}
	}
	h.mu.Unlock()
	if len(kept) != 1 || kept[0] != up("abc", "completed") {
		t.Errorf("the log keeps %q, want only the final update", kept)
	}

	old := maxLog
	maxLog = 200
	defer func() { maxLog = old }()
	f.say(`{"big":"` + strings.Repeat("x", 300) + `"}`)
	f.say(`{"n":"last"}`)
	waitLog(t, s, conn, 5)
	ev2, _, _ := open(t, srv, "?conn="+conn+"&after=3")
	if name, _ := ev2.next(t); name != "" {
		t.Errorf("a page that only needs the end got %q", name)
	}
	resp, err := http.Get(srv.URL + "/api/stream?token=" + token(t, srv) + "&conn=" + conn + "&after=0")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Errorf("a page that needs the lost start: status %d, want 410", resp.StatusCode)
	}
	if _, _, other := open(t, srv, "?session="+sess); other == conn || len(started) != 1 {
		t.Errorf("a new page on a log without its start joined it (%d agents started)", len(started))
	}
}

// A call's answer goes to the page that asked and stays out of the log.
func TestCallIsPrivate(t *testing.T) {
	s, srv, started := rigWith(t, func(line string) []string {
		var m struct {
			ID     string
			Method string
		}
		_ = json.Unmarshal([]byte(line), &m)
		if m.Method == "session/list" {
			return []string{fmt.Sprintf(`{"jsonrpc":"2.0","id":%q,"result":{"sessions":[]}}`, m.ID)}
		}
		return nil
	})
	_, _, conn := open(t, srv, "?session="+sess)
	<-started
	req, _ := http.NewRequest("POST", srv.URL+"/api/call?token="+token(t, srv)+"&conn="+conn, strings.NewReader(`{"method":"session/list","params":{}}`))
	req.Header.Set("Origin", srv.URL)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"result":{"sessions":[]}`)) {
		t.Fatalf("call: %d %s", resp.StatusCode, body)
	}
	h := theHub(t, s, conn)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.log) != 0 || len(h.calls) != 0 {
		t.Errorf("the log has %d entries and %d calls wait, want none", len(h.log), len(h.calls))
	}
}

// With no page looking, a question and a turn's end are told to the
// subscribed browsers; with one looking, they are not.
func TestNoticesGoOutOnlyWhenNobodyLooks(t *testing.T) {
	s, srv, started := rigWith(t, silent)
	_, hangUp, conn := open(t, srv, "?session="+sess)
	f := <-started
	h := theHub(t, s, conn)
	got := make(chan notice, 4)
	h.notify = func(n notice) { got <- n }
	prompt := `{"jsonrpc":"2.0","id":"a-1","method":"session/prompt","params":{"sessionId":"` + sess + `","prompt":[{"type":"text","text":"fix the bug\nplease"}]}}`
	ask := `{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"` + sess + `","toolCall":{"title":"Allow: rm -rf build"}}}`
	chunk := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + sess + `","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"All fixed."}}}}`
	done := `{"jsonrpc":"2.0","id":"a-1","result":{"stopReason":"end_turn"}}`

	post(t, srv, conn, prompt)
	f.say(ask)
	waitLog(t, s, conn, 2)
	select {
	case n := <-got:
		t.Fatalf("a notice went out while a page was looking: %+v", n)
	default:
	}
	hangUp()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		gone := h.viewers == 0
		h.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the page never left")
		}
	}
	f.say(ask)
	if n := <-got; n.Title != "Needs your answer: fix the bug" || n.Body != "rm -rf build" || n.URL != "/#"+sess {
		t.Errorf("the question's notice = %+v", n)
	}
	f.say(chunk)
	f.say(done)
	if n := <-got; n.Title != "The turn ended: fix the bug" || n.Body != "All fixed." {
		t.Errorf("the turn's notice = %+v", n)
	}
}

// The page's outbox keeps messages across a lost connection and posts them
// in order. Its tests are JavaScript, run here when node is installed.
func TestOutbox(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.Command(node, "--test", "testdata/outbox.test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A message posted twice with one key reaches the agent once: the page posts
// again when it cannot tell whether the first post arrived.
func TestMessagePostedTwiceIsSentOnce(t *testing.T) {
	s, srv, started := rigWith(t, silent)
	_, _, conn := open(t, srv, "?session="+sess)
	<-started
	send := func(body, key string) {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/api/send?token="+token(t, srv)+"&conn="+conn+"&key="+key, strings.NewReader(body))
		req.Header.Set("Origin", srv.URL)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("send: status %d", resp.StatusCode)
		}
	}
	send(`{"n":1}`, "a-1")
	send(`{"n":1}`, "a-1")
	send(`{"n":2}`, "a-2")
	send(`{"n":3}`, "")
	send(`{"n":3}`, "")
	h := theHub(t, s, conn)
	h.mu.Lock()
	defer h.mu.Unlock()
	var got []string
	for _, e := range h.log {
		got = append(got, string(e.line))
	}
	if want := []string{`{"n":1}`, `{"n":2}`, `{"n":3}`, `{"n":3}`}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("the log holds %q, want %q", got, want)
	}
}

// A hub whose session did not load is not given to the next page that asks
// for that session: it gets an agent of its own.
func TestFailedLoadIsNotJoined(t *testing.T) {
	_, srv, started := rigWith(t, func(line string) []string {
		if strings.Contains(line, `"session/load"`) {
			return []string{`{"jsonrpc":"2.0","id":"a-1","error":{"code":-32602,"message":"no such session"}}`}
		}
		return nil
	})
	ev, _, conn := open(t, srv, "?session="+sess)
	<-started
	post(t, srv, conn, `{"jsonrpc":"2.0","id":"a-1","method":"session/load","params":{"sessionId":"`+sess+`"}}`)
	ev.next(t) // the load, as sent
	if name, data := ev.next(t); name != "" || !strings.Contains(data, "no such session") {
		t.Fatalf("got %q %q, want the load's error", name, data)
	}
	if _, _, other := open(t, srv, "?session="+sess); other == conn {
		t.Error("the next page was given the hub whose load failed")
	}
}

// A hub whose session is still being made is kept for a while when its page
// drops, so the page can come back for the answer.
func TestHubWaitsForTheSessionBeingMade(t *testing.T) {
	s, srv, started := rigWith(t, silent)
	_, hangUp, conn := open(t, srv, "")
	f := <-started
	post(t, srv, conn, `{"jsonrpc":"2.0","id":"a-1","method":"session/new","params":{"cwd":"/work"}}`)
	hangUp()
	h := theHub(t, s, conn)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		h.mu.Lock()
		gone := h.viewers == 0
		h.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the page never left")
		}
	}
	s.reap(time.Now())
	theHub(t, s, conn) // still there
	f.say(`{"jsonrpc":"2.0","id":"a-1","result":{"sessionId":"` + sess + `"}}`)
	waitLog(t, s, conn, 2)
	ev, _, again := open(t, srv, "?conn="+conn+"&after=0")
	if again != conn {
		t.Fatalf("came back to %q, want %q", again, conn)
	}
	if _, data := ev.next(t); !strings.Contains(data, sess) {
		t.Errorf("got %q, want the new session's answer", data)
	}

	// With nothing on its way, a hub without a session goes with its page.
	_, hangUp2, conn2 := open(t, srv, "")
	<-started
	hangUp2()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		_, there := s.hubs[conn2]
		s.mu.Unlock()
		if !there {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a hub with no session and no page was kept")
		}
	}
}
