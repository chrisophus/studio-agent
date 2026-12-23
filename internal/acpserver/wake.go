package acpserver

import (
	"context"
	"errors"
	"log/slog"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
)

// wakeRecheck is how often a session with news waiting is looked at again
// while it is busy: news that came during a turn the turn did not pick up
// is given once the turn has ended.
var wakeRecheck = time.Second

// wakeKey marks the context of a prompt that a job started and holds its
// session; errWakeBusy is what that prompt returns when a turn is running
// already or the session has been closed.
type wakeKey struct{}

var errWakeBusy = errors.New("a turn is running already")

// WokenTurnMethod is the extension notification the server sends a client
// when it starts or ends a turn nobody asked for, so the client can show that
// the agent is working. Its params are {"sessionId": ..., "running": bool}.
const WokenTurnMethod = "_studio-agent/woken_turn"

// notifyWoken tells the client a woken turn has begun or ended. A client that
// does not know the method ignores it.
func (s *server) notifyWoken(id acp.SessionId, running bool) {
	s.notify(WokenTurnMethod, map[string]any{"sessionId": id, "running": running})
}

// wakeOnJobs starts a turn on sess when a background job has news and no
// prompt is running. Without it the news waits for the user's next message,
// and a job that ends while the agent is idle goes unheard. It runs until the
// session is closed or the server ends.
func (s *server) wakeOnJobs(id acp.SessionId, sess *agent.Session) {
	fails := 0
	for {
		changed := sess.JobsChanged()
		if sess.HasJobNotices() || sess.HasQueued() {
			s.mu.Lock()
			open := s.sessions[id] == sess
			busy := s.busy[id]
			s.mu.Unlock()
			if !open {
				return
			}
			if !busy && s.wakeAllowed(id) {
				// The notice rides in with the prompt (see Session.Prompt).
				line := "[harness] A background job has news."
				if sess.HasQueued() {
					// The turn itself reads the queued messages (Session.Prompt).
					line = "[harness] Messages the user queued during the last turn were not read; they follow."
				}
				_, err := s.Prompt(context.WithValue(s.ctx, wakeKey{}, sess), acp.PromptRequest{SessionId: id,
					Prompt: []acp.ContentBlock{acp.TextBlock(line)}})
				switch {
				case errors.Is(err, errWakeBusy):
				case err != nil || sess.HasJobNotices() || sess.HasQueued():
					// The turn did not take the news (it failed or was
					// cancelled): wait longer each time instead of asking the
					// model again every second.
					if err != nil {
						slog.Warn("the turn for a background job's news failed", "session", id, "err", err)
					}
					fails++
				default:
					fails = 0
				}
			}
		}
		wait := wakeRecheck << min(fails, 5)
		select {
		case <-s.ctx.Done():
			return
		case <-changed:
		case <-time.After(wait):
			s.mu.Lock()
			open := s.sessions[id] == sess
			s.mu.Unlock()
			if !open {
				return
			}
		}
	}
}
