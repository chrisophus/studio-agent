package acpserver

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/share"
)

// startedAt is when this agent process began serving.
var startedAt = time.Now()

// DetachMethod is the extension request a client sends before it leaves to
// keep the agent running: when the connection then ends, the turns, forks
// and jobs go on, and the agent exits once nothing has run for detachIdle,
// or detachMax after its client left. Its params are {} and its reply
// {"pid": n, "socket": path}. From then on the agent listens on that Unix
// socket, and a client that connects there takes the agent over (attach).
const DetachMethod = "_studio-agent/detach"

// DetachedMethod is the extension notification a client gets when another
// client has attached to its agent. Nothing more is sent to it, and its
// connection is closed. Params: {"reason": "attached elsewhere"}.
const DetachedMethod = "_studio-agent/detached"

var (
	// detachIdle is how long a kept agent with nothing running waits before
	// it exits.
	detachIdle = 10 * time.Minute
	// detachEmpty is how long a kept agent that holds no session waits: it
	// has nothing to come back to, only a session that may be on its way.
	detachEmpty = time.Minute
	// detachMax is how long a kept agent lives without a client at all.
	detachMax = 24 * time.Hour
	// detachPoll is how often a kept agent looks whether anything runs.
	detachPoll = time.Second
	// detachNotifyWait is how long a takeover waits for the old client to take
	// its detached notice before it closes the connection anyway.
	detachNotifyWait = time.Second
)

// OnDetach is called once, when the agent is first to outlive the client
// that started it: that client asks it to keep running (before the reply is
// sent), or another client takes it over. The studio-agent command sets it to make the
// process survive its client: a broken stdout or stderr must not kill it,
// and stderr goes to a file. In tests it does nothing.
var OnDetach = func() {}

// link is one client's connection. One link at a time is the server's
// client (server.cur).
type link struct {
	conn *acp.AgentSideConnection
	// kept is closed when this client asked the agent to keep running
	// (keep guards it).
	kept chan struct{}
	keep sync.Once
	// dropped is closed when another client took the agent over; what this
	// client sends after that is not read.
	dropped chan struct{}
	drop    sync.Once
	// out is closed when the link is dropped, so the client sees the end.
	out io.Closer
	// hub is set when the link's client is a hub that several clients
	// share (share.go); nil for a client of its own.
	hub *share.Hub
}

// newLink serves one client on in and out. ctx ends the wait for replies
// owed to it at end of its input.
func (s *server) newLink(ctx context.Context, in io.Reader, out io.Writer) *link {
	l := &link{kept: make(chan struct{}), dropped: make(chan struct{})}
	if c, ok := out.(io.Closer); ok {
		l.out = c
	}
	// On end of input the replies to requests already read are still written.
	p := newPending()
	ready := make(chan struct{})
	l.conn = acp.NewAgentSideConnection(s, answerWriter{out, p}, &drainReader{r: bufio.NewReader(droppedReader{in, l.dropped}), p: p, done: ctx.Done(), kept: l.kept, ready: ready})
	close(ready)
	return l
}

// isKept says whether the link's client asked the agent to keep running.
func (l *link) isKept() bool {
	select {
	case <-l.kept:
		return true
	default:
		return false
	}
}

// end stops reading the link and closes its output, so its client sees the
// end: a socket client's bridge then exits.
func (l *link) end() {
	l.drop.Do(func() {
		close(l.dropped)
		if l.out != nil {
			_ = l.out.Close()
		}
	})
}

// droppedReader reads a link's input until the link is dropped.
type droppedReader struct {
	r       io.Reader
	dropped <-chan struct{}
}

func (d droppedReader) Read(b []byte) (int, error) {
	select {
	case <-d.dropped:
		return 0, io.EOF
	default:
	}
	n, err := d.r.Read(b)
	select {
	case <-d.dropped:
		return 0, io.EOF
	default:
	}
	return n, err
}

// current is the client's link, or nil while a kept agent has no client.
func (s *server) current() *link {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	return s.cur
}

// client is the connection to report to, or nil while a kept agent has no
// client: updates are then dropped (the session's files keep the
// conversation) and permission questions are refused.
func (s *server) client() *acp.AgentSideConnection {
	if l := s.current(); l != nil {
		return l.conn
	}
	return nil
}

// update sends a session update to the client, if there is one.
func (s *server) update(ctx context.Context, n acp.SessionNotification) error {
	c := s.client()
	if c == nil {
		return nil
	}
	return c.SessionUpdate(ctx, n)
}

// notify sends an extension notification to the client, if there is one.
func (s *server) notify(method string, params any) {
	if c := s.client(); c != nil {
		_ = c.NotifyExtension(s.ctx, method, params)
	}
}

// leftKept says whether l has ended and is no longer the one to ask: its
// client asked the agent to keep running, or another client took over.
func (s *server) leftKept(l *link) bool {
	select {
	case <-l.conn.Done():
	default:
		return false
	}
	s.cmu.Lock()
	defer s.cmu.Unlock()
	return l.isKept() || s.cur != l
}

// detach marks the current client as leaving the agent running: the end of
// its connection no longer stops the agent. The first detach starts the
// socket a later client attaches on.
func (s *server) detach() (any, error) {
	s.keptAsked.Store(true)
	if l := s.current(); l != nil {
		l.keep.Do(func() { close(l.kept) })
	}
	s.outlive.Do(func() {
		OnDetach()
		slog.Info("the agent keeps running when its client leaves")
	})
	s.listening()
	s.cmu.Lock()
	sock := s.socket
	s.cmu.Unlock()
	return map[string]any{"pid": os.Getpid(), "socket": sock}, nil
}

// listening opens the agent's sockets if they are not open yet. An agent
// listens from its first session on, kept or not, so that a second client
// of that session finds the agent (attach takes it over, share joins it)
// and does not start another one on the same session.
func (s *server) listening() {
	s.listenOnce.Do(func() {
		if err := s.listen(); err != nil {
			slog.Warn("no socket for another client to reach the agent on", "err", err)
		}
	})
}

// listen opens the agent's socket, <home>/agents/<pid>.sock. Each session
// the agent then makes or opens names it (held).
func (s *server) listen() error {
	dir := agent.AgentsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("%d.sock", os.Getpid()))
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
	s.listener, s.socket = ln, path
	s.cmu.Unlock()
	if err := s.listenShared(); err != nil {
		slog.Warn("no socket to share the agent on", "err", err)
	}
	// No session to name it in yet: this is before the agent's first one.
	go s.accept(ln)
	return nil
}

// held names the agent's socket in the session's directory, for a session
// the agent has made or opened.
func (s *server) held(id acp.SessionId) {
	s.listening()
	s.record(id)
}

// record names the agent's socket in the session's directory, if the agent
// listens.
func (s *server) record(id acp.SessionId) {
	s.cmu.Lock()
	sock := s.socket
	s.cmu.Unlock()
	if sock == "" {
		return
	}
	dir, err := sessionDir(id)
	if err != nil {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	if err := agent.WriteHolder(dir, agent.Holder{PID: os.Getpid(), Socket: sock}); err != nil {
		slog.Warn("could not record the agent in its session", "session", id, "err", err)
	}
}

// unlisten closes the socket and removes it from the sessions; at exit.
func (s *server) unlisten(ids []acp.SessionId) {
	s.cmu.Lock()
	ln, sock := s.listener, s.socket
	s.cmu.Unlock()
	if ln == nil {
		return
	}
	_ = ln.Close()
	_ = os.Remove(sock)
	s.unlistenShared()
	for _, id := range ids {
		if dir, err := sessionDir(id); err == nil {
			agent.RemoveHolder(dir, os.Getpid())
		}
	}
}

// accept takes each client that connects to the socket as the agent's
// client.
func (s *server) accept(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				slog.Warn("the agent's socket failed", "err", err)
			}
			return
		}
		s.takeOver(s.newLink(s.ctx, c, c))
	}
}

// noteKept sets the missing-key hint when a client was asked to keep this
// agent: a client that then attaches or joins the hub meets the old environment.
func (s *server) noteKept() {
	if s.keptAsked.Load() {
		llm.SetKeptNote(fmt.Sprintf("this agent (pid %d) has kept running since %s and uses the environment it was started with; stop it with `studio-agent stop <session>` and attach again to use the current one",
			os.Getpid(), startedAt.Format(time.RFC3339)))
	}
}

// takeOver makes l the client. The client before it, if any, is told and
// its connection closed.
func (s *server) takeOver(l *link) {
	s.cmu.Lock()
	old := s.cur
	s.cur = l
	s.cmu.Unlock()
	s.noteKept()
	s.draining.Store(false) // a new client: the last one's bye is moot
	slog.Info("a client attached")
	if old != nil {
		// The agent may now outlive the client that started it.
		s.outlive.Do(OnDetach)
		// A client that stopped reading blocks the write once its buffer is
		// full: wait for it a moment, then close the connection, which makes
		// the blocked write fail.
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			_ = old.conn.NotifyExtension(s.ctx, DetachedMethod, map[string]string{"reason": "attached elsewhere"})
		}()
		select {
		case <-sent:
		case <-time.After(detachNotifyWait):
		}
		old.end()
		// Release the old reader's wait for replies it can no longer send, so
		// its connection finishes and its open questions move to the new client.
		old.keep.Do(func() { close(old.kept) })
	}
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// hold serves the clients until the agent should exit: the client leaves
// without asking to keep it running, or a kept agent with no client has
// nothing left to do (keepRunning), or ctx ends.
func (s *server) hold(ctx context.Context) {
	for {
		l := s.current()
		if l == nil || s.alone() {
			if !s.keepRunning(ctx) {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.stop:
			return
		case <-s.changed:
		case <-l.conn.Done():
			l.end()
			if !s.clientLeft(l) {
				return
			}
		}
	}
}

// clientLeft is called when l's connection ends. It reports whether the
// agent goes on: l had been replaced, or its client asked the agent to keep
// running. If not, the running prompts are told to stop (see
// promptContext).
func (s *server) clientLeft(l *link) (goOn bool) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.cur != l {
		return true
	}
	if l.isKept() {
		s.cur = nil
		return true
	}
	s.lostOnce.Do(func() { close(s.lost) })
	return false
}

// running says whether anything is at work: a turn (main, fork or
// sub-agent) or a background job.
func (s *server) running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.busy) > 0 || len(s.waking) > 0 {
		return true
	}
	for _, sess := range s.sessions {
		if len(sess.RunningJobs()) > 0 {
			return true
		}
	}
	return false
}

// alone says whether nobody is there to talk to: the agent has no client, or
// its client is a hub nobody has joined. The hub still gets what the agent
// says, and holds its questions, but it does not keep the agent alive.
func (s *server) alone() bool {
	l := s.current()
	return l == nil || (l.hub != nil && l.hub.Viewers() == 0)
}

// empty says whether the agent holds no session.
func (s *server) empty() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions) == 0
}

// keepRunning holds a kept agent while it is alone. It returns true
// when a client attaches or joins, and false once nothing has run for detachIdle
// (detachEmpty for an agent that holds no session),
// detachMax has passed, or ctx ends.
func (s *server) keepRunning(ctx context.Context) bool {
	left := time.Now()
	idle := left
	t := time.NewTicker(detachPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-s.stop:
			return false
		case <-s.changed:
			return true
		case <-t.C:
		}
		if !s.alone() {
			return true
		}
		now := time.Now()
		if s.draining.Load() {
			if h := s.hub(); h == nil || !h.OpenTurns() {
				slog.Info("the clients' turns have finished and the last client had said bye; exiting")
				return false
			}
		}
		if s.running() {
			idle = now
		}
		limit := detachIdle
		if s.empty() && detachEmpty < limit {
			limit = detachEmpty
		}
		switch {
		case now.Sub(idle) >= limit:
			slog.Info("the kept agent has nothing left to do; exiting")
			return false
		case now.Sub(left) >= detachMax:
			slog.Info("the kept agent has had no client for its whole lifetime; exiting", "after", detachMax)
			return false
		}
	}
}
