package share

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sync"
)

// The sharing protocol: how a client talks to a hub over a connection, one
// JSON object a line. The client's first line says what it wants:
//
//	{"hub": "", "after": -1}        read the log from the start
//	{"hub": "<id>", "after": 41}    read on, in that hub's log, after entry 41
//	{"hub": "<id>", "watch": true}  no log: only notices (see below)
//
// and then each line is a message for the agent, or a request of its own:
//
//	{"send": <JSON-RPC message>, "key": "k"}
//	{"call": "<id>", "method": "session/list", "params": {}}
//
// A key names a message: one sent again under a key the hub has seen is not
// passed on twice. A call's request and answer stay out of the log.
//
// The hub's lines:
//
//	{"hello": {"hub": "<id>", "upto": 41, "socket": "<path>"}}
//	    first; upto is the log's last entry now, socket where the hub's
//	    agent takes more sharing clients
//	{"seq": 42, "msg": <JSON-RPC message>}   an entry: the agent's message,
//	{"seq": 43, "sent": true, "msg": ...}    or one a client sent
//	{"answer": "<id>", "msg": <JSON-RPC answer>}, or {"answer": "<id>", "error": "..."}
//	{"notice": {"kind", "title", "body", "session"}}   to a watcher, of what
//	    happened while no client was reading the log
//	{"gone": true}    last: that hub, or that part of its log, is no more; start over
//	{"closed": true}  last: the agent's connection to the hub ended
//
// A client that reads the log counts as someone looking; a watcher does not.

// Hello is a sharing client's first line.
type Hello struct {
	Hub   string `json:"hub"`
	After int64  `json:"after"`
	Watch bool   `json:"watch"`
}

// clientLine is a line a sharing client sends after its first.
type clientLine struct {
	Send   json.RawMessage `json:"send"`
	Key    string          `json:"key"`
	Call   string          `json:"call"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// lineWriter writes whole lines from several goroutines.
type lineWriter struct {
	mu sync.Mutex
	w  io.Writer
}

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

// Serve serves one sharing client on in and out until it leaves, its hub
// ends or ctx does. join finds the hub the client's first line asks for, and
// joins it as a viewer unless the client only watches; it reports false
// when that hub, or that part of its log, is no more. socket is told to the
// client as where more sharing clients connect.
func Serve(ctx context.Context, in io.Reader, out io.Writer, socket string, join func(Hello) (*Hub, bool)) {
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
	var notices <-chan Notice
	if hello.Watch {
		var stop func()
		notices, stop = h.Watch()
		defer stop()
	} else {
		defer h.Leave()
		next = hello.After + 1
	}
	_, st, _ := h.Next(math.MaxInt64)
	if w.write(map[string]any{"hello": map[string]any{"hub": h.ID(), "upto": st.Upto, "socket": socket}}) != nil {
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
			case len(m.Send) > 0:
				h.Send(m.Send, m.Key) // a hub that has ended says so below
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
			next = e.Seq + 1
		}
		if !hello.Watch && next <= st.Upto {
			next = st.Upto + 1 // the last entries were replaced by later ones
		}
		switch {
		case st.Gap && !hello.Watch:
			_ = w.write(map[string]any{"gone": true})
			return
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
