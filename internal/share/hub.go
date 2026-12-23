// Package share lets several clients use one agent connection. A Hub is the
// agent's one ACP client; the clients that join it read a numbered log of
// every message to and from the agent, and send through it. A client is a
// function of that log: one that joins later (a reload, a second device)
// reads it from the start and shows what the first one shows, and one that
// comes back reads on from the last number it has.
//
// While no client is joined the hub goes on reading the agent, so a
// permission question waits for a client instead of being refused.
package share

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// Hub is one agent connection and the clients that share it.
type Hub struct {
	id   string
	in   io.WriteCloser
	inMu sync.Mutex // one message at a time to the agent, in log order

	mu sync.Mutex
	// log[i] has sequence number first+i. An entry with no line was
	// replaced by a later one (a command's output so far).
	log     []entry
	first   int64
	size    int
	trimmed bool          // the start of the log was dropped: no client can read it from the start
	changed chan struct{} // closed, and made anew, at each change
	viewers int
	ended   bool // the agent's output ended
	closed  bool // its input was closed by the hub

	// What the hub reads out of the messages, to know what to tell someone
	// who is not looking, and of which session.
	session  string           // the session the clients opened or made
	title    string           // its first message, for a notice
	prompts  map[string]bool  // ids of prompts not yet answered
	woken    bool             // a turn the agent started itself is running
	progress map[string]int64 // tool call id -> its last output-so-far update
	reply    []byte           // the start of the reply being written
	// calls are the requests a client made for itself alone (see Call):
	// their answers go back to it and stay out of the log.
	calls   map[string]chan []byte
	callSeq int
	// keys are the keys of the messages clients sent (see Send), oldest
	// first, so that one sent twice goes to the agent once.
	keys    map[string]bool
	keyList []string
	// opening are the ids of the session/new and session/load requests not
	// yet answered: the hub's session is being made or opened.
	opening map[string]string
	// watchers are told the notices, each on its own channel.
	watchers map[chan Notice]bool
	// onViewers is called, without the lock, when the count of viewers
	// changes.
	onViewers func(int)
}

type entry struct {
	line []byte
	sent bool // from a client to the agent
}

// Entry is one message of the log.
type Entry struct {
	Seq  int64
	Sent bool // from a client to the agent
	Line []byte
}

// Notice is something to tell a person who is not looking: no client had
// joined as a viewer when it happened.
type Notice struct {
	// Kind is "ask" (a command waits for an answer) or "turn" (a turn
	// ended or failed).
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	Session string `json:"session"`
}

// MaxLog bounds a hub's log, in bytes. Past it the oldest entries go; a
// client that needs them asks for a hub of its own.
var MaxLog = 32 << 20

// maxKeys is how many message keys a hub remembers.
const maxKeys = 4096

// New makes a hub that writes the clients' messages to in and reads the
// agent's from out, one JSON-RPC message a line, until out ends. onViewers,
// if not nil, hears each change in the count of viewers.
func New(in io.WriteCloser, out io.Reader, onViewers func(int)) *Hub {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	h := &Hub{id: hex.EncodeToString(b), in: in, changed: make(chan struct{}), prompts: map[string]bool{},
		progress: map[string]int64{}, calls: map[string]chan []byte{}, keys: map[string]bool{},
		opening: map[string]string{}, watchers: map[chan Notice]bool{}, onViewers: onViewers}
	go h.read(out)
	return h
}

// ID names the hub: a client that comes back gives it, to read on only in
// the log it was reading.
func (h *Hub) ID() string { return h.id }

// read takes the agent's messages into the log until its output ends.
func (h *Hub) read(out io.Reader) {
	rd := bufio.NewReader(out)
	for {
		line, err := rd.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			h.fromAgent(line)
		}
		if err != nil {
			break
		}
	}
	// Not under inMu: a write to an agent that stopped reading holds it,
	// and closing the pipe is what ends that write.
	_ = h.in.Close()
	h.mu.Lock()
	h.ended = true
	h.wake()
	h.mu.Unlock()
}

// wake tells the waiting readers of a change. The lock is held.
func (h *Hub) wake() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// add appends a message to the log. The lock is held.
func (h *Hub) add(line []byte, sent bool) int64 {
	h.log = append(h.log, entry{line, sent})
	h.size += len(line)
	for h.size > MaxLog && len(h.log) > 1 {
		h.size -= len(h.log[0].line)
		h.log = h.log[1:]
		h.first++
		h.trimmed = true
	}
	h.wake()
	return h.first + int64(len(h.log)) - 1
}

// drop empties an entry a later one replaces. The lock is held.
func (h *Hub) drop(seq int64) {
	if i := seq - h.first; i >= 0 && i < int64(len(h.log)) {
		h.size -= len(h.log[i].line)
		h.log[i].line = nil
	}
}

// message is the parts of a JSON-RPC message the hub looks at.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		SessionID string `json:"sessionId"`
		Running   bool   `json:"running"`
		Update    struct {
			Kind       string          `json:"sessionUpdate"`
			ToolCallID string          `json:"toolCallId"`
			Status     string          `json:"status"`
			Content    json.RawMessage `json:"content"`
		} `json:"update"`
		ToolCall struct {
			Title string `json:"title"`
		} `json:"toolCall"`
		Prompt []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"prompt"`
		Meta struct {
			Steer bool `json:"steer"`
		} `json:"_meta"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func (h *Hub) fromAgent(line []byte) {
	var m message
	_ = json.Unmarshal(line, &m)
	var tell *Notice
	h.mu.Lock()
	if m.Method == "" {
		if c, ok := h.calls[string(m.ID)]; ok {
			delete(h.calls, string(m.ID))
			h.mu.Unlock()
			c <- line
			return
		}
	}
	seq := h.add(line, false)
	switch {
	case m.Method == "session/update":
		u := m.Params.Update
		switch u.Kind {
		case "tool_call_update":
			// A running command's update holds all its output so far, once
			// a second: only the last one is worth keeping.
			if old, ok := h.progress[u.ToolCallID]; ok {
				h.drop(old)
				delete(h.progress, u.ToolCallID)
			}
			if u.Status == "" || u.Status == "in_progress" || u.Status == "pending" {
				h.progress[u.ToolCallID] = seq
			}
		case "tool_call":
			h.reply = h.reply[:0]
		case "agent_message_chunk":
			var c struct {
				Text string `json:"text"`
			}
			if m.Params.SessionID == h.session && len(h.reply) < 400 && json.Unmarshal(u.Content, &c) == nil {
				h.reply = append(h.reply, c.Text...)
			}
		}
	case m.Method == "session/request_permission":
		tell = h.notice("ask", "Needs your answer", strings.TrimPrefix(m.Params.ToolCall.Title, "Allow: "))
	case m.Method == "_studio-agent/woken_turn":
		if m.Params.SessionID == h.session {
			h.woken = m.Params.Running
			if !h.woken {
				tell = h.turnEnded(false)
			}
		}
	case m.Method == "" && len(m.ID) > 0:
		if h.prompts[string(m.ID)] {
			delete(h.prompts, string(m.ID))
			tell = h.turnEnded(len(m.Error) > 0)
		}
		if method, ok := h.opening[string(m.ID)]; ok {
			delete(h.opening, string(m.ID))
			if method == "session/load" && len(m.Error) > 0 {
				// The session did not open: the hub is not that session's.
				h.session = ""
			}
		}
		if h.session == "" && len(m.Result) > 0 {
			var r struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(m.Result, &r) == nil {
				h.session = r.SessionID
			}
		}
	}
	var to []chan Notice
	if tell != nil && h.viewers == 0 { // with a viewer, someone is looking
		for c := range h.watchers {
			to = append(to, c)
		}
	}
	h.mu.Unlock()
	for _, c := range to {
		select {
		case c <- *tell:
		default: // a watcher that does not read misses it
		}
	}
}

// turnEnded is the notice of a turn's end. The lock is held.
func (h *Hub) turnEnded(failed bool) *Notice {
	body := strings.TrimSpace(string(h.reply))
	h.reply = h.reply[:0]
	if failed {
		return h.notice("turn", "The turn failed", body)
	}
	return h.notice("turn", "The turn ended", body)
}

// notice names the session in the title. The lock is held.
func (h *Hub) notice(kind, what, body string) *Notice {
	title := what
	if h.title != "" {
		title += ": " + h.title
	}
	if r := []rune(body); len(r) > 240 {
		body = string(r[:240]) + "…"
	}
	return &Notice{Kind: kind, Title: title, Body: body, Session: h.session}
}

// Send passes a client's message to the agent and logs it. It reports false
// when the agent has gone.
//
// A client that cannot tell whether its message arrived sends it again with
// the same key, and clients that may both make the same request (the first
// one to an agent, the follow-up to a fork) give it the same key: a message
// whose key was seen is not sent again.
func (h *Hub) Send(line []byte, key string) bool {
	var m message
	_ = json.Unmarshal(line, &m)
	h.inMu.Lock()
	defer h.inMu.Unlock()
	if key != "" {
		h.mu.Lock()
		seen := h.keys[key]
		if !seen {
			h.keys[key] = true
			h.keyList = append(h.keyList, key)
			if len(h.keyList) > maxKeys {
				delete(h.keys, h.keyList[0])
				h.keyList = h.keyList[1:]
			}
		}
		h.mu.Unlock()
		if seen {
			return true
		}
	}
	// Logged before it is written: the agent's answer must come after it
	// in the log, and inMu keeps the log's order the order of the writes.
	h.mu.Lock()
	h.sent(m, line)
	h.mu.Unlock()
	_, err := h.in.Write(append(line, '\n'))
	return err == nil
}

// sent logs a client's message and notes what the hub needs of it. The
// caller holds h.mu.
func (h *Hub) sent(m message, line []byte) {
	if (m.Method == "session/new" || m.Method == "session/load") && len(m.ID) > 0 {
		h.opening[string(m.ID)] = m.Method
		if m.Method == "session/load" && m.Params.SessionID != "" {
			h.session = m.Params.SessionID
		}
	}
	if m.Method == "session/prompt" && m.Params.SessionID == h.session && !m.Params.Meta.Steer && len(m.ID) > 0 {
		h.prompts[string(m.ID)] = true
		h.reply = h.reply[:0]
		if h.title == "" {
			for _, c := range m.Params.Prompt {
				if c.Type == "text" && c.Text != "" {
					t, _, _ := strings.Cut(strings.TrimSpace(c.Text), "\n")
					if r := []rune(t); len(r) > 60 {
						t = string(r[:60]) + "…"
					}
					h.title = t
					break
				}
			}
		}
	}
	h.add(line, true)
}

// Call sends the agent a request for one client alone and waits for the
// answer, which it returns as the agent wrote it. Neither is logged: this is
// for what a client asks to draw something of its own (the list of
// sessions, the jobs), which another client reading the log has no use for.
func (h *Hub) Call(ctx context.Context, method string, params json.RawMessage) ([]byte, error) {
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	h.mu.Lock()
	h.callSeq++
	id := fmt.Sprintf("hub-%d", h.callSeq)
	key, _ := json.Marshal(id)
	c := make(chan []byte, 1)
	h.calls[string(key)] = c
	h.mu.Unlock()
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err == nil {
		h.inMu.Lock()
		_, err = h.in.Write(append(line, '\n'))
		h.inMu.Unlock()
	}
	if err == nil {
		h.mu.Lock()
		changed, ended := h.changed, h.ended
		h.mu.Unlock()
		for err == nil && !ended {
			select {
			case answer := <-c:
				return answer, nil
			case <-ctx.Done():
				err = ctx.Err()
			case <-changed:
				h.mu.Lock()
				changed, ended = h.changed, h.ended
				h.mu.Unlock()
			}
		}
		if err == nil {
			// The answer may have come just before the agent's end.
			select {
			case answer := <-c:
				return answer, nil
			default:
			}
			err = errors.New("the agent has gone")
		}
	}
	h.mu.Lock()
	delete(h.calls, string(key))
	h.mu.Unlock()
	return nil, err
}

// Join adds a viewer who reads the log after entry `after` (-1: from the
// start). It reports false when the log no longer holds what comes next, or
// the hub has ended: the client then needs a hub of its own. Leave undoes it.
func (h *Hub) Join(after int64) bool {
	h.mu.Lock()
	if after+1 < h.first || h.ended || h.closed {
		h.mu.Unlock()
		return false
	}
	h.viewers++
	n := h.viewers
	h.mu.Unlock()
	if h.onViewers != nil {
		h.onViewers(n)
	}
	return true
}

// Leave takes a viewer off the hub.
func (h *Hub) Leave() {
	h.mu.Lock()
	h.viewers--
	n := h.viewers
	h.mu.Unlock()
	if h.onViewers != nil {
		h.onViewers(n)
	}
}

// Watch gives the notices of what happens while no viewer is joined. A
// watcher is not a viewer. stop ends it.
func (h *Hub) Watch() (notices <-chan Notice, stop func()) {
	c := make(chan Notice, 16)
	h.mu.Lock()
	h.watchers[c] = true
	h.mu.Unlock()
	return c, func() {
		h.mu.Lock()
		delete(h.watchers, c)
		h.mu.Unlock()
	}
}

// State is where a hub's log stands.
type State struct {
	// Upto is the last sequence number the log holds, -1 when it is empty.
	Upto int64
	// Gap says the log no longer holds the entry asked for.
	Gap bool
	// Ended says the agent's output has ended: nothing more will come.
	Ended bool
}

// Next returns the entries from sequence number next on, where the log
// stands, and a channel that is closed at the next change. An entry a later
// one replaced is left out.
func (h *Hub) Next(next int64) ([]Entry, State, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := State{Upto: h.first + int64(len(h.log)) - 1, Ended: h.ended, Gap: next < h.first}
	var out []Entry
	for !st.Gap && next < h.first+int64(len(h.log)) {
		if e := h.log[next-h.first]; e.line != nil {
			out = append(out, Entry{Seq: next, Sent: e.sent, Line: e.line})
		}
		next++
	}
	return out, st, h.changed
}

// Viewers is how many clients are joined.
func (h *Hub) Viewers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.viewers
}

// Session is the session the hub's clients opened or made, "" before that.
func (h *Hub) Session() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session
}

// Whole says whether a client can still read the hub's log from the start.
func (h *Hub) Whole() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.trimmed && !h.ended && !h.closed
}

// Busy says whether a turn of the hub's session is running, or its session
// is being made or opened.
func (h *Hub) Busy() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.prompts) > 0 || h.woken || len(h.opening) > 0
}

// Close hangs up on the agent's connection.
func (h *Hub) Close() {
	h.mu.Lock()
	was := h.closed
	h.closed = true
	h.mu.Unlock()
	if !was {
		_ = h.in.Close()
	}
}
