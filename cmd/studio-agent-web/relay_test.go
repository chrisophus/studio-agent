package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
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
// agent too. What a page posts while its stream is closed still arrives.
func TestPageComesBackToTheSameAgent(t *testing.T) {
	_, srv, h := rigWith(t, silent)
	ev, hangUp, conn := open(t, srv, "?session="+sess)
	f := <-h.started
	f.say(`{"n":0}`)
	wantNext(t, ev, "", `{"n":0}`)
	hangUp()
	// The page is gone; the agent goes on, and what it says is kept.
	f.say(`{"n":1}`)
	if code := post(t, srv, conn, `{"n":2}`); code != http.StatusNoContent {
		t.Fatalf("a post with no stream open: status %d", code)
	}
	if got := <-f.got; got != `{"n":2}` {
		t.Fatalf("the agent got %q", got)
	}

	ev, _, again := open(t, srv, "?conn="+conn+"&after=0")
	if again != conn {
		t.Fatalf("resumed on %q, want %q", again, conn)
	}
	wantNext(t, ev, "", `{"n":1}`)
	wantNext(t, ev, "sent", `{"n":2}`)

	// Another page, by the session: the same hub, from the start.
	ev2, _, conn2 := open(t, srv, "?session="+sess)
	if conn2 != conn || len(h.started) != 0 {
		t.Fatalf("a second page got its own agent (conn %q, %d started)", conn2, len(h.started))
	}
	wantNext(t, ev2, "", `{"n":0}`)
	wantNext(t, ev2, "", `{"n":1}`)
	wantNext(t, ev2, "sent", `{"n":2}`)
	// Both hear what comes next.
	f.say(`{"n":3}`)
	wantNext(t, ev, "", `{"n":3}`)
	wantNext(t, ev2, "", `{"n":3}`)

	// A connection nobody knows, or a part of the log that is not there, is
	// gone for good.
	for _, q := range []string{"conn=nope&after=0", "conn=nope&after=0&session=" + sess, "conn=" + conn + "&after=x"} {
		resp, err := http.Get(srv.URL + "/api/stream?token=" + token(t, srv) + "&" + q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if want := http.StatusGone; resp.StatusCode != want && !(strings.HasSuffix(q, "after=x") && resp.StatusCode == http.StatusBadRequest) {
			t.Errorf("%s: status %d, want %d", q, resp.StatusCode, want)
		}
	}
}

// The log is the agent's: when the server is restarted, a page reads on
// from where it stopped, and what it posts arrives once the stream is back.
func TestPageComesBackAfterTheServerRestarted(t *testing.T) {
	h := newHost(t, silent)
	_, srv := serverOn(t, h)
	ev, _, conn := open(t, srv, "?session="+sess)
	f := <-h.started
	f.say(`{"n":0}`)
	wantNext(t, ev, "", `{"n":0}`)
	srv.CloseClientConnections()

	_, srv2 := serverOn(t, h)
	f.say(`{"n":1}`)
	// The new server does not know the hub until a stream names it.
	if code := post(t, srv2, conn, `{"n":2}`); code != http.StatusGone {
		t.Fatalf("a post before the stream is back: status %d, want 410", code)
	}
	ev, _, again := open(t, srv2, "?conn="+conn+"&after=0&session="+sess)
	if again != conn || len(h.started) != 0 {
		t.Fatalf("resumed on %q with %d new agents, want %q and none", again, len(h.started), conn)
	}
	wantNext(t, ev, "", `{"n":1}`)
	if code := post(t, srv2, conn, `{"n":2}`); code != http.StatusNoContent {
		t.Fatalf("a post after the stream is back: status %d", code)
	}
	wantNext(t, ev, "sent", `{"n":2}`)
}

// A call's answer goes to the page that asked and stays out of the log.
func TestCallIsPrivate(t *testing.T) {
	_, srv, h := rigWith(t, func(line string) []string {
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
	ev, _, conn := open(t, srv, "?session="+sess)
	f := <-h.started
	req, _ := http.NewRequest("POST", srv.URL+"/api/call?token="+token(t, srv)+"&conn="+conn, strings.NewReader(`{"method":"session/list"}`))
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
	// The next thing in the log is what the agent says now.
	f.say(`{"n":0}`)
	wantNext(t, ev, "", `{"n":0}`)
}

// With no page looking, a question and a turn's end are told to the
// subscribed browsers; with one looking, they are not.
func TestNoticesGoOutOnlyWhenNobodyLooks(t *testing.T) {
	s, srv, h := rigWith(t, silent)
	got := make(chan notice, 4)
	s.tell = func(n notice) { got <- n }
	ev, hangUp, conn := open(t, srv, "?session="+sess)
	f := <-h.started
	load := `{"jsonrpc":"2.0","id":"a-0","method":"session/load","params":{"sessionId":"` + sess + `"}}`
	prompt := `{"jsonrpc":"2.0","id":"a-1","method":"session/prompt","params":{"sessionId":"` + sess + `","prompt":[{"type":"text","text":"fix the bug\nplease"}]}}`
	ask := `{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"` + sess + `","toolCall":{"title":"Allow: rm -rf build"}}}`
	chunk := `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + sess + `","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"All fixed."}}}}`
	done := `{"jsonrpc":"2.0","id":"a-1","result":{"stopReason":"end_turn"}}`

	post(t, srv, conn, load)
	post(t, srv, conn, prompt)
	wantNext(t, ev, "sent", load)
	wantNext(t, ev, "sent", prompt)
	f.say(ask)
	wantNext(t, ev, "", ask)
	select {
	case n := <-got:
		t.Fatalf("a notice went out while a page was looking: %+v", n)
	default:
	}
	hangUp()
	for left := false; !left; {
		select {
		case n := <-h.viewers:
			left = n == 0
		case <-time.After(5 * time.Second):
			t.Fatal("the page never left")
		}
	}
	f.say(ask)
	if n := <-got; n.Title != "Needs your answer: fix the bug" || n.Body != "rm -rf build" || n.URL != "/#"+sess || n.Tag != "ask-"+sess {
		t.Errorf("the question's notice = %+v", n)
	}
	f.say(chunk)
	f.say(done)
	if n := <-got; n.Title != "The turn ended: fix the bug" || n.Body != "All fixed." || n.Tag != "turn-"+sess {
		t.Errorf("the turn's notice = %+v", n)
	}
}

// The page's outbox keeps messages across a lost connection and posts them
// in order. Its tests are JavaScript, run here when node is installed.
func TestOutbox(t *testing.T) {
	nodeJS(t, "testdata/outbox.test.mjs")
}

// nodeJS runs a page script's tests with node, when node is installed.
func nodeJS(t *testing.T, file string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.Command(node, "--test", file).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A command's card shows a multi-line command as one line while it is shut,
// and the whole command when it is opened.
func TestCommandCollapsed(t *testing.T) {
	nodeJS(t, "testdata/command.test.mjs")
}

// The part of the page that needs no browser (web/core) follows the hub's log:
// it opens sessions, folds finished work, and handles steers, questions, forks
// and commands.
func TestSharedClient(t *testing.T) {
	nodeJS(t, "testdata/client.test.mjs")
}

// The sessions picker lists running sessions and folds saved sessions away.
func TestSessionPicker(t *testing.T) {
	nodeJS(t, "testdata/sessions.test.mjs")
}

// A message posted twice with one key reaches the agent once: the page posts
// again when it cannot tell whether the first post arrived.
func TestMessagePostedTwiceIsSentOnce(t *testing.T) {
	_, srv, h := rigWith(t, silent)
	ev, _, conn := open(t, srv, "?session="+sess)
	<-h.started
	send := func(srv *httptest.Server, body, key string) {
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
	send(srv, `{"n":1}`, "a-1")
	send(srv, `{"n":1}`, "a-1")
	send(srv, `{"n":2}`, "a-2")
	send(srv, `{"n":3}`, "")
	send(srv, `{"n":3}`, "")
	for _, want := range []string{`{"n":1}`, `{"n":2}`, `{"n":3}`, `{"n":3}`} {
		wantNext(t, ev, "sent", want)
	}
}

// When the agent's hub is replaced (its log lost its start, or another
// client took the agent), a page that comes back to the old one is told it
// has gone.
func TestReplacedHubIsGone(t *testing.T) {
	_, srv, h := rigWith(t, silent)
	_, hangUp, conn := open(t, srv, "?session="+sess)
	<-h.started
	hangUp()
	a := h.the(sess)
	a.mu.Lock()
	a.hub.Close()
	a.newHub(sess)
	a.mu.Unlock()
	<-h.started
	resp, err := http.Get(srv.URL + "/api/stream?token=" + token(t, srv) + "&conn=" + conn + "&after=0&session=" + sess)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("the old hub: status %d, want 410", resp.StatusCode)
	}
	if _, _, conn2 := open(t, srv, "?session="+sess); conn2 == conn {
		t.Error("a new page got the old hub")
	}
}

// Pages that open one session together get one agent: the server starts
// `studio-agent share` for the first, and the others reach the hub it found.
func TestPagesOpeningOneSessionTogetherShareAnAgent(t *testing.T) {
	_, srv, h := rigWith(t, silent)
	conns := make(chan string, 6)
	for i := 0; i < 6; i++ {
		go func() {
			_, _, conn := open(t, srv, "?session="+sess)
			conns <- conn
		}()
	}
	first := <-conns
	for i := 1; i < 6; i++ {
		if c := <-conns; c != first {
			t.Errorf("a page got hub %q, the first %q", c, first)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.starts != 1 {
		t.Errorf("studio-agent share was run %d times, want once", h.starts)
	}
}

// The model button in the header belongs to main: in a side thread the model is
// text. Runs in a browser against the demo preview, when both are there.
func TestHeaderControlsAtPhoneSize(t *testing.T) {
	nodeJS(t, "testdata/header.test.js")
}

// The phone-sized Jobs view hides finished jobs by default, without losing their output.
func TestWebJobViews(t *testing.T) {
	nodeJS(t, "testdata/jobs.test.mjs")
}

// What the hub reads for its clients (sub-agents, jobs) reaches the page as
// a state event: when the page has read the log, and again when it changes.
// It has no id, so the page does not read on from it.
func TestStateReachesThePage(t *testing.T) {
	var mu sync.Mutex
	state := `{"subs":[],"jobs":[]}`
	_, srv, h := rigWith(t, func(line string) []string {
		if strings.Contains(line, `"session/new"`) {
			return []string{`{"jsonrpc":"2.0","id":"a-1","result":{"sessionId":"s1"}}`}
		}
		return nil
	})
	h.shared = func(string) json.RawMessage {
		mu.Lock()
		defer mu.Unlock()
		return json.RawMessage(state)
	}
	ev, _, conn := open(t, srv, "")
	<-h.started
	if code := post(t, srv, conn, `{"jsonrpc":"2.0","id":"a-1","method":"session/new","params":{"cwd":"/w"}}`); code != http.StatusNoContent {
		t.Fatalf("post: status %d", code)
	}
	if n, _ := ev.next(t); n != "sent" {
		t.Fatalf("got %q, want the page's own message", n)
	}
	wantNext(t, ev, "", `{"jsonrpc":"2.0","id":"a-1","result":{"sessionId":"s1"}}`)
	wantNext(t, ev, "state", `{"subs":[],"jobs":[]}`)
	mu.Lock()
	state = `{"subs":[],"jobs":[{"id":1}]}`
	mu.Unlock()
	wantNext(t, ev, "state", `{"subs":[],"jobs":[{"id":1}]}`)
	// A page that opens later is told once it has read the log.
	ev2, _, _ := open(t, srv, "?conn="+conn+"&after=1")
	wantNext(t, ev2, "state", `{"subs":[],"jobs":[{"id":1}]}`)
}
