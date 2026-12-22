package agent

import (
	"context"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// `studio-agent sessions` and `studio-agent send` let a session talk to the
// ones it is tied to: the session it was forked or started from, and its own
// forks and sub-agents. They live in the agent process that holds the
// sessions (their steer queues and busy state are in memory), so the helper
// request goes through the session's socket to the driver's server, which
// implements Peers.

// Peer is a session another one can send to.
type Peer struct {
	// Num is its place in the list, which `send` takes in place of the id.
	Num int
	ID  string
	// Role is "parent", "fork" or "sub".
	Role string
	Task string
	Tier string
	Busy bool
}

// SendResult is how a message was delivered and, when the sender waited, what
// the receiving session replied.
type SendResult struct {
	// Steered is true when the receiver was in a turn and the message was
	// queued for it; false when the message started a turn.
	Steered bool
	// Reply is the receiver's final text of the turn that read the message
	// (only when the sender waited); Stop is how that turn ended.
	Reply string
	Stop  string
}

// Peers is what a driver gives a session so that it can reach the sessions
// around it.
type Peers interface {
	// Peers lists the sessions from can send to, with Num set.
	Peers(from *Session) []Peer
	// Send delivers text to the session named by to (a number from Peers, an
	// id or an id prefix). With wait it returns when the receiver's turn has
	// ended; without, once the message is delivered, and the receiver's reply
	// then reaches from as a message of its own.
	Send(ctx context.Context, from *Session, to, text string, wait bool) (SendResult, error)
}

// SetPeers makes the session reach the sessions around it through p.
func (s *Session) SetPeers(p Peers) { s.peers = p }

// SenderNote is added to a message so that the receiver knows who sent it,
// and how its answer gets back.
func SenderNote(from string, wait bool) string {
	if wait {
		return fmt.Sprintf("[from session %s, which waits for your reply: your final reply goes back to it. `studio-agent send %s \"<message>\"` sends it something else, -nowait if you must not block.]", from, from)
	}
	return fmt.Sprintf("[from session %s: your final reply goes back to it as a message. `studio-agent send %s \"<message>\"` sends it something sooner.]", from, from)
}

// runPeers answers `studio-agent sessions` and `studio-agent send`.
func (s *Session) runPeers(ctx context.Context, req HelperRequest) HelperResult {
	if s.peers == nil {
		return HelperResult{Error: "this session has no other sessions to reach: only a session of a running `studio-agent acp` can send to its forks and sub-agents"}
	}
	if req.Kind == "sessions" {
		rows := s.peers.Peers(s)
		if len(rows) == 0 {
			return HelperResult{Stdout: "no forks, sub-agents or parent to send to\n"}
		}
		var b strings.Builder
		w := tabwriter.NewWriter(&b, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "N\tSESSION\tROLE\tSTATE\tTASK")
		for _, p := range rows {
			state := "idle"
			if p.Busy {
				state = "busy"
			}
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", p.Num, p.ID, p.Role, state, p.Task)
		}
		_ = w.Flush()
		return HelperResult{Stdout: b.String()}
	}
	res, err := s.peers.Send(ctx, s, req.To, req.Text, !req.NoWait)
	out := HelperResult{}
	if err != nil {
		out.Error = err.Error()
		return out
	}
	how := "started a turn"
	if res.Steered {
		how = "was busy, so the message is queued as a steer"
	}
	if req.NoWait {
		out.Stdout = fmt.Sprintf("delivered: the session %s; its reply reaches you as a message when its turn ends\n", how)
		return out
	}
	out.Stdout = strings.TrimSpace(res.Reply) + "\n"
	out.Stderr = fmt.Sprintf("[the session %s; its turn ended: %s]\n", how, res.Stop)
	if res.Stop != llm.StopEnd {
		out.Error = "the session's turn did not finish: " + res.Stop
	}
	return out
}
