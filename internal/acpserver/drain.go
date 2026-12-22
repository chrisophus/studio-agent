package acpserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"sync"
)

// pending tracks the requests read from the client that have no reply yet,
// so that end of input does not end the agent before they are answered.
type pending struct {
	mu   sync.Mutex
	ids  map[string]int
	idle *sync.Cond
}

func newPending() *pending {
	p := &pending{ids: map[string]int{}}
	p.idle = sync.NewCond(&p.mu)
	return p
}

type envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
}

// idKey canonicalises a request id, so a reply that re-encodes it still matches.
func idKey(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func (p *pending) seen(line []byte) {
	var e envelope
	if json.Unmarshal(line, &e) != nil || len(e.ID) == 0 || e.Method == "" {
		return
	}
	p.mu.Lock()
	p.ids[idKey(e.ID)]++
	p.mu.Unlock()
}

func (p *pending) answered(line []byte) {
	var e envelope
	if json.Unmarshal(line, &e) != nil || len(e.ID) == 0 || e.Method != "" {
		return
	}
	p.mu.Lock()
	k := idKey(e.ID)
	if p.ids[k] > 1 {
		p.ids[k]--
	} else {
		delete(p.ids, k)
	}
	p.idle.Broadcast()
	p.mu.Unlock()
}

// wait blocks until every request read so far has been answered, or done
// or kept is closed.
func (p *pending) wait(done, kept <-chan struct{}) {
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-done:
		case <-kept:
		case <-stop:
			return
		}
		p.mu.Lock()
		p.ids = map[string]int{}
		p.idle.Broadcast()
		p.mu.Unlock()
	}()
	p.mu.Lock()
	for len(p.ids) > 0 {
		p.idle.Wait()
	}
	p.mu.Unlock()
}

// drainReader passes the client's messages on and, at end of input, holds
// back the end until the requests it passed on have been answered.
type drainReader struct {
	r    *bufio.Reader
	p    *pending
	done <-chan struct{}
	// kept is closed when the client asked the agent to keep running: it
	// will not read the replies, so end of input is not held back for them.
	kept <-chan struct{}
	// ready is closed once the connection is built; nothing is read before,
	// so no request is handled while the server is still being set up.
	ready <-chan struct{}
	buf   []byte
	err   error
}

func (d *drainReader) Read(b []byte) (int, error) {
	<-d.ready
	if len(d.buf) == 0 {
		if d.err == nil {
			line, err := d.r.ReadBytes('\n')
			d.p.seen(bytes.TrimSpace(line))
			d.buf, d.err = line, err
		}
		if len(d.buf) == 0 {
			if d.err == io.EOF {
				d.p.wait(d.done, d.kept)
			}
			return 0, d.err
		}
	}
	n := copy(b, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}

// answerWriter notes the replies written to the client.
type answerWriter struct {
	w io.Writer
	p *pending
}

func (a answerWriter) Write(b []byte) (int, error) {
	n, err := a.w.Write(b)
	for _, line := range bytes.Split(b[:n], []byte("\n")) {
		if len(line) > 0 {
			a.p.answered(line)
		}
	}
	return n, err
}
