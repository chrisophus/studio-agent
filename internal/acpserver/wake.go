package acpserver

import (
	"log/slog"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
)

// wakeRecheck is how often a session with news waiting is looked at again
// while it is busy: news that came during a turn the turn did not pick up
// is given once the turn has ended.
var wakeRecheck = time.Second

// wakeOnJobs starts a turn on sess when a background job has news and no
// prompt is running. Without it the news waits for the user's next message,
// and a job that ends while the agent is idle goes unheard. It runs until the
// session is closed or the server ends.
func (s *server) wakeOnJobs(id acp.SessionId, sess *agent.Session) {
	for {
		changed := sess.JobsChanged()
		if sess.HasJobNotices() {
			s.mu.Lock()
			open := s.sessions[id] == sess
			busy := s.busy[id]
			s.mu.Unlock()
			if !open {
				return
			}
			if !busy {
				s.mu.Lock()
				s.waking[id] = true
				s.mu.Unlock()
				// The notice rides in with the prompt (see Session.Prompt).
				if _, err := s.Prompt(s.ctx, acp.PromptRequest{SessionId: id,
					Prompt: []acp.ContentBlock{acp.TextBlock("[harness] A background job has news.")}}); err != nil {
					slog.Warn("the turn for a background job's news failed", "session", id, "err", err)
				}
				s.mu.Lock()
				delete(s.waking, id)
				s.mu.Unlock()
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-changed:
		case <-time.After(wakeRecheck):
			s.mu.Lock()
			open := s.sessions[id] == sess
			s.mu.Unlock()
			if !open {
				return
			}
		}
	}
}
