package share

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sync"
	"sync/atomic"
)

// The sharing protocol: how a client talks to a hub over a connection, one
// JSON object a line. The client's first line says what it wants:
//
//	{"hub": "", "after": -1}        read the log from the start
//	{"hub": "<id>", "after": 41}    read on, in that hub's log, after entry 41
//	{"hub": "<id>", "watch": true}  no log: only notices (see below)
//
// With "kept": true the client takes the agent to be one that keeps running.
//
// and then each line is a message for the agent, or a request of its own:
//
//	{"send": <JSON-RPC message>, "key": "k"}
//	{"call": "<id>", "method": "session/list", "params": {}}
//	{"bye": true}
//
// A key names a message: one sent again under a key the hub has seen is not
// passed on twice. A call's request and answer stay out of the log.
//
// A bye is a client leaving who does not want the agent kept for it: the hub
// ends the client's stream, and the agent exits if no other client is joined
// (what runs is stopped); otherwise it goes on. The hub says which, last:
//
//	{"left": {"stopped": false, "viewers": 1}}
//
// A client that leaves without a bye leaves the agent running.
//
// The clients share the agent's one connection and read every answer, so
// the ids of their requests must differ: a client makes its ids with a
// prefix of its own (a random one will do). A request whose id is that of
// one still waiting for its answer is refused. The hub's own requests have
// ids that start "hub:". The agent's own requests (a
// permission question) reach every client: the first answer is passed on
// and logged, and a later one is dropped.
//
// The hub's lines:
//
//	{"hello": {"hub": "<id>", "upto": 41, "socket": "<path>", "does": 1}}
//	    first; upto is the log's last entry now, socket where the hub's
//	    agent takes more sharing clients
//	{"seq": 42, "msg": <JSON-RPC message>}   an entry: the agent's message,
//	{"seq": 43, "sent": true, "msg": ...}    or one a client sent
//	{"answer": "<id>", "msg": <JSON-RPC answer>}, or {"answer": "<id>", "error": "..."}
//	{"refused": <id>, "error": "..."}   the client's request with this id was
//	    not passed on: another request with that id waits for its answer
//	{"state": {...}}   what the hub reads for its clients that is no message
//	    (see Hub.Share): whole, once the client has read the log, and again
//	    whenever it has changed
//	{"notice": {"kind", "title", "body", "session"}}   to a watcher, of what
//	    happened while no client was reading the log
//	{"gone": true}    last: that hub is no more; start over
//	{"closed": true}  last: the agent's connection to the hub ended
//
// A client that reads the log counts as someone looking; a watcher does not.

// Does is what a hub says of itself in its hello: 1 for a hub that does the
// steps no one client owns (see the package comment). A hub from before
// that says nothing, and its clients did them.
const Does = 1

// Hello is a sharing client's first line.
type Hello struct {
	Hub   string `json:"hub"`
	After int64  `json:"after"`
	Watch bool   `json:"watch"`
	// Kept says the client takes the agent to be one that keeps running
	// when its clients leave, as one that asked for it would.
	Kept bool `json:"kept"`
}

// clientLine is a line a sharing client sends after its first.
type clientLine struct {
	Send   json.RawMessage `json:"send"`
	Key    string          `json:"key"`
	Call   string          `json:"call"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Bye    bool            `json:"bye"`
}

// lineWriter writes whole lines from several goroutines.
type lineWriter struct {
	mu sync.Mutex
	w  io.Writer
}

// LineWriter writes the protocol's lines, one JSON value each, from several
// goroutines: what a program that speaks to a hub writes with.
type LineWriter = lineWriter

// NewLineWriter is a LineWriter on w.
func NewLineWriter(w io.Writer) *LineWriter { return &lineWriter{w: w} }

// WriteLine writes v as one line.
func (l *lineWriter) WriteLine(v any) error { return l.write(v) }

func (l *lineWriter) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.w.Write(append(b, '\n'))
	return err
}

// maxLine bounds one line from a sharing client (a prompt with images).
const maxLine = 96 << 20

// Left is what a client that said bye is told: whether its leaving ended the
// agent, and how many other clients stay joined.
type Left struct {
	Stopped bool `json:"stopped"`
	Viewers int  `json:"viewers"`
	// Running: nobody else is joined, but a prompt a client sent is still
	// unanswered; the agent finishes it and then ends, jobs and its own
	// turns notwithstanding (Stopped is false).
	Running bool `json:"running,omitempty"`
}

// Serve serves one sharing client on in and out until it leaves, its hub
// ends or ctx does. join finds the hub the client's first line asks for, and
// joins it as a viewer unless the client only watches; it reports false
// when that hub is no more. socket is told to the
// client as where more sharing clients connect. bye, if not nil, is called
// when a client that joined as a viewer says bye, after it has left: it ends
// the agent if it is to, and says whether it did.
func Serve(ctx context.Context, in io.Reader, out io.Writer, socket string, join func(Hello) (*Hub, bool), bye func(*Hub) Left) {
	w := &lineWriter{w: out}
	rd := bufio.NewReaderSize(in, 64<<10)
	first, err := readLine(rd, 1<<20)
	if err != nil {
		return
	}
	hello := Hello{After: -1}
	if json.Unmarshal(first, &hello) != nil {
		_ = w.write(map[string]any{"gone": true})
		return
	}
	h, ok := join(hello)
	if !ok {
		_ = w.write(map[string]any{"gone": true})
		return
	}
	next := int64(math.MaxInt64) // a watcher reads no entries
	var said atomic.Bool         // the client said bye
	var notices <-chan Notice
	if hello.Watch {
		var stop func()
		notices, stop = h.Watch()
		defer stop()
	} else {
		defer func() {
			if !said.Load() {
				return
			}
			left := Left{Viewers: h.Viewers()}
			if bye != nil {
				left = bye(h)
			}
			_ = w.write(map[string]any{"left": left})
		}()
		defer h.Leave()
		next = hello.After + 1
	}
	_, st, _ := h.Next(math.MaxInt64)
	if w.write(map[string]any{"hello": map[string]any{"hub": h.ID(), "upto": st.Upto, "socket": socket, "does": Does}}) != nil {
		return
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		for {
			line, err := readLine(rd, maxLine)
			if err != nil {
				return
			}
			var m clientLine
			if json.Unmarshal(line, &m) != nil {
				continue
			}
			switch {
			case m.Bye && !hello.Watch:
				said.Store(true)
				return
			case len(m.Send) > 0:
				// A hub that has ended says so below.
				if err := h.Send(m.Send, m.Key); errors.Is(err, ErrID) {
					var req struct {
						ID json.RawMessage `json:"id"`
					}
					_ = json.Unmarshal(m.Send, &req)
					_ = w.write(map[string]any{"refused": req.ID, "error": err.Error()})
				}
			case m.Call != "":
				go func() {
					answer, err := h.Call(ctx, m.Method, m.Params)
					if err != nil {
						_ = w.write(map[string]any{"answer": m.Call, "error": err.Error()})
						return
					}
					_ = w.write(map[string]any{"answer": m.Call, "msg": json.RawMessage(answer)})
				}()
			}
		}
	}()

	told := 0 // the change of the shared state the client has
	for {
		entries, st, changed := h.Next(next)
		for _, e := range entries {
			line := map[string]any{"seq": e.Seq, "msg": json.RawMessage(e.Line)}
			if e.Sent {
				line["sent"] = true
			}
			if w.write(line) != nil {
				return
			}
		}
		if !hello.Watch {
			next = st.Next
			if next <= st.Upto {
				continue // the log holds more than was read at once
			}
			if st.SharedSeq != told {
				told = st.SharedSeq
				if w.write(map[string]any{"state": st.Shared}) != nil {
					return
				}
			}
		}
		switch {
		case st.Ended:
			_ = w.write(map[string]any{"closed": true})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case n := <-notices:
			if w.write(map[string]any{"notice": n}) != nil {
				return
			}
		}
	}
}

// readLine reads one line of at most max bytes, without its end.
func readLine(rd *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		part, more, err := rd.ReadLine()
		if err != nil {
			return nil, err
		}
		if len(line)+len(part) > max {
			return nil, errors.New("the line is too long")
		}
		line = append(line, part...)
		if !more {
			return line, nil
		}
	}
}
