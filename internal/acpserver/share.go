package acpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"sync"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/share"
)

// Sharing. A kept agent has one client at a time: a second one that attaches
// takes it over. Clients that want to use the agent together connect to its
// other socket, <home>/agents/<pid>.share.sock, instead. There the agent's
// one client is a hub (internal/share), which keeps a numbered log of every
// message to and from the agent; each client reads that log and sends
// through the hub. A phone and a laptop then show the same session, a client
// that comes back reads on from where it stopped, and a permission question
// asked while nobody is connected waits for someone.
//
// The hub is made when the first sharing client connects, and takes the
// agent over like any client: one attached the plain way before it hears
// "attached elsewhere", and one that attaches the plain way after it takes
// the agent from the hub, whose clients are told their agent has gone.
//
// The protocol is one JSON object a line. The client's first line says what
// it wants:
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
// The agent's lines:
//
//	{"hello": {"hub": "<id>", "upto": 41}}   first; upto is the log's last entry now
//	{"seq": 42, "msg": <JSON-RPC message>}   an entry: the agent's message,
//	{"seq": 43, "sent": true, "msg": ...}    or one a client sent
//	{"answer": "<id>", "msg": <JSON-RPC answer>}, or {"answer": "<id>", "error": "..."}
//	{"notice": {"kind", "title", "body", "session"}}   to a watcher, of what
//	    happened while no client was reading the log
//	{"gone": true}    last: that hub, or that part of its log, is no more; start over
//	{"closed": true}  last: the agent's connection to the hub ended
//
// A client that reads the log counts as someone looking; a watcher does
// not, and neither keeps the agent from exiting when it has been idle.

// sharedHello is a sharing client's first line.
type sharedHello struct {
	Hub   string `json:"hub"`
	After int64  `json:"after"`
	Watch bool   `json:"watch"`
}

// sharedLine is a line a sharing client sends after its first.
type sharedLine struct {
	Send   json.RawMessage `json:"send"`
	Key    string          `json:"key"`
	Call   string          `json:"call"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// ServeShared runs an agent that is kept and shared from the start: in and
// out are its first sharing client, speaking the protocol above. The agent
// goes on when that client leaves, like one asked to with DetachMethod.
func ServeShared(ctx context.Context, cfg *config.Config, in io.Reader, out io.WriteCloser) error {
	s := newServer(ctx, cfg)
	OnDetach()
	if err := s.listen(); err != nil {
		return err
	}
	go s.serveShared(in, out)
	return s.run(ctx)
}

// listenShared opens the socket sharing clients connect on.
func (s *server) listenShared() error {
	path := agent.SharedSocket(os.Getpid())
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	// Only the user may connect: the socket lets its client run the agent.
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return err
	}
	s.cmu.Lock()
	s.shared = ln
	s.cmu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					slog.Warn("the agent's sharing socket failed", "err", err)
				}
				return
			}
			go s.serveShared(c, c)
		}
	}()
	return nil
}

func (s *server) unlistenShared() {
	s.cmu.Lock()
	ln := s.shared
	s.cmu.Unlock()
	if ln != nil {
		_ = ln.Close()
		_ = os.Remove(agent.SharedSocket(os.Getpid()))
	}
}

// hub is the hub that is the agent's client now, or nil.
func (s *server) hub() *share.Hub {
	if l := s.current(); l != nil {
		return l.hub
	}
	return nil
}

// newHub makes a hub the agent's client, in place of whoever was.
func (s *server) newHub() *share.Hub {
	// The hub writes the clients' messages on toAgent and reads the agent's
	// from fromAgent; the link is the agent's end of both.
	toAgentR, toAgentW := io.Pipe()
	fromAgentR, fromAgentW := io.Pipe()
	l := s.newLink(s.ctx, toAgentR, fromAgentW)
	// The agent goes on without the hub, as without a client that asked it to.
	l.keep.Do(func() { close(l.kept) })
	l.hub = share.New(toAgentW, fromAgentR, func(int) {
		select {
		case s.changed <- struct{}{}:
		default:
		}
	})
	s.takeOver(l)
	return l.hub
}

// joinHub finds the hub for a sharing client, and joins it as a viewer
// unless the client only watches. It reports false when the client asked
// for a hub, or a part of its log, that is no more.
func (s *server) joinHub(hello sharedHello) (*share.Hub, bool) {
	s.hmu.Lock()
	defer s.hmu.Unlock()
	h := s.hub()
	if hello.Hub != "" {
		// The client comes back to the hub it knows.
		if h == nil || h.ID() != hello.Hub {
			return nil, false
		}
		if hello.Watch {
			return h, true
		}
		return h, h.Join(hello.After)
	}
	if hello.Watch {
		return h, h != nil
	}
	// From the start: the hub there is, if its log still has its start.
	if h != nil && h.Join(-1) {
		return h, true
	}
	h = s.newHub()
	return h, h.Join(-1)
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

// maxSharedLine bounds one line from a sharing client (a prompt with images).
const maxSharedLine = 96 << 20

// serveShared serves one sharing client until it leaves or its hub ends.
func (s *server) serveShared(in io.Reader, out io.WriteCloser) {
	defer out.Close()
	w := &lineWriter{w: out}
	rd := bufio.NewReaderSize(in, 64<<10)
	first, err := readLine(rd, 1<<20)
	if err != nil {
		return
	}
	hello := sharedHello{After: -1}
	if json.Unmarshal(first, &hello) != nil {
		_ = w.write(map[string]any{"gone": true})
		return
	}
	h, ok := s.joinHub(hello)
	if !ok {
		_ = w.write(map[string]any{"gone": true})
		return
	}
	next := int64(math.MaxInt64) // a watcher reads no entries
	var notices <-chan share.Notice
	if hello.Watch {
		var stop func()
		notices, stop = h.Watch()
		defer stop()
	} else {
		defer h.Leave()
		next = hello.After + 1
	}
	_, st, _ := h.Next(math.MaxInt64)
	if w.write(map[string]any{"hello": map[string]any{"hub": h.ID(), "upto": st.Upto}}) != nil {
		return
	}

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	go func() {
		defer cancel()
		for {
			line, err := readLine(rd, maxSharedLine)
			if err != nil {
				return
			}
			var m sharedLine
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
