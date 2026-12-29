package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// The pages do not talk to an agent of their own. Each agent has a hub (see
// `studio-agent share`), which keeps a numbered log of every message to and
// from the agent and lets several clients read it and send through it. The
// server is the pages' way to the hubs:
//
//   - a page's stream is one connection to the hub, whose log entries go to
//     the page as server-sent events;
//   - for each hub a page has reached, the server keeps one more connection,
//     a watcher. What a page posts goes to the hub on it, so a post arrives
//     though the page's stream has closed, and the hub tells it what happened
//     while no page was reading, which the server pushes to the browsers.
//
// The log, the agent and the questions it holds are the agent's: a restart
// of this server loses none of them.

// shareConn is one connection to a hub, speaking the sharing protocol: one
// JSON object a line.
type shareConn struct {
	wmu sync.Mutex
	in  io.Writer
	out *bufio.Reader
	// close hangs up; stderr, if not nil, is the end of what a program
	// started for the connection wrote there, once it has ended.
	close  func()
	stderr func() string
	// does is what the hub said it does itself (share.Does).
	does int
	// hub is the id of the hub a page's stream reached on it.
	hub string
	// eof is closed when a read has failed: the hub's lines are at an end.
	eof     chan struct{}
	eofOnce sync.Once
}

func newShareConn(in io.Writer, out io.Reader, hangUp func(), stderr func() string) *shareConn {
	var once sync.Once
	return &shareConn{in: in, out: bufio.NewReaderSize(out, 64<<10), close: func() { once.Do(hangUp) }, stderr: stderr, eof: make(chan struct{})}
}

func (c *shareConn) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.in.Write(append(b, '\n'))
	return err
}

// hubLine is a line a hub writes.
type hubLine struct {
	Hello *struct {
		Hub    string `json:"hub"`
		Upto   int64  `json:"upto"`
		Does   int    `json:"does"`
		Socket string `json:"socket"`
	} `json:"hello"`
	Seq    *int64          `json:"seq"`
	Sent   bool            `json:"sent"`
	Msg    json.RawMessage `json:"msg"`
	Answer string          `json:"answer"`
	Error  string          `json:"error"`
	Notice *struct {
		Kind    string `json:"kind"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		Session string `json:"session"`
	} `json:"notice"`
	// State is what the hub reads for its clients that is no message.
	State  json.RawMessage `json:"state"`
	Gone   bool            `json:"gone"`
	Closed bool            `json:"closed"`
}

// read is the hub's next line.
func (c *shareConn) read() (hubLine, error) {
	var l hubLine
	for {
		var line []byte
		for {
			part, more, err := c.out.ReadLine()
			if err != nil {
				c.eofOnce.Do(func() { close(c.eof) })
				return l, err
			}
			line = append(line, part...)
			if !more {
				break
			}
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if err := json.Unmarshal(line, &l); err != nil {
			return l, fmt.Errorf("the agent wrote a line that is not the sharing protocol's: %w", err)
		}
		return l, nil
	}
}

// hubRef is a hub a page has reached: where its agent takes connections, and
// the server's own connection to it.
type hubRef struct {
	id     string
	socket string
	// session is the session a page asked for when it reached the hub, ""
	// for a hub reached for a new session.
	session string
	w       *shareConn
	gone    chan struct{} // closed when the watcher's connection ended

	mu      sync.Mutex
	calls   map[string]chan hubLine
	callSeq int
}

// helloWait is how long a hub is given to answer a connection's first line.
var helloWait = 10 * time.Second

// watch is the server's connection to a hub, made when the first page
// reaches the hub. session is the session that page asked for.
func (s *server) watch(id, socket, session string) (*hubRef, error) {
	if ref := s.hub(id); ref != nil {
		return ref, nil
	}
	// Not under s.mu: an agent that does not answer must not hold up the
	// pages of the others.
	c, err := s.dial(socket)
	if err != nil {
		return nil, err
	}
	t := time.AfterFunc(helloWait, c.close)
	err = c.write(map[string]any{"hub": id, "watch": true})
	var l hubLine
	if err == nil {
		l, err = c.read()
	}
	if !t.Stop() || err != nil || l.Hello == nil {
		c.close()
		return nil, errors.New("the agent's hub has gone")
	}
	ref := &hubRef{id: id, socket: socket, session: session, w: c, gone: make(chan struct{}), calls: map[string]chan hubLine{}}
	s.mu.Lock()
	if have := s.hubs[id]; have != nil {
		s.mu.Unlock()
		c.close() // another page reached the hub meanwhile
		return have, nil
	}
	s.hubs[id] = ref
	s.mu.Unlock()
	go s.watching(ref)
	return ref, nil
}

// lockOpening makes the pages that open one session take turns, from the
// start of its agent until the server knows the agent's hub. The session's
// own record of its agent is written only once the session has loaded, so
// without this two pages that open it together would each start an agent.
func (s *server) lockOpening(session string) (unlock func()) {
	s.mu.Lock()
	m := s.opening[session]
	if m == nil {
		m = &sync.Mutex{}
		s.opening[session] = m
	}
	s.mu.Unlock()
	m.Lock()
	var once sync.Once
	return func() { once.Do(m.Unlock) }
}

// hubOf is a hub a page reached by asking for the session, or nil.
func (s *server) hubOf(session string) *hubRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ref := range s.hubs {
		if ref.session == session {
			return ref
		}
	}
	return nil
}

// watching reads a watcher's connection until it ends: the answers to the
// pages' calls, and the notices.
func (s *server) watching(ref *hubRef) {
	for {
		l, err := ref.w.read()
		if err != nil || l.Gone || l.Closed {
			break
		}
		switch {
		case l.Answer != "":
			ref.mu.Lock()
			c := ref.calls[l.Answer]
			delete(ref.calls, l.Answer)
			ref.mu.Unlock()
			if c != nil {
				c <- l
			}
		case l.Notice != nil:
			s.tell(notice{Title: l.Notice.Title, Body: l.Notice.Body, URL: "/#" + l.Notice.Session, Tag: l.Notice.Kind + "-" + l.Notice.Session})
		}
	}
	ref.w.close()
	s.mu.Lock()
	if s.hubs[ref.id] == ref {
		delete(s.hubs, ref.id)
	}
	s.mu.Unlock()
	close(ref.gone)
}

// hub is the hub a page names in `conn`, or nil.
func (s *server) hub(id string) *hubRef {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hubs[id]
}

// hangUp ends the server's connections to the hubs.
func (s *server) hangUp() {
	s.mu.Lock()
	hubs := s.hubs
	s.hubs = map[string]*hubRef{}
	s.mu.Unlock()
	for _, ref := range hubs {
		ref.w.close()
	}
}

// notice is something to tell a person who is not looking.
type notice struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

// notify tells the subscribed browsers something happened while no page
// was looking.
func (s *server) notify(n notice) {
	if s.push == nil {
		return
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return
	}
	go s.push.send(payload, "")
}

// stream connects a page to a hub and sends it the hub's log as server-sent
// events, each with its sequence number as id: the agent's messages as plain
// events, the pages' own as `sent` events. Before them comes `hello`
// ({"conn", "upto", "does"}): the hub's id, to send under and to come back with,
// and the last sequence number the log holds now. After them: `closed`
// ({"error": the end of the agent's stderr}) when the agent's connection has
// ended, or `gap` when the hub was replaced: the page starts over.
//
// With `conn` and `after` the page continues a stream that broke: it reads on
// in that hub's log, and gets 410 when the hub is no more. It names its `session` too, so that the hub is found though this
// server has been restarted since. Without `conn` the page reads a log from
// the start: the hub of the agent kept running for `session`, or a new
// agent's.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	session := q.Get("session")
	if session != "" && !validSession(session) {
		http.Error(w, "bad session id", http.StatusBadRequest)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	after := int64(-1)
	again := q.Get("conn")
	if again != "" {
		var err error
		if after, err = strconv.ParseInt(q.Get("after"), 10, 64); err != nil {
			http.Error(w, "bad after", http.StatusBadRequest)
			return
		}
	}
	p := &pageStream{w: w, fl: fl}
	c, upto := s.reach(p, again, after, session)
	if c == nil {
		return
	}
	defer c.close()
	fmt.Fprintf(w, "event: hello\ndata: {\"conn\":%q,\"upto\":%d,\"does\":%d}\n\n", c.hub, upto, c.does)
	fl.Flush()
	p.copy(r.Context(), c, s.ping)
}

// pageStream is a page's stream of events.
type pageStream struct {
	w  http.ResponseWriter
	fl http.Flusher
}

// begin starts the stream of events: no HTTP error can follow it.
func (p *pageStream) begin() {
	hd := p.w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-cache")
	hd.Set("X-Accel-Buffering", "no")
}

// closed tells the page its agent's connection ended, with the end of what
// a program started for it wrote to stderr.
func (p *pageStream) closed(c *shareConn) {
	text := ""
	if c.stderr != nil {
		text = c.stderr()
	}
	detail, _ := json.Marshal(map[string]string{"error": text})
	fmt.Fprintf(p.w, "event: closed\ndata: %s\n\n", detail)
	p.fl.Flush()
}

// gap tells the page to start over, on a new stream from the start.
func (p *pageStream) gap() {
	io.WriteString(p.w, "event: gap\ndata: {}\n\n")
	p.fl.Flush()
}

// gone answers a page whose hub is no more.
func (p *pageStream) gone() {
	http.Error(p.w, "that connection has gone", http.StatusGone)
}

// reach connects a page's stream to its hub: the hub `again` names, to read
// on after entry `after`, or else the hub of the session's agent, or a new
// agent's, from the start. It returns the connection, on which the hub's
// entries follow, and the log's last entry now. When there is none it has
// answered the page itself, and returns nil.
func (s *server) reach(p *pageStream, again string, after int64, session string) (c *shareConn, upto int64) {
	opened := func() {} // lets the next page that opens this session go on
	var err error
	switch {
	case again != "":
		switch ref := s.hub(again); {
		case ref != nil:
			c, err = s.dial(ref.socket)
		case session != "":
			c, err = s.start(session)
		default:
			err = errors.New("no such hub")
		}
		if err != nil {
			p.gone()
			return nil, 0
		}
	default:
		if session != "" {
			// One page at a time, until the hub is known (see lockOpening).
			opened = s.lockOpening(session)
			if ref := s.hubOf(session); ref != nil {
				c, err = s.dial(ref.socket)
			}
		}
		if c == nil || err != nil {
			c, err = s.start(session)
		}
		if err != nil {
			opened()
			http.Error(p.w, "could not start studio-agent: "+err.Error(), http.StatusInternalServerError)
			return nil, 0
		}
	}
	ok, conn := false, c // c is nil by the time a failed reach returns
	defer func() {
		opened() // if it was not before: the hub is known, or will not be
		if !ok {
			conn.close()
		}
	}()

	var first hubLine
	if err = c.write(map[string]any{"hub": again, "after": after, "kept": true}); err == nil {
		first, err = c.read()
	}
	switch {
	case again != "" && (err != nil || first.Hello == nil):
		p.gone()
		return nil, 0
	case err != nil || first.Hello == nil:
		// The agent did not start (its stderr says why).
		p.begin()
		p.closed(c)
		return nil, 0
	}
	asked := ""
	if again == "" {
		asked = session
	}
	_, err = s.watch(first.Hello.Hub, first.Hello.Socket, asked)
	switch {
	case again != "" && err != nil:
		p.gone()
		return nil, 0
	case err != nil:
		// The hub was replaced between the two connections: start over.
		p.begin()
		p.gap()
		return nil, 0
	}
	p.begin()
	c.hub, c.does = first.Hello.Hub, first.Hello.Does
	ok = true
	return c, first.Hello.Upto
}

// copy sends the hub's lines on c to the page, and a ping every so often,
// until either end leaves.
func (p *pageStream) copy(ctx context.Context, c *shareConn, ping time.Duration) {
	type read struct {
		l   hubLine
		err error
	}
	lines := make(chan read)
	go func() {
		for {
			l, err := c.read()
			select {
			case lines <- read{l, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	tick := time.NewTicker(ping)
	defer tick.Stop()
	var out bytes.Buffer
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if _, err := io.WriteString(p.w, "event: ping\ndata: {}\n\n"); err != nil {
				return
			}
			p.fl.Flush()
		case rd := <-lines:
			switch l := rd.l; {
			case rd.err != nil, l.Closed:
				p.closed(c)
				return
			case l.Gone:
				p.gap()
				return
			case len(l.State) > 0:
				// No id: it is not an entry of the log to read on from.
				out.Reset()
				out.WriteString("event: state\ndata: ")
				out.Write(l.State)
				out.WriteString("\n\n")
				if _, err := p.w.Write(out.Bytes()); err != nil {
					return
				}
				p.fl.Flush()
			case l.Seq != nil:
				out.Reset()
				fmt.Fprintf(&out, "id: %d\n", *l.Seq)
				if l.Sent {
					out.WriteString("event: sent\n")
				}
				out.WriteString("data: ")
				out.Write(l.Msg)
				out.WriteString("\n\n")
				if _, err := p.w.Write(out.Bytes()); err != nil {
					return
				}
				p.fl.Flush()
			}
		}
	}
}

// maxMessage bounds one message from the page (a prompt with images).
const maxMessage = 64 << 20

// send passes one JSON-RPC message from the page to its hub. `key` names the
// message: the hub passes a key on once, so a page that cannot tell whether
// a post arrived posts it again.
func (s *server) send(w http.ResponseWriter, r *http.Request) {
	ref := s.hub(r.URL.Query().Get("conn"))
	if ref == nil {
		http.Error(w, "no such connection", http.StatusGone)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
	if err != nil {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	// One message is one line to the hub.
	var line bytes.Buffer
	if err := json.Compact(&line, body); err != nil {
		http.Error(w, "the message is not JSON", http.StatusBadRequest)
		return
	}
	if err := ref.w.write(map[string]any{"send": json.RawMessage(line.Bytes()), "key": r.URL.Query().Get("key")}); err != nil {
		http.Error(w, "the agent has gone", http.StatusGone)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// call makes one request to the agent for the page alone and answers with
// the agent's JSON-RPC answer. Neither is in the hub's log.
func (s *server) call(w http.ResponseWriter, r *http.Request) {
	ref := s.hub(r.URL.Query().Get("conn"))
	if ref == nil {
		http.Error(w, "no such connection", http.StatusGone)
		return
	}
	var req struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || req.Method == "" {
		http.Error(w, "want {\"method\", \"params\"}", http.StatusBadRequest)
		return
	}
	if len(req.Params) == 0 {
		req.Params = json.RawMessage("{}")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	ref.mu.Lock()
	ref.callSeq++
	id := strconv.Itoa(ref.callSeq)
	answer := make(chan hubLine, 1)
	ref.calls[id] = answer
	ref.mu.Unlock()
	defer func() {
		ref.mu.Lock()
		delete(ref.calls, id)
		ref.mu.Unlock()
	}()
	if err := ref.w.write(map[string]any{"call": id, "method": req.Method, "params": req.Params}); err != nil {
		http.Error(w, "the agent has gone", http.StatusGatewayTimeout)
		return
	}
	select {
	case l := <-answer:
		if l.Error != "" {
			http.Error(w, l.Error, http.StatusGatewayTimeout)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(l.Msg)
	case <-ref.gone:
		http.Error(w, "the agent has gone", http.StatusGatewayTimeout)
	case <-ctx.Done():
		http.Error(w, ctx.Err().Error(), http.StatusGatewayTimeout)
	}
}
