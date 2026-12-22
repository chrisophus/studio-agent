package acpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// `studio-agent send` goes through this process, not the session files: the
// receiver's steer queue and busy state are in memory here, and a file could
// not put a message into a turn that is running. A session is addressable by
// the ones it is tied to (its parent, forks and sub-agents), which keeps a
// command in a sandbox from steering sessions that have nothing to do with it.

// deliveredKey marks the context of a prompt whose sender wants to know when
// the message is in: queued for the running turn (true), or the turn it
// started has begun (false). The value is a func(steered bool).
type deliveredKey struct{}

// announceKey marks a prompt that starts a turn the client did not ask for, to
// be shown to it as a woken turn, though it runs on the session the server holds.
type announceKey struct{}

func delivered(ctx context.Context, steered bool) {
	if f, ok := ctx.Value(deliveredKey{}).(func(bool)); ok {
		f(steered)
	}
}

// reply is how a session's last turn ended.
type reply struct {
	text, stop string
	err        error
}

type peerHost struct{ s *server }

// family lists the sessions open here that self may send to: its parent, then
// its forks and sub-agents. The caller does not hold s.mu.
func (s *server) family(self *agent.Session) []agent.Peer {
	me := acp.SessionId(self.Meta.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []agent.Peer
	seen := map[acp.SessionId]bool{me: true}
	add := func(id acp.SessionId, role, task string) {
		if seen[id] || s.sessions[id] == nil {
			return
		}
		seen[id] = true
		rows = append(rows, agent.Peer{Num: len(rows) + 1, ID: string(id), Role: role, Task: task, Busy: s.busy[id]})
	}
	parent := acp.SessionId(self.Meta.Parent)
	if info := s.subOf[me]; info != nil {
		parent = info.parent
	}
	if parent == "" {
		parent = acp.SessionId(self.Meta.ForkedFrom)
	}
	if parent != "" {
		add(parent, "parent", "")
	}
	for _, i := range s.subs[me] {
		i.mu.Lock()
		task := i.task
		i.mu.Unlock()
		role := "sub"
		if strings.HasPrefix(task, "fork: ") {
			role = "fork"
		}
		add(i.id, role, task)
	}
	// Forks made without being listed as sub-agents (the terminal's /fork).
	var rest []string
	for id, o := range s.sessions {
		if o.Meta.ForkedFrom == string(me) || o.Meta.Parent == string(me) {
			rest = append(rest, string(id))
		}
	}
	sort.Strings(rest)
	for _, id := range rest {
		o := s.sessions[acp.SessionId(id)]
		role := "fork"
		if o.Meta.Parent == string(me) {
			role = "sub"
		}
		add(acp.SessionId(id), role, "")
	}
	return rows
}

func (h peerHost) Peers(from *agent.Session) []agent.Peer { return h.s.family(from) }

// resolve finds the session to: a number from the list, an id or an id prefix
// among the open ones, or the full id of a related session that is not open
// here, which is loaded (a session another agent still holds is reported by
// get).
func (s *server) resolve(from *agent.Session, to string) (acp.SessionId, *agent.Session, error) {
	to = strings.TrimSpace(to)
	rows := s.family(from)
	pick := func(id string) (acp.SessionId, *agent.Session, error) {
		s.mu.Lock()
		sess := s.sessions[acp.SessionId(id)]
		s.mu.Unlock()
		if sess == nil {
			return "", nil, fmt.Errorf("session %s is not open any more", id)
		}
		return acp.SessionId(id), sess, nil
	}
	if to == "" {
		return "", nil, errors.New("send needs a session: a number or an id from `studio-agent sessions`")
	}
	if to == from.Meta.ID {
		return "", nil, errors.New("that is this session")
	}
	if n, err := strconv.Atoi(to); err == nil {
		if n < 1 || n > len(rows) {
			return "", nil, fmt.Errorf("no session number %d: `studio-agent sessions` lists %d", n, len(rows))
		}
		return pick(rows[n-1].ID)
	}
	var hits []string
	for _, r := range rows {
		if strings.HasPrefix(r.ID, to) {
			hits = append(hits, r.ID)
		}
	}
	switch len(hits) {
	case 1:
		return pick(hits[0])
	case 0:
	default:
		return "", nil, fmt.Errorf("%q fits %d sessions: %s", to, len(hits), strings.Join(hits, ", "))
	}
	// Not open here. A fork or sub-agent of this session (or its parent) that
	// was closed, or kept by an earlier agent, is started again.
	id := acp.SessionId(to)
	if dir, err := sessionDir(id); err == nil {
		if sum, err := agent.Peek(dir); err == nil {
			m := sum.Meta
			if m.ForkedFrom == from.Meta.ID || m.Parent == from.Meta.ID || to == from.Meta.Parent || to == from.Meta.ForkedFrom {
				sess, err := s.get(id)
				if err != nil {
					return "", nil, fmt.Errorf("session %s is not running here: %v", to, err)
				}
				return id, sess, nil
			}
		}
	}
	return "", nil, fmt.Errorf("no session %q among this session's parent, forks and sub-agents (`studio-agent sessions` lists them)", to)
}

// waitIdle returns when session id has no turn running, or says why it never will.
func (s *server) waitIdle(ctx context.Context, id acp.SessionId, sess *agent.Session) error {
	for {
		s.mu.Lock()
		open, busy := s.sessions[id] == sess, s.busy[id]
		s.mu.Unlock()
		switch {
		case !open:
			return fmt.Errorf("session %s was closed before it answered", id)
		case !busy:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (s *server) lastReply(id acp.SessionId) reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replies[id]
}

// waitsOn records that from is blocked in a `send` to id. It refuses when id
// is itself waiting, directly or through others, on from: neither turn could
// end. The returned function ends the record.
func (s *server) waitsOn(from, id acp.SessionId) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Is from reachable from id through waiting edges?
	seen := map[acp.SessionId]bool{}
	stack := []acp.SessionId{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == from {
			return nil, fmt.Errorf("session %s is waiting for your reply to its own message, so neither of you could go on: finish your turn and your reply goes back to it, or send with -nowait", id)
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		for next := range s.sendWaits[cur] {
			stack = append(stack, next)
		}
	}
	if s.sendWaits[from] == nil {
		s.sendWaits[from] = map[acp.SessionId]int{}
	}
	s.sendWaits[from][id]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		m := s.sendWaits[from]
		if m[id]--; m[id] <= 0 {
			delete(m, id)
		}
		if len(m) == 0 {
			delete(s.sendWaits, from)
		}
	}, nil
}

func (h peerHost) Send(ctx context.Context, from *agent.Session, to, text string, wait bool) (agent.SendResult, error) {
	s := h.s
	id, sess, err := s.resolve(from, to)
	if err != nil {
		return agent.SendResult{}, err
	}
	fromID := acp.SessionId(from.Meta.ID)
	s.mu.Lock()
	idle := !s.busy[id]
	s.mu.Unlock()
	if idle && !s.wakeAllowed(id) {
		return agent.SendResult{}, fmt.Errorf("session %s ended its last prompt at its spend limit, so it was not started", id)
	}
	if wait {
		end, err := s.waitsOn(fromID, id)
		if err != nil {
			return agent.SendResult{}, err
		}
		defer end()
	}
	msg := fmt.Sprintf("[from session %s] %s\n\n%s", from.Meta.ID, strings.TrimSpace(text), agent.SenderNote(from.Meta.ID, wait))
	in := make(chan bool, 1)
	pctx := context.WithValue(context.WithValue(ctx, announceKey{}, true), deliveredKey{}, func(steered bool) {
		select {
		case in <- steered:
		default:
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := s.Prompt(pctx, acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(msg)}, Meta: meta(map[string]any{"steer": true})})
		done <- err
	}()
	var steered bool
	select {
	case steered = <-in:
	case err := <-done:
		// A steer is answered at once, so both are ready: delivery comes first.
		select {
		case steered = <-in:
			done <- err
		default:
			// Failed before it was delivered.
			if err == nil {
				err = errors.New("the message was not delivered")
			}
			return agent.SendResult{}, err
		}
	case <-ctx.Done():
		return agent.SendResult{}, ctx.Err()
	}
	res := agent.SendResult{Steered: steered}
	if !wait {
		go s.relayReply(from, id, sess, steered, done)
		return res, nil
	}
	if err := s.awaitTurn(ctx, id, sess, steered, done); err != nil {
		return res, err
	}
	r := s.lastReply(id)
	res.Reply, res.Stop = r.text, r.stop
	return res, r.err
}

// awaitTurn returns when the turn that took the message has ended. A steer
// returns at once and its turn goes on, so it waits for the session to be idle.
func (s *server) awaitTurn(ctx context.Context, id acp.SessionId, sess *agent.Session, steered bool, done <-chan error) error {
	if steered {
		<-done
		return s.waitIdle(ctx, id, sess)
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// relayReply gives the sender, as a message, what the receiver answered. The
// sender did not wait, so it hears of it like a job's end.
func (s *server) relayReply(from *agent.Session, id acp.SessionId, sess *agent.Session, steered bool, done <-chan error) {
	err := s.awaitTurn(s.ctx, id, sess, steered, done)
	r := s.lastReply(id)
	var text string
	switch {
	case err != nil:
		text = fmt.Sprintf("[from session %s] it could not answer your message: %v", id, err)
	case r.stop != "" && r.stop != llm.StopEnd:
		text = fmt.Sprintf("[from session %s] its turn ended without finishing (%s). What it said last:\n\n%s", id, r.stop, strings.TrimSpace(r.text))
	default:
		text = fmt.Sprintf("[from session %s, answering your message]\n\n%s", id, strings.TrimSpace(r.text))
	}
	if err := s.tell(acp.SessionId(from.Meta.ID), from, text); err != nil {
		slog.Warn("a reply to a message from a session could not be delivered", "session", from.Meta.ID, "err", err)
	}
}

// tell puts a message to sess: queued for its running turn, or a turn of its
// own when it is idle (shown to the client as a woken turn).
func (s *server) tell(id acp.SessionId, sess *agent.Session, text string) error {
	for {
		s.mu.Lock()
		open := s.sessions[id] == sess
		s.mu.Unlock()
		if !open {
			return errors.New("the session was closed")
		}
		if sess.Steer(text, nil) {
			return nil
		}
		if !s.wakeAllowed(id) {
			return errors.New("the session ended its last prompt at its spend limit")
		}
		_, err := s.Prompt(context.WithValue(s.ctx, wakeKey{}, sess), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
		if !errors.Is(err, errWakeBusy) {
			return err
		}
		select {
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
