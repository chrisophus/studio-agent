// Package share lets several clients use one agent connection. A Hub is the
// agent's one ACP client; the clients that join it read a numbered log of
// every message to and from the agent, and send through it. A client is a
// function of that log: one that joins later (a reload, a second device)
// reads it from the start and shows what the first one shows, and one that
// comes back reads on from the last number it has.
//
// While no client is joined the hub goes on reading the agent, so a
// permission question waits for a client instead of being refused.
//
// What every client would otherwise do, and so none could be trusted to, the
// hub does: the messages an agent needs first (Begin), the one that follows
// another's answer (a request's _meta.then), and reading what changes
// without a message (Share).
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
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// Hub is one agent connection and the clients that share it.
type Hub struct {
	id   string
	in   io.WriteCloser
	inMu sync.Mutex // one message at a time to the agent, in log order

	mu sync.Mutex
	// log[i] has sequence number i. The lines are in file, one after the
	// other, so that a long session's log does not fill the memory and no
	// part of it is ever given up: a client can always read it from the
	// start. Without a file (it could not be made, or written) a line is
	// kept in its entry.
	log     []entry
	file    *os.File
	end     int64         // where the next line goes in file
	inMem   bool          // no file, or it took no more: lines are kept in memory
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
	// asks are the ids of the agent's requests no client has answered yet,
	// and reqs those of the clients' requests the agent has not answered.
	// asks maps each to the session it is about; a session's go when a turn
	// of it ends, answered or not (a cancelled turn leaves its question).
	asks map[string]string
	reqs map[string]bool
	// turns are the ids of the clients' prompts, of any session, not yet
	// answered, with their session.
	turns map[string]string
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
	// then are the follow-ups the clients asked for, by the id of the
	// request whose answer each waits for.
	then map[string]follow
	// shared is what Share last read, and sharedSeq counts its changes.
	shared    json.RawMessage
	sharedSeq int
	// watchers are told the notices, each on its own channel.
	watchers map[chan Notice]bool
	// onViewers is called, without the lock, when the count of viewers
	// changes.
	onViewers func(int)
}

type entry struct {
	off  int64  // where the line is in the hub's file,
	n    int    // and its length;
	mem  []byte // or the line itself, when it is not in the file
	sent bool   // from a client to the agent
	// dropped: a later entry replaced this one (a command's output so far).
	dropped bool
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

// batch is about how many bytes of the log Next reads at once.
const batch = 1 << 20

// ErrGone says the agent's connection to the hub has ended.
var ErrGone = errors.New("the agent has gone")

// ErrID says a client's request has the id of one still waiting for its
// answer: the clients read every answer, and could not tell whose it is.
var ErrID = errors.New("a request with this id is waiting for its answer: ids must differ between the clients")

// maxKeys is how many message keys a hub remembers.
const maxKeys = 4096

// New makes a hub that writes the clients' messages to in and reads the
// agent's from out, one JSON-RPC message a line, until out ends. Its log is
// a file in dir that has no name, so it goes with the process; with no dir
// the log is kept in memory. onViewers, if not nil, hears each change in the
// count of viewers.
func New(dir string, in io.WriteCloser, out io.Reader, onViewers func(int)) *Hub {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	h := &Hub{id: hex.EncodeToString(b), in: in, changed: make(chan struct{}), prompts: map[string]bool{},
		progress: map[string]int64{}, calls: map[string]chan []byte{}, keys: map[string]bool{},
		opening: map[string]string{}, watchers: map[chan Notice]bool{}, onViewers: onViewers,
		asks: map[string]string{}, turns: map[string]string{}, reqs: map[string]bool{}, then: map[string]follow{}}
	if dir != "" {
		// The file is closed when the hub is no longer used (os.File does
		// it), since a client may still be reading the log of a hub that
		// has ended.
		if f, err := os.CreateTemp(dir, "hub-*.log"); err != nil {
			slog.Warn("the shared log is kept in memory", "err", err)
		} else {
			_ = os.Remove(f.Name())
			h.file = f
		}
	}
	h.inMem = h.file == nil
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
	e := entry{n: len(line), sent: sent}
	if !h.inMem {
		if _, err := h.file.WriteAt(line, h.end); err != nil {
			// What is in the file stays there; the rest is kept in memory.
			slog.Warn("the shared log goes on in memory", "err", err)
			h.inMem = true
		} else {
			e.off = h.end
			h.end += int64(len(line))
		}
	}
	if h.inMem {
		e.mem = line
	}
	h.log = append(h.log, e)
	h.wake()
	return int64(len(h.log)) - 1
}

// drop gives up an entry a later one replaces. The lock is held.
func (h *Hub) drop(seq int64) {
	if seq < 0 || seq >= int64(len(h.log)) {
		return
	}
	e := &h.log[seq]
	if e.mem == nil && !e.dropped && e.off+int64(e.n) == h.end {
		// The last line of the file: the next one is written over it. A
		// command's output so far, once a second, would otherwise fill the
		// file with copies of itself.
		h.end = e.off
	}
	e.dropped, e.mem = true, nil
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
			Steer bool   `json:"steer"`
			Then  string `json:"then"`
			Task  string `json:"task"`
		} `json:"_meta"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func (h *Hub) fromAgent(line []byte) {
	var m message
	_ = json.Unmarshal(line, &m)
	var tell *Notice
	var next *Own
	h.mu.Lock()
	if m.Method == "" {
		if c, ok := h.calls[string(m.ID)]; ok {
			delete(h.calls, string(m.ID))
			h.mu.Unlock()
			c <- line
			return
		}
	}
	if u := m.Params.Update; m.Method == "session/update" && u.Kind == "tool_call_update" {
		// A running command's update holds all its output so far, once a
		// second: only the last one is worth keeping. The one before is
		// given up first, so the new one can take its place in the file.
		if old, ok := h.progress[u.ToolCallID]; ok {
			h.drop(old)
			delete(h.progress, u.ToolCallID)
		}
	}
	seq := h.add(line, false)
	if len(m.ID) > 0 {
		if m.Method != "" {
			h.asks[string(m.ID)] = m.Params.SessionID
		} else {
			delete(h.reqs, string(m.ID))
		}
	}
	switch {
	case m.Method == "session/update":
		u := m.Params.Update
		switch u.Kind {
		case "tool_call_update":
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
		if !m.Params.Running {
			h.forgetAsks(m.Params.SessionID)
		}
		if m.Params.SessionID == h.session {
			h.woken = m.Params.Running
			if !h.woken {
				tell = h.turnEnded(false)
			}
		}
	case m.Method == "" && len(m.ID) > 0:
		if sid, ok := h.turns[string(m.ID)]; ok {
			delete(h.turns, string(m.ID))
			h.forgetAsks(sid)
		}
		if h.prompts[string(m.ID)] {
			delete(h.prompts, string(m.ID))
			tell = h.turnEnded(len(m.Error) > 0)
		}
		if f, ok := h.then[string(m.ID)]; ok {
			delete(h.then, string(m.ID))
			if len(m.Error) == 0 {
				next = f.message(m.Result)
			}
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
	if next != nil {
		// Not from here: this is where the agent is read, and it may not
		// take a message before its own is taken.
		go func() { _ = h.Send(next.Line, next.Key) }()
	}
}

// Own is a message the hub sends the agent itself. It is logged like a
// client's, so every client reads it and its answer.
type Own struct {
	Line []byte
	// Key keeps a client that sends the same message (one from before the
	// hub did) from having it sent twice.
	Key string
}

// OwnRequest makes a request of the hub's own. Its id starts "hub:", which
// no client's does.
func OwnRequest(name, method string, params any) Own {
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "hub:" + name, "method": method, "params": params})
	return Own{Line: line, Key: name}
}

// Begin sends the agent the hub's first messages: what it must be told
// before any client can use it (the greeting, and the opening of the session
// it holds). They are in the log when Begin returns, so a client that joins
// after it reads them before it has caught up, and need not ask whether to
// send them itself. They reach the agent in this order, before any client's.
func (h *Hub) Begin(msgs ...Own) {
	h.inMu.Lock()
	h.mu.Lock()
	for _, o := range msgs {
		var m message
		_ = json.Unmarshal(o.Line, &m)
		if o.Key != "" {
			h.keys[o.Key] = true
			h.keyList = append(h.keyList, o.Key)
		}
		if len(m.ID) > 0 {
			h.reqs[string(m.ID)] = true
		}
		h.sent(m, o.Line)
	}
	h.mu.Unlock()
	go func() {
		defer h.inMu.Unlock()
		for _, o := range msgs {
			if _, err := h.in.Write(append(o.Line, '\n')); err != nil {
				return
			}
		}
	}()
}

// follow is what a client asked the hub to send when its request is
// answered without an error, in the request's _meta.then:
//
//	"prompt", on session/fork: the fork's first prompt, _meta.task
//	"close", on _studio-agent/join: session/close of the fork
//
// The clients that read the answer would each send it otherwise, and with
// none of them there nobody would.
type follow struct {
	then    string
	session string // the request's
	task    string
}

// message is the follow-up to a request that was answered with result, or
// nil when there is none to send.
func (f follow) message(result json.RawMessage) *Own {
	switch f.then {
	case "prompt":
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(result, &r) != nil || r.SessionID == "" || f.task == "" {
			return nil
		}
		o := OwnRequest("task:"+r.SessionID, "session/prompt", map[string]any{
			"sessionId": r.SessionID, "prompt": []map[string]string{{"type": "text", "text": f.task}}})
		return &o
	case "close":
		o := OwnRequest("close:"+f.session, "session/close", map[string]any{"sessionId": f.session})
		return &o
	}
	return nil
}

// Share has the hub tell its clients a value that is theirs to show and is
// no message of the agent's (its sub-agents and jobs): read gives it for the
// hub's session, and is asked every so often while a client is joined and
// the session is open. The clients are told when it has changed, and each
// one once when it has read the log. A nil value tells them nothing.
func (h *Hub) Share(every time.Duration, read func(session string) json.RawMessage) {
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for range t.C {
			h.mu.Lock()
			ended, idle, session := h.ended || h.closed, h.viewers == 0 || len(h.opening) > 0, h.session
			h.mu.Unlock()
			if ended {
				return
			}
			if idle || session == "" {
				continue
			}
			v := read(session)
			h.mu.Lock()
			if v != nil && !bytes.Equal(v, h.shared) {
				h.shared = v
				h.sharedSeq++
				h.wake()
			}
			h.mu.Unlock()
		}
	}()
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

// Send passes a client's message to the agent and logs it. It returns
// ErrGone when the agent has gone.
//
// A client that cannot tell whether its message arrived sends it again with
// the same key, and clients that may both make the same request (the first
// one to an agent, the follow-up to a fork) give it the same key: a message
// whose key was seen is not sent again.
//
// The clients share the agent's one connection, so the ids of their
// requests must differ: a request with the id of one that still waits for
// its answer is refused with ErrID. The agent's own requests (a permission
// question) reach every client; the first answer is passed on and logged,
// and a later one is dropped.
func (h *Hub) Send(line []byte, key string) error {
	var m message
	_ = json.Unmarshal(line, &m)
	h.inMu.Lock()
	defer h.inMu.Unlock()
	h.mu.Lock()
	if key != "" && h.keys[key] {
		h.mu.Unlock()
		return nil
	}
	if id := string(m.ID); len(m.ID) > 0 {
		switch {
		case m.Method == "" && !h.hasAsk(id):
			// An answer to nothing the agent asks: another client answered.
			h.mu.Unlock()
			return nil
		case m.Method == "":
			delete(h.asks, id)
		case h.reqs[id] || h.calls[id] != nil:
			h.mu.Unlock()
			return ErrID
		default:
			h.reqs[id] = true
		}
	}
	if key != "" {
		h.keys[key] = true
		h.keyList = append(h.keyList, key)
		if len(h.keyList) > maxKeys {
			delete(h.keys, h.keyList[0])
			h.keyList = h.keyList[1:]
		}
	}
	// Logged before it is written: the agent's answer must come after it
	// in the log, and inMu keeps the log's order the order of the writes.
	h.sent(m, line)
	h.mu.Unlock()
	if _, err := h.in.Write(append(line, '\n')); err != nil {
		return ErrGone
	}
	return nil
}

// OpenTurns says whether a prompt a client sent has not been answered yet.
func (h *Hub) OpenTurns() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.turns) > 0
}

func (h *Hub) hasAsk(id string) bool {
	_, ok := h.asks[id]
	return ok
}

// forgetAsks drops the open questions of a session whose turn has ended. The
// caller holds h.mu.
func (h *Hub) forgetAsks(sid string) {
	for id, s := range h.asks {
		if s == sid {
			delete(h.asks, id)
		}
	}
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
	if m.Method == "session/prompt" && !m.Params.Meta.Steer && len(m.ID) > 0 {
		h.turns[string(m.ID)] = m.Params.SessionID
	}
	if t := m.Params.Meta.Then; len(m.ID) > 0 && (t == "prompt" && m.Method == "session/fork" || t == "close" && m.Method == "_studio-agent/join") {
		h.then[string(m.ID)] = follow{then: t, session: m.Params.SessionID, task: m.Params.Meta.Task}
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
			err = ErrGone
		}
	}
	h.mu.Lock()
	delete(h.calls, string(key))
	h.mu.Unlock()
	return nil, err
}

// Join adds a viewer who reads the log after entry `after` (-1: from the
// start). It reports false when the hub has ended: the client then needs a
// hub of its own. Leave undoes it.
func (h *Hub) Join(after int64) bool {
	h.mu.Lock()
	if h.ended || h.closed {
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
	// Next is the sequence number to ask for next: past Upto once the
	// reader has all there is.
	Next int64
	// Ended says the agent's output has ended: nothing more will come.
	Ended bool
	// Shared is the value Share last read, nil before the first, and
	// SharedSeq counts its changes.
	Shared    json.RawMessage
	SharedSeq int
}

// Next returns entries from sequence number next on (about batch bytes of
// them at most: State.Next says where to go on), where the log stands, and a
// channel that is closed at the next change. An entry a later one replaced
// is left out.
func (h *Hub) Next(next int64) ([]Entry, State, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if next < 0 {
		next = 0
	}
	n := int64(len(h.log))
	var out []Entry
	for size := 0; next < n && size < batch; next++ {
		e := h.log[next]
		if e.dropped {
			continue
		}
		line := e.mem
		if line == nil {
			// Read with the lock held: drop lets the file's last line be
			// written over.
			line = make([]byte, e.n)
			if _, err := h.file.ReadAt(line, e.off); err != nil {
				slog.Warn("an entry of the shared log could not be read", "seq", next, "err", err)
				continue
			}
		}
		out = append(out, Entry{Seq: next, Sent: e.sent, Line: line})
		size += e.n
	}
	return out, State{Upto: n - 1, Next: next, Ended: h.ended, Shared: h.shared, SharedSeq: h.sharedSeq}, h.changed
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
