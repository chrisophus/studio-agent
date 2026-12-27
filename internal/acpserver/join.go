package acpserver

import (
	"context"
	"fmt"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
)

// JoinMethod is the extension method a client sends to bring a side thread
// back (the terminal client's /join). Params {"sessionId": <the fork>,
// "parentSessionId": <the session it was forked from>, "note": ...}; note
// (what the user wants brought back) and parentSessionId are optional, and a
// parentSessionId that is not the session the fork came from is refused. One
// model call on the fork writes a short note of what it found or decided
// since the fork point, charged to the fork. The note is then added to the
// parent's conversation as a user message that starts "[from a side thread,
// session <id>]": with no turn started when the parent is idle (its next
// prompt reads it), as a steer when it is working on a prompt. The reply is
// {"parentSessionId", "summary", "costUSD", "delivered"}, delivered being
// "conversation" or "steer"; a fork that added nothing makes no call and
// answers {"parentSessionId", "skipped"}. It is refused while a prompt runs on
// the fork, for a session that is not a fork, and when the parent is gone.
// The fork is kept.
const JoinMethod = "_studio-agent/join"

func (s *server) joinSession(ctx context.Context, id acp.SessionId, fork *agent.Session, parentID acp.SessionId, note string) (any, error) {
	// Work that session/cancel, a close or a delete stops: the note is a model
	// call. A cancelled join delivers nothing and keeps the fork as it was.
	ctx, release, err := s.beginWork(ctx, id, "join it", true)
	if err != nil {
		return nil, err
	}
	defer release()
	from := acp.SessionId(fork.Meta.ForkedFrom)
	if from == "" {
		return nil, invalid("session %s is not a side thread: it was not forked from another session", id)
	}
	if parentID != "" && parentID != from {
		return nil, invalid("session %s was forked from %s, not from %s", id, from, parentID)
	}
	parent, err := s.get(from)
	if err != nil {
		return nil, invalid("the session this side thread was forked from, %s, is gone", from)
	}
	summary, cost, err := fork.SideSummary(ctx, note)
	if err != nil {
		if cost > 0 {
			return nil, fmt.Errorf("the note of the side thread failed (the attempt cost $%.4f): %w", cost, err)
		}
		return nil, fmt.Errorf("the note of the side thread failed: %w", err)
	}
	if summary == "" {
		return map[string]any{"parentSessionId": from, "skipped": "the side thread added nothing since the fork point"}, nil
	}
	s.sendUsage(context.WithoutCancel(ctx), id, fork)
	delivered, err := s.deliver(ctx, from, parent, summary)
	if err != nil {
		return nil, fmt.Errorf("the note was written (it cost $%.4f) but could not be added to session %s: %w", cost, from, err)
	}
	// Joined: a restarted agent does not list the side thread again. The note
	// is delivered, so a failure to record it is not the join's failure.
	_ = fork.EndSide(agent.SideJoined)
	return map[string]any{"parentSessionId": from, "summary": summary, "costUSD": cost, "delivered": delivered}, nil
}

// deliver adds text to a session's conversation as a user message: into the
// conversation itself when no prompt runs on it, starting no turn, and as a
// steer to the prompt that is running. It says which.
func (s *server) deliver(ctx context.Context, id acp.SessionId, sess *agent.Session, text string) (string, error) {
	for {
		s.mu.Lock()
		if !s.busy[id] {
			s.busy[id] = true
			s.mu.Unlock()
			err := sess.Deliver(text)
			s.mu.Lock()
			delete(s.busy, id)
			s.mu.Unlock()
			return "conversation", err
		}
		queued := sess.Steer(text, nil)
		s.mu.Unlock()
		if queued {
			return "steer", nil
		}
		// The running prompt is ending, or the session is busy with something
		// that takes no steer: wait for it.
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}
