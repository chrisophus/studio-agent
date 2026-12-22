package acpserver

import (
	"context"
	"log/slog"
	"os"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// DetachMethod is the extension request a client sends before it leaves to
// keep the agent running: when the connection then ends, the turns, forks
// and jobs go on, and the agent exits once nothing has run for detachIdle,
// or detachMax after its client left. Its params are {} and its reply
// {"pid": n}.
const DetachMethod = "_studio-agent/detach"

var (
	// detachIdle is how long a kept agent with nothing running waits before
	// it exits.
	detachIdle = 10 * time.Minute
	// detachMax is how long a kept agent lives without a client at all.
	detachMax = 24 * time.Hour
	// detachPoll is how often a kept agent looks whether anything runs.
	detachPoll = time.Second
)

// OnDetach is called once when a client asks the agent to keep running,
// before the reply is sent. The studio-agent command sets it to make the
// process survive its client: a broken stdout or stderr must not kill it,
// and stderr goes to a file. In tests it does nothing.
var OnDetach = func() {}

// client is the connection to report to, or nil once a kept agent's client
// has gone: updates are then dropped (the session's files keep the
// conversation) and permission questions are refused.
func (s *server) client() *acp.AgentSideConnection {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.gone {
		return nil
	}
	return s.conn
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

// leftKept says whether c has ended after its client asked the agent to keep
// running.
func (s *server) leftKept(c *acp.AgentSideConnection) bool {
	select {
	case <-c.Done():
	default:
		return false
	}
	s.cmu.Lock()
	defer s.cmu.Unlock()
	return s.detached
}

// detach marks the agent as kept: the end of the connection no longer stops
// it.
func (s *server) detach() (any, error) {
	s.cmu.Lock()
	first := !s.detached
	s.detached = true
	s.cmu.Unlock()
	if first {
		close(s.kept)
		OnDetach()
		slog.Info("the agent keeps running when its client leaves")
	}
	return map[string]int{"pid": os.Getpid()}, nil
}

// clientLeft is called when the connection ends. It reports whether the
// agent was asked to keep running; if not, the running prompts are told to
// stop (see promptContext).
func (s *server) clientLeft() (kept bool) {
	s.cmu.Lock()
	defer s.cmu.Unlock()
	if s.detached {
		s.gone = true
		return true
	}
	close(s.lost)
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

// keepRunning holds a kept agent after its client has left, until nothing
// has run for detachIdle, detachMax has passed, or ctx ends.
func (s *server) keepRunning(ctx context.Context) {
	left := time.Now()
	idle := left
	t := time.NewTicker(detachPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		if s.running() {
			idle = now
		}
		switch {
		case now.Sub(idle) >= detachIdle:
			slog.Info("the kept agent has nothing left to do; exiting")
			return
		case now.Sub(left) >= detachMax:
			slog.Info("the kept agent has had no client for its whole lifetime; exiting", "after", detachMax)
			return
		}
	}
}
