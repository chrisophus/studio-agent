package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// A hub is one agent and the pages that talk to it. It outlives the pages:
// while none is connected it goes on reading the agent, so a permission
// question waits for a page instead of being refused, and a page that comes
// back gets what it missed instead of the whole conversation again.
//
// The hub keeps a log of every message in both directions. A page is a
// function of that log: one that connects later (a reload, a second device)
// reads it from the start and shows what the first one shows.
type hub struct {
	id   string
	p    *agentProc
	inMu sync.Mutex // one message at a time to the agent, in log order

	mu sync.Mutex
	// log[i] has sequence number first+i. An entry with no line was
	// replaced by a later one (a command's output so far).
	log     []entry
	first   int64
	size    int
	trimmed bool          // the start of the log was dropped: no page can read it from the start
	changed chan struct{} // closed, and made anew, at each change
	viewers int
	alone   time.Time // when the last page left
	ended   bool      // the agent's output ended
	stderr  string
	closed  bool // its input was closed by the hub

	// What the hub reads out of the messages, to know whom to notify of
	// what and when it may let the agent go.
	session  string           // the session the pages opened or made
	title    string           // its first message, for a notification
	prompts  map[string]bool  // ids of prompts not yet answered
	woken    bool             // a turn the agent started itself is running
	progress map[string]int64 // tool call id -> its last output-so-far update
	reply    []byte           // the start of the reply being written
	notify   func(n notice)   // called without the lock held
	// calls are the requests a page made for itself alone (see call):
	// their answers go back to it and stay out of the log.
	calls   map[string]chan []byte
	callSeq int
	// keys are the keys of the messages pages sent (see send), oldest
	// first, so that one posted twice goes to the agent once.
	keys    map[string]bool
	keyList []string
	// opening are the ids of the session/new and session/load requests not
	// yet answered: the hub's session is being made or opened.
	opening map[string]string
}

type entry struct {
	line []byte
	sent bool // from a page to the agent
}

// notice is something to tell a person who is not looking.
type notice struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

// maxLog bounds a hub's log. Past it the oldest entries go; a page that
// needs them opens the session afresh.
var maxLog = 32 << 20

func newHub(id, session string, p *agentProc, notify func(notice)) *hub {
	h := &hub{id: id, p: p, session: session, changed: make(chan struct{}), prompts: map[string]bool{},
		progress: map[string]int64{}, calls: map[string]chan []byte{}, keys: map[string]bool{}, opening: map[string]string{}, notify: notify, alone: time.Now()}
	go h.read()
	return h
}

// read takes the agent's messages into the log until its output ends.
func (h *hub) read() {
	rd := bufio.NewReader(h.p.out)
	for {
		line, err := rd.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			h.fromAgent(line)
		}
		if err != nil {
			break
		}
	}
	// Its input is closed so that wait returns, but a kept agent may close
	// its output (another client took it over) and go on running: wait only
	// briefly then.
	_ = h.p.in.Close()
	done := make(chan string, 1)
	go func() { done <- h.p.wait() }()
	var stderr string
	select {
	case stderr = <-done:
	case <-time.After(2 * time.Second):
	}
	h.mu.Lock()
	h.ended, h.stderr = true, stderr
	h.wake()
	h.mu.Unlock()
}

// wake tells the waiting streams of a change. The lock is held.
func (h *hub) wake() {
	close(h.changed)
	h.changed = make(chan struct{})
}

// add appends a message to the log. The lock is held.
func (h *hub) add(line []byte, sent bool) int64 {
	h.log = append(h.log, entry{line, sent})
	h.size += len(line)
	for h.size > maxLog && len(h.log) > 1 {
		h.size -= len(h.log[0].line)
		h.log = h.log[1:]
		h.first++
		h.trimmed = true
	}
	h.wake()
	return h.first + int64(len(h.log)) - 1
}

// drop empties an entry a later one replaces. The lock is held.
func (h *hub) drop(seq int64) {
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

func (h *hub) fromAgent(line []byte) {
	var m message
	_ = json.Unmarshal(line, &m)
	var tell *notice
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
		tell = h.notice("Needs your answer", strings.TrimPrefix(m.Params.ToolCall.Title, "Allow: "), "ask")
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
				// The session did not open: a page that asks for it next
				// gets an agent of its own, not this log and its error.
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
	if h.viewers > 0 {
		tell = nil // someone is looking
	}
	h.mu.Unlock()
	if tell != nil && h.notify != nil {
		h.notify(*tell)
	}
}

// turnEnded is the notice of a turn's end. The lock is held.
func (h *hub) turnEnded(failed bool) *notice {
	body := strings.TrimSpace(string(h.reply))
	h.reply = h.reply[:0]
	if failed {
		return h.notice("The turn failed", body, "turn")
	}
	return h.notice("The turn ended", body, "turn")
}

// notice names the session in the title. The lock is held.
func (h *hub) notice(what, body, kind string) *notice {
	title := what
	if h.title != "" {
		title += ": " + h.title
	}
	if r := []rune(body); len(r) > 240 {
		body = string(r[:240]) + "…"
	}
	return &notice{Title: title, Body: body, URL: "/#" + h.session, Tag: kind + "-" + h.session}
}

// send passes a page's message to the agent and logs it. It reports false
// when the agent has gone.
//
// A page that cannot tell whether its message arrived posts it again with
// the same key, and pages that may both make the same request (the first
// one to an agent, the follow-up to a fork) give it the same key: a message
// whose key was seen is not sent again.
func (h *hub) send(line []byte, key string) bool {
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
	_, err := h.p.in.Write(append(line, '\n'))
	return err == nil
}

// sent logs a page's message and notes what the hub needs of it. The caller
// holds h.mu.
func (h *hub) sent(m message, line []byte) {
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

// call sends the agent a request for one page alone and waits for the
// answer, which it returns as the agent wrote it. Neither is logged: this is
// for what a page asks to draw something of its own (the list of sessions,
// the jobs), which another page reading the log has no use for.
func (h *hub) call(ctx context.Context, method string, params json.RawMessage) ([]byte, error) {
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
		_, err = h.p.in.Write(append(line, '\n'))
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

// busy says whether a turn of the hub's session is running. The lock is held.
func (h *hub) busy() bool { return len(h.prompts) > 0 || h.woken }

// How long a hub no page is connected to keeps its agent: while a turn runs,
// and a while after, so that coming back is cheap; never longer than maxAlone.
var (
	idleAlone = 10 * time.Minute
	maxAlone  = 24 * time.Hour
	// openingAlone is how long a hub whose session is still being made or
	// opened is kept for the page that asked to come back.
	openingAlone = time.Minute
)

// maxKeys is how many message keys a hub remembers.
const maxKeys = 4096

// done says whether the hub should be let go. The lock is held.
func (h *hub) done(now time.Time) bool {
	if h.viewers > 0 {
		return false
	}
	alone := now.Sub(h.alone)
	switch {
	case h.ended:
		return true
	case h.session == "":
		// No session: nothing to come back to, unless one is on its way.
		return len(h.opening) == 0 || alone >= openingAlone
	case alone >= maxAlone:
		return true
	case !h.busy() && alone >= idleAlone:
		return true
	}
	return false
}

// close hangs up on the agent: one asked to keep running goes on without a
// client, any other ends.
func (h *hub) close() {
	h.mu.Lock()
	was := h.closed
	h.closed = true
	h.mu.Unlock()
	if was {
		return
	}
	// Not under inMu: a write to an agent that stopped reading holds it,
	// and closing the pipe is what ends that write.
	_ = h.p.in.Close()
	go h.p.wait()
}
