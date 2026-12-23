package share

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// fake is the agent's end of a hub: what the hub sends arrives on got, and
// say writes a line as the agent.
type fake struct {
	got chan string
	out *io.PipeWriter
}

func (f *fake) say(line string) { _, _ = io.WriteString(f.out, line+"\n") }

// rig is a hub on a fake agent. answer, if not nil, is what the agent says
// to each line it is sent.
func rig(t *testing.T, answer func(line string) []string) (*Hub, *fake) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	f := &fake{got: make(chan string, 64), out: outW}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			f.got <- sc.Text()
			if answer != nil {
				for _, a := range answer(sc.Text()) {
					f.say(a)
				}
			}
		}
	}()
	h := New(inW, outR, nil)
	t.Cleanup(func() { h.Close(); outW.Close(); inR.Close() })
	return h, f
}

// read returns the n entries after `from`, waiting for them.
func read(t *testing.T, h *Hub, from int64, n int) []Entry {
	t.Helper()
	var all []Entry
	deadline := time.After(5 * time.Second)
	for {
		es, st, changed := h.Next(from)
		all = append(all, es...)
		if len(es) > 0 {
			from = es[len(es)-1].Seq + 1
		} else if st.Upto >= from {
			from = st.Upto + 1
		}
		if len(all) >= n {
			return all
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("read %d entries, want %d: %v", len(all), n, lines(all))
		}
	}
}

// waitUpto waits for the log to hold sequence number seq.
func waitUpto(t *testing.T, h *Hub, seq int64) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		_, st, changed := h.Next(seq + 1)
		if st.Upto >= seq {
			return
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("the log never reached %d (it holds up to %d)", seq, st.Upto)
		}
	}
}

func lines(es []Entry) []string {
	var out []string
	for _, e := range es {
		s := string(e.Line)
		if e.Sent {
			s = "sent " + s
		}
		out = append(out, fmt.Sprintf("%d %s", e.Seq, s))
	}
	return out
}

func wantLines(t *testing.T, got []Entry, want ...string) {
	t.Helper()
	if g := strings.Join(lines(got), "\n"); g != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", g, strings.Join(want, "\n"))
	}
}

// Every client reads the same numbered log: one that joins later reads it
// from the start, one that comes back reads on from where it stopped.
func TestLogIsTheSameForEveryClient(t *testing.T) {
	h, f := rig(t, nil)
	if !h.Join(-1) {
		t.Fatal("the first client could not join")
	}
	f.say(`{"n":0}`)
	wantLines(t, read(t, h, 0, 1), `0 {"n":0}`)
	h.Leave()
	// Nobody is joined; the agent goes on, and what it says is kept.
	f.say(`{"n":1}`)
	if !h.Send([]byte(`{"n":2}`), "") {
		t.Fatal("send failed")
	}
	if got := <-f.got; got != `{"n":2}` {
		t.Fatalf("the agent got %q", got)
	}
	if !h.Join(0) {
		t.Fatal("the client could not come back")
	}
	wantLines(t, read(t, h, 1, 2), `1 {"n":1}`, `2 sent {"n":2}`)
	if !h.Join(-1) {
		t.Fatal("a second client could not join")
	}
	wantLines(t, read(t, h, 0, 3), `0 {"n":0}`, `1 {"n":1}`, `2 sent {"n":2}`)
	if h.Viewers() != 2 {
		t.Errorf("%d viewers, want 2", h.Viewers())
	}
}

// A message sent twice under one key goes to the agent once.
func TestKeyedMessageIsSentOnce(t *testing.T) {
	h, f := rig(t, nil)
	for i := 0; i < 2; i++ {
		if !h.Send([]byte(`{"jsonrpc":"2.0","id":"a-1","method":"initialize"}`), "init") {
			t.Fatal("send failed")
		}
	}
	h.Send([]byte(`{"n":1}`), "other")
	if got := <-f.got; !strings.Contains(got, "initialize") {
		t.Fatalf("the agent got %q first", got)
	}
	if got := <-f.got; got != `{"n":1}` {
		t.Fatalf("the agent got %q second: the keyed message went twice", got)
	}
	es, _, _ := h.Next(0)
	if len(es) != 2 {
		t.Errorf("the log holds %d entries, want 2: %v", len(es), lines(es))
	}
}

// Of a running command's output-so-far updates only the last is kept, and
// the log is bounded: a client that needs what was dropped is told.
func TestLogKeepsTheLastOutputAndIsBounded(t *testing.T) {
	old := MaxLog
	MaxLog = 1 << 20
	t.Cleanup(func() { MaxLog = old })
	h, f := rig(t, nil)
	upd := func(status, text string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":%q,"content":%q}}}`, status, text)
	}
	f.say(upd("in_progress", "one"))
	f.say(upd("in_progress", "one two"))
	f.say(upd("completed", "one two three"))
	waitUpto(t, h, 2)
	es, _, _ := h.Next(0)
	if len(es) != 1 || es[0].Seq != 2 || !strings.Contains(string(es[0].Line), "one two three") {
		t.Fatalf("kept %v, want only the last update, numbered 2", lines(es))
	}
	if !h.Whole() {
		t.Fatal("the log is not whole before it is full")
	}
	big := `{"pad":"` + strings.Repeat("x", 300<<10) + `"}`
	for i := 0; i < 5; i++ {
		f.say(big)
	}
	waitUpto(t, h, 7)
	if h.Whole() {
		t.Error("the log is still whole past its bound")
	}
	if _, st, _ := h.Next(0); !st.Gap {
		t.Error("reading from the start: no gap reported")
	}
	if h.Join(-1) {
		t.Error("a client joined to read a log whose start is gone")
	}
	if !h.Join(7) {
		t.Error("a client that has all but the end could not come back")
	}
}

// A call's request and answer stay out of the log.
func TestCallIsPrivate(t *testing.T) {
	h, _ := rig(t, func(line string) []string {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal([]byte(line), &m)
		if m.Method == "session/list" {
			return []string{fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"sessions":[]}}`, m.ID)}
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	answer, err := h.Call(ctx, "session/list", nil)
	if err != nil || !strings.Contains(string(answer), `"sessions":[]`) {
		t.Fatalf("call: %s, %v", answer, err)
	}
	if es, st, _ := h.Next(0); len(es) != 0 || st.Upto != -1 {
		t.Errorf("the call is in the log: %v", lines(es))
	}
}

// A watcher hears that a command waits or a turn ended only while no viewer
// is joined.
func TestNoticesOnlyWhenNobodyLooks(t *testing.T) {
	h, f := rig(t, nil)
	notices, stop := h.Watch()
	defer stop()
	h.Send([]byte(`{"jsonrpc":"2.0","id":"a-1","method":"session/load","params":{"sessionId":"s1"}}`), "")
	h.Send([]byte(`{"jsonrpc":"2.0","id":"a-2","method":"session/prompt","params":{"sessionId":"s1","prompt":[{"type":"text","text":"fix the build\nplease"}]}}`), "")
	if !h.Busy() {
		t.Error("a hub with a prompt out is not busy")
	}
	f.say(`{"jsonrpc":"2.0","id":"a-1","result":{}}`)
	f.say(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Done."}}}}`)
	f.say(`{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"s1","toolCall":{"title":"Allow: rm -rf x"}}}`)
	select {
	case n := <-notices:
		if n.Kind != "ask" || n.Title != "Needs your answer: fix the build" || n.Body != "rm -rf x" || n.Session != "s1" {
			t.Errorf("notice %+v", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no notice of the question")
	}
	// Someone looks: the turn's end is not a notice.
	h.Join(-1)
	f.say(`{"jsonrpc":"2.0","id":"a-2","result":{"stopReason":"end_turn"}}`)
	waitUpto(t, h, 5)
	select {
	case n := <-notices:
		t.Fatalf("a notice while someone looks: %+v", n)
	case <-time.After(50 * time.Millisecond):
	}
	if h.Busy() {
		t.Error("the hub is busy after its turn ended")
	}
	if h.Session() != "s1" {
		t.Errorf("session %q", h.Session())
	}
}

// When the agent's output ends, readers are told and no client can join.
func TestEndIsReported(t *testing.T) {
	h, f := rig(t, nil)
	f.say(`{"n":0}`)
	read(t, h, 0, 1)
	f.out.Close()
	deadline := time.After(5 * time.Second)
	for {
		_, st, changed := h.Next(1)
		if st.Ended {
			break
		}
		select {
		case <-changed:
		case <-deadline:
			t.Fatal("the end was never reported")
		}
	}
	if h.Join(0) {
		t.Error("a client joined an ended hub")
	}
	if h.Send([]byte(`{}`), "") {
		t.Error("a send to an ended hub reported success")
	}
}
