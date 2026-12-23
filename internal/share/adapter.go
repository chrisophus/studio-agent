package share

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
)

// Adapt lets a client that speaks plain ACP (the terminal app) use an agent
// together with others: on clientIn and clientOut it is an ACP agent, and
// on hubIn and hubOut, which are one connection to a hub, it is a sharing
// client (see Serve for the protocol).
//
//   - What the client sends goes to the hub in {"send": ...}. The ids of its
//     requests get a prefix of this adapter's, since the clients read every
//     answer, and are given back without it: only answers to its own
//     requests reach the client.
//   - The agent's notifications and requests reach the client as they come
//     in the log. A permission question another client answers first is
//     taken back with _studio-agent/answered.
//   - Another client's prompt reaches the client as a user message, and
//     its turn as a woken turn of the agent, as a turn the agent starts
//     itself does (_studio-agent/woken_turn).
//   - The log holds the history of the session already: a client that
//     loads a session some client has opened (or made) is given that
//     history from the log, and its session/load is answered with the
//     answer to the opener's. Nothing is replayed by the agent, which would
//     show the history twice to the clients already there. A session
//     nobody has opened is loaded through the agent.
//   - _studio-agent/detach is answered here: the agent is kept anyway. pid
//     and socket are what it says.
//
// When the client's input ends the adapter says bye, unless the client has
// asked for the agent to be kept: the agent ends if nobody else is joined
// and no prompt of a client is unanswered. The client is told with _studio-agent/left what became
// of it. Adapt returns when the hub's connection has ended.
func Adapt(ctx context.Context, clientIn io.Reader, clientOut io.Writer, hubIn io.WriteCloser, hubOut io.Reader, pid int, socket string) error {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	a := &adapter{
		prefix: "tui" + hex.EncodeToString(b) + ":",
		pid:    pid, socket: socket,
		client: &lineWriter{w: clientOut},
		hub:    &lineWriter{w: hubIn}, hubIn: hubIn,
		opened: map[string]json.RawMessage{}, opening: map[string]string{},
		asks: map[string]*ask{}, prompts: map[string]string{}, woken: map[string]bool{},
		mine: map[string]json.RawMessage{}, turns: map[string]string{}, cfgReqs: map[string]string{},
		cfg: map[string]json.RawMessage{},
	}
	return a.run(ctx, clientIn, hubOut)
}

// ask is a request of the agent's the client may be asked.
type ask struct {
	line      []byte
	sessionID string
	toolCall  string
	shown     bool // the client has it
}

type adapter struct {
	prefix      string
	pid         int
	socket      string
	client, hub *lineWriter
	hubIn       io.Closer

	mu sync.Mutex
	// live: the client has opened a session, so what comes is for it;
	// before that the log is only read, to be told to it at its session/load.
	live bool
	kept bool // the client asked for the agent to be kept
	// hist is what a session/load is given: the session's updates in the
	// log order, with other clients' prompts as user messages. It is kept
	// until the client opens a session.
	hist [][]byte
	// opened are the results of the session/new and session/load answers in
	// the log, by session; opening the ids of such requests not yet answered
	// (id -> "method session").
	opened  map[string]json.RawMessage
	opening map[string]string
	asks    map[string]*ask   // the agent's open requests, by id
	prompts map[string]string // other clients' prompts not answered: id -> session
	woken   map[string]bool   // sessions a turn of the agent's own runs in
	// mine are the answers (their results) this client sent to the agent's
	// requests, by id as in the log.
	mine map[string]json.RawMessage
	// turns are the ids (as in the log) of this client's own prompts, with
	// their session; cfgReqs those of its set_config_option calls.
	turns   map[string]string
	cfgReqs map[string]string
	// cfg is the latest configOptions seen for each session.
	cfg  map[string]json.RawMessage
	left *Left
}

type rpc struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		SessionID string            `json:"sessionId"`
		RequestID json.RawMessage   `json:"requestId"`
		Running   bool              `json:"running"`
		Prompt    []json.RawMessage `json:"prompt"`
		ToolCall  struct {
			ID string `json:"toolCallId"`
		} `json:"toolCall"`
		Meta struct {
			Steer bool `json:"steer"`
		} `json:"_meta"`
		Update struct {
			Kind          string          `json:"sessionUpdate"`
			ConfigOptions json.RawMessage `json:"configOptions"`
		} `json:"update"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func (a *adapter) run(ctx context.Context, clientIn io.Reader, hubOut io.Reader) error {
	rd := bufio.NewReaderSize(hubOut, 64<<10)
	if err := a.hub.write(Hello{Hub: "", After: -1}); err != nil {
		return err
	}
	// The hub's first line comes before the log. The entries are told apart
	// by whether the client has opened a session, not by their number.
	for {
		line, err := readLine(rd, maxLine)
		if err != nil {
			return err
		}
		var l hubLine
		if json.Unmarshal(line, &l) != nil {
			continue
		}
		if l.Hello != nil {
			break
		}
		if l.Gone || l.Closed {
			return errors.New("the agent's hub is gone")
		}
	}

	go func() {
		a.fromClient(clientIn)
		a.mu.Lock()
		kept := a.kept
		a.mu.Unlock()
		if !kept {
			_ = a.hub.write(map[string]any{"bye": true})
		}
		// The hub reads the end of the client's input as its leaving, and
		// answers a bye with what became of the agent.
		_ = a.hubIn.Close()
	}()

	for {
		line, err := readLine(rd, maxLine)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		var l hubLine
		if json.Unmarshal(line, &l) != nil {
			continue
		}
		switch {
		case l.Seq != nil:
			a.entry(l.Msg, l.Sent)
		case l.Refused != nil:
			a.refused(l.Refused, l.Error)
		case l.Left != nil:
			a.mu.Lock()
			a.left = l.Left
			a.mu.Unlock()
			a.tellLeft()
		case l.Gone, l.Closed:
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		default:
		}
	}
}

// hubLine is a line of the hub's, as far as the adapter reads it.
type hubLine struct {
	Hello *struct {
		Hub string `json:"hub"`
	} `json:"hello"`
	Seq     *int64          `json:"seq"`
	Sent    bool            `json:"sent"`
	Msg     json.RawMessage `json:"msg"`
	Refused json.RawMessage `json:"refused"`
	Error   string          `json:"error"`
	Left    *Left           `json:"left"`
	Gone    bool            `json:"gone"`
	Closed  bool            `json:"closed"`
}

// own says whether an id is of a request of this adapter's, and the
// client's id when it is.
func (a *adapter) own(id json.RawMessage) (json.RawMessage, bool) {
	var s string
	if json.Unmarshal(id, &s) != nil || !strings.HasPrefix(s, a.prefix) {
		return nil, false
	}
	return json.RawMessage(strings.TrimPrefix(s, a.prefix)), true
}

// prefixed is the id a request of the client's goes to the hub under.
func (a *adapter) prefixed(id json.RawMessage) json.RawMessage {
	b, _ := json.Marshal(a.prefix + string(id))
	return b
}

func (a *adapter) refused(id json.RawMessage, text string) {
	orig, ok := a.own(id)
	if !ok {
		return
	}
	e, _ := json.Marshal(map[string]any{"code": -32600, "message": text})
	_ = a.client.write(map[string]any{"jsonrpc": "2.0", "id": orig, "error": json.RawMessage(e)})
}

// fromClient reads the client's lines until its input ends.
func (a *adapter) fromClient(in io.Reader) {
	rd := bufio.NewReaderSize(in, 64<<10)
	for {
		line, err := readLine(rd, maxLine)
		if err != nil {
			return
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var m rpc
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		switch {
		case m.Method == "" && len(m.ID) > 0:
			// The client's answer to a question of the agent's.
			a.mu.Lock()
			a.mine[string(m.ID)] = m.Result
			a.mu.Unlock()
			_ = a.hub.write(map[string]any{"send": json.RawMessage(line)})
		case m.Method == "$/cancel_request" && len(m.ID) == 0 && len(m.Params.RequestID) > 0:
			// It names a request of the client's, which went to the agent under a prefixed id.
			a.cancel(line, m)
		case m.Method == "" || len(m.ID) == 0:
			_ = a.hub.write(map[string]any{"send": json.RawMessage(line)})
		case m.Method == "_studio-agent/detach":
			a.mu.Lock()
			a.kept = true
			a.mu.Unlock()
			a.answer(m.ID, map[string]any{"pid": a.pid, "socket": a.socket})
		case m.Method == "session/load" && a.join(m):
		default:
			a.forward(line, m)
		}
	}
}

// cancel passes the client's $/cancel_request on with params.requestId under
// the prefixed id the request went out with.
func (a *adapter) cancel(line []byte, m rpc) {
	var raw map[string]json.RawMessage
	var params map[string]json.RawMessage
	if json.Unmarshal(line, &raw) != nil || json.Unmarshal(raw["params"], &params) != nil {
		_ = a.hub.write(map[string]any{"send": json.RawMessage(line)})
		return
	}
	params["requestId"] = a.prefixed(m.Params.RequestID)
	raw["params"], _ = json.Marshal(params)
	out, _ := json.Marshal(raw)
	_ = a.hub.write(map[string]any{"send": json.RawMessage(out)})
}

// forward sends one of the client's requests to the agent. The load or
// making of a session is the client opening one.
func (a *adapter) forward(line []byte, m rpc) {
	if m.Method == "session/new" || m.Method == "session/load" {
		a.mu.Lock()
		a.live, a.hist = true, nil
		a.mu.Unlock()
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(line, &raw) != nil {
		return
	}
	raw["id"] = a.prefixed(m.ID)
	switch m.Method {
	case "session/prompt":
		if !m.Params.Meta.Steer {
			a.mu.Lock()
			a.turns[string(raw["id"])] = m.Params.SessionID
			a.mu.Unlock()
		}
	case "session/set_config_option":
		a.mu.Lock()
		a.cfgReqs[string(raw["id"])] = m.Params.SessionID
		a.mu.Unlock()
	}
	out, _ := json.Marshal(raw)
	_ = a.hub.write(map[string]any{"send": json.RawMessage(out)})
}

// answer answers one of the client's requests.
func (a *adapter) answer(id json.RawMessage, result any) {
	r, _ := json.Marshal(result)
	_ = a.client.write(map[string]any{"jsonrpc": "2.0", "id": id, "result": json.RawMessage(r)})
}

// join answers a session/load of a session the log shows open, from the
// log; it reports false for any other, which the agent loads.
func (a *adapter) join(m rpc) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	result, ok := a.opened[m.Params.SessionID]
	if !ok || a.live {
		return false
	}
	a.live = true
	// The history, the questions still open, and the turn that runs: what
	// the client would have been told had it been there. Before the answer,
	// as the agent replays the conversation before it.
	for _, l := range a.hist {
		_ = a.client.writeRaw(l)
	}
	a.hist = nil
	for sid := range a.woken {
		if a.woken[sid] {
			a.wokenTurn(sid, true)
		}
	}
	for _, sid := range a.promptSessions() {
		a.wokenTurn(sid, true)
	}
	for _, q := range a.askList() {
		a.showAsk(q)
	}
	_ = a.client.write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": a.withConfig(m.Params.SessionID, result)})
	return true
}

// withConfig puts the latest configOptions seen for the session into the
// result of its opening. The lock is held.
func (a *adapter) withConfig(sid string, result json.RawMessage) json.RawMessage {
	cfg, ok := a.cfg[sid]
	if !ok {
		return result
	}
	var r map[string]json.RawMessage
	if json.Unmarshal(result, &r) != nil || r == nil {
		return result
	}
	r["configOptions"] = cfg
	out, err := json.Marshal(r)
	if err != nil {
		return result
	}
	return out
}

// forgetAsks drops the open questions of a session whose turn has ended: one
// open when its turn was cancelled is never answered. The lock is held.
func (a *adapter) forgetAsks(sid string) {
	for id, q := range a.asks {
		if q.sessionID == sid {
			delete(a.asks, id)
		}
	}
}

// promptSessions are the sessions other clients' unanswered prompts are
// for, without repeats. The lock is held.
func (a *adapter) promptSessions() []string {
	var out []string
	seen := map[string]bool{}
	for _, sid := range a.prompts {
		if !seen[sid] && !a.woken[sid] {
			seen[sid] = true
			out = append(out, sid)
		}
	}
	return out
}

func (a *adapter) askList() []*ask {
	var out []*ask
	for _, q := range a.asks {
		out = append(out, q)
	}
	return out
}

func (a *adapter) showAsk(q *ask) {
	if q.shown {
		return
	}
	q.shown = true
	_ = a.client.writeRaw(q.line)
}

func (a *adapter) wokenTurn(sid string, running bool) {
	_ = a.client.write(map[string]any{"jsonrpc": "2.0", "method": "_studio-agent/woken_turn",
		"params": map[string]any{"sessionId": sid, "running": running}})
}

// tellLeft tells the client what became of the agent.
func (a *adapter) tellLeft() {
	a.mu.Lock()
	l := a.left
	a.mu.Unlock()
	if l == nil {
		return
	}
	_ = a.client.write(map[string]any{"jsonrpc": "2.0", "method": "_studio-agent/left",
		"params": map[string]any{"stopped": l.Stopped, "viewers": l.Viewers, "running": l.Running, "pid": a.pid}})
}

// writeRaw writes one line that is already JSON.
func (l *lineWriter) writeRaw(line []byte) error {
	return l.write(json.RawMessage(line))
}

// entry takes one message of the log.
func (a *adapter) entry(line []byte, sent bool) {
	var m rpc
	if json.Unmarshal(line, &m) != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if sent {
		a.sentEntry(line, m)
		return
	}
	switch {
	case m.Method != "" && len(m.ID) > 0:
		// A question of the agent's.
		if m.Method != "session/request_permission" {
			// Nothing else of this kind is asked of the terminal app.
			return
		}
		q := &ask{line: append([]byte(nil), line...), sessionID: m.Params.SessionID, toolCall: m.Params.ToolCall.ID}
		a.asks[string(m.ID)] = q
		if a.live {
			a.showAsk(q)
		}
	case m.Method != "":
		switch m.Method {
		case "session/update":
			if m.Params.Update.Kind == "config_option_update" && len(m.Params.Update.ConfigOptions) > 0 {
				a.cfg[m.Params.SessionID] = append(json.RawMessage(nil), m.Params.Update.ConfigOptions...)
			}
			if !a.live {
				a.hist = append(a.hist, append([]byte(nil), line...))
				return
			}
		case "_studio-agent/woken_turn":
			a.woken[m.Params.SessionID] = m.Params.Running
			if !m.Params.Running {
				a.forgetAsks(m.Params.SessionID)
			}
			if !a.live {
				return
			}
		default:
			if !a.live && m.Method != detachedNotice {
				return
			}
		}
		_ = a.client.writeRaw(line)
	case len(m.ID) > 0:
		a.answered(line, m)
	}
}

// detachedNotice is the agent's notice to a client another one has taken
// the agent from.
const detachedNotice = "_studio-agent/detached"

// answered takes an answer of the agent's.
func (a *adapter) answered(line []byte, m rpc) {
	if orig, ok := a.own(m.ID); ok {
		// To the client's request. A session it made or loaded is noted: the
		// log holds that too.
		a.noteOpen(string(m.ID), m)
		a.ownAnswer(string(m.ID), m)
		var raw map[string]json.RawMessage
		if json.Unmarshal(line, &raw) != nil {
			return
		}
		raw["id"] = orig
		out, _ := json.Marshal(raw)
		_ = a.client.writeRaw(out)
		return
	}
	a.noteOpen(string(m.ID), m)
	if sid, ok := a.prompts[string(m.ID)]; ok {
		// The end of another client's turn.
		delete(a.prompts, string(m.ID))
		a.forgetAsks(sid)
		if a.live && !a.woken[sid] {
			a.wokenTurn(sid, false)
		}
	}
}

// ownAnswer notes what an answer to one of the client's own requests ends or
// tells: its turn, or the options after a set_config_option.
func (a *adapter) ownAnswer(id string, m rpc) {
	if sid, ok := a.turns[id]; ok {
		delete(a.turns, id)
		a.forgetAsks(sid)
	}
	if sid, ok := a.cfgReqs[id]; ok {
		delete(a.cfgReqs, id)
		var r struct {
			ConfigOptions json.RawMessage `json:"configOptions"`
		}
		if json.Unmarshal(m.Result, &r) == nil && len(r.ConfigOptions) > 0 {
			if sid != "" {
				a.cfg[sid] = append(json.RawMessage(nil), r.ConfigOptions...)
			}
		}
	}
}

// noteOpen notes an answer to the making or loading of a session.
func (a *adapter) noteOpen(id string, m rpc) {
	what, ok := a.opening[id]
	if !ok {
		return
	}
	delete(a.opening, id)
	method, sid, _ := strings.Cut(what, " ")
	if len(m.Error) > 0 {
		return
	}
	if method == "session/new" {
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(m.Result, &r) != nil || r.SessionID == "" {
			return
		}
		sid = r.SessionID
	}
	a.opened[sid] = m.Result
}

// sentEntry takes a message a client sent.
func (a *adapter) sentEntry(line []byte, m rpc) {
	switch {
	case m.Method == "" && len(m.ID) > 0:
		// An answer to a question of the agent's. The agent used the first.
		q, open := a.asks[string(m.ID)]
		delete(a.asks, string(m.ID))
		if sent, ok := a.mine[string(m.ID)]; ok {
			delete(a.mine, string(m.ID))
			if sameJSON(sent, m.Result) || !open {
				return
			}
			// Another client's answer was logged first and used: the one
			// this client sent was dropped.
			_ = a.client.write(map[string]any{"jsonrpc": "2.0", "method": "_studio-agent/answered",
				"params": map[string]any{"sessionId": q.sessionID, "toolCallId": q.toolCall}})
			return
		}
		if open && q.shown {
			_ = a.client.write(map[string]any{"jsonrpc": "2.0", "method": "_studio-agent/answered",
				"params": map[string]any{"sessionId": q.sessionID, "toolCallId": q.toolCall}})
		}
	case m.Method != "" && len(m.ID) > 0:
		if _, ok := a.own(m.ID); ok {
			return
		}
		switch m.Method {
		case "session/new", "session/load":
			a.opening[string(m.ID)] = m.Method + " " + m.Params.SessionID
		case "session/prompt":
			a.prompted(m)
		}
	}
}

// prompted shows another client's prompt: its text as the user's message,
// and, unless it steers a turn that runs, a turn.
func (a *adapter) prompted(m rpc) {
	sid := m.Params.SessionID
	for _, block := range m.Params.Prompt {
		u, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]any{"sessionId": sid, "update": map[string]any{"sessionUpdate": "user_message_chunk", "content": block}}})
		if a.live {
			_ = a.client.writeRaw(u)
		} else {
			a.hist = append(a.hist, u)
		}
	}
	if m.Params.Meta.Steer {
		return
	}
	a.prompts[string(m.ID)] = sid
	if a.live && !a.woken[sid] {
		a.wokenTurn(sid, true)
	}
}

// sameJSON says whether two JSON values are equal.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(x, y)
}
