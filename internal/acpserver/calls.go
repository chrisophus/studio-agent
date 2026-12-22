package acpserver

import (
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// openCall is a bash call of a running turn that has begun and is not saved yet: a
// turn saves its calls only when the reply's calls have all finished, so a client that loads the
// session mid-turn is told of these separately (see LoadSession).
type openCall struct {
	id      string
	command string
	timeout int
	output  string // all the output so far

	ended   bool // the call finished, but the turn has not saved it yet
	failed  bool
	exit    int
	seconds float64
}

// openCalls holds the open calls of each session, oldest first. mu is held
// while a call's update is recorded and sent, so that a client loading the
// session sees each call exactly once, in its place: from the replay's
// snapshot, or from the live update.
type openCalls struct {
	mu    sync.Mutex
	calls map[acp.SessionId][]*openCall
}

func (o *openCalls) find(sid acp.SessionId, id string) *openCall {
	for _, c := range o.calls[sid] {
		if c.id == id {
			return c
		}
	}
	return nil
}

// begin records a call that starts; o.mu must be held.
func (o *openCalls) begin(sid acp.SessionId, id, command string, timeoutS int) {
	if o.calls == nil {
		o.calls = map[acp.SessionId][]*openCall{}
	}
	o.calls[sid] = append(o.calls[sid], &openCall{id: id, command: command, timeout: timeoutS})
}

// output records the output so far of a call; o.mu must be held.
func (o *openCalls) output(sid acp.SessionId, id, output string) {
	if c := o.find(sid, id); c != nil {
		c.output = output
	}
}

// end marks a call as finished, with its final output. The turn saves a
// reply's calls together, when all of them have finished, so the call stays
// until then (see forget and clear); o.mu must be held.
func (o *openCalls) end(sid acp.SessionId, id, output string, exit int, took time.Duration, failed bool) {
	if c := o.find(sid, id); c != nil {
		c.ended, c.output, c.exit, c.seconds, c.failed = true, output, exit, took.Seconds(), failed
	}
}

// forget drops the calls that the replay already shows, being saved; o.mu must
// be held.
func (o *openCalls) forget(sid acp.SessionId, saved map[string]bool) {
	var keep []*openCall
	for _, c := range o.calls[sid] {
		if !saved[c.id] {
			keep = append(keep, c)
		}
	}
	if len(keep) == 0 {
		delete(o.calls, sid)
		return
	}
	o.calls[sid] = keep
}

// clear drops all the calls of a session, when its turn is over; takes o.mu.
func (o *openCalls) clear(sid acp.SessionId) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.calls, sid)
}

// updates is the tool_call updates that show the open calls of a session, with
// their output so far; o.mu must be held.
func (o *openCalls) updates(sid acp.SessionId) []acp.SessionUpdate {
	var us []acp.SessionUpdate
	for _, c := range o.calls[sid] {
		opts := []acp.ToolCallStartOpt{
			acp.WithStartKind(acp.ToolKindExecute),
			acp.WithStartStatus(acp.ToolCallStatusInProgress),
			acp.WithStartRawInput(map[string]any{"command": c.command, "timeout_s": c.timeout}),
		}
		if c.output != "" {
			opts = append(opts, acp.WithStartContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(c.output))}))
		}
		us = append(us, acp.StartToolCall(acp.ToolCallId(c.id), title(c.command), opts...))
		if c.ended {
			status := acp.ToolCallStatusCompleted
			if c.failed {
				status = acp.ToolCallStatusFailed
			}
			us = append(us, acp.UpdateToolCall(acp.ToolCallId(c.id),
				acp.WithUpdateStatus(status),
				acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(c.output))}),
				acp.WithUpdateRawOutput(map[string]any{"exit": c.exit, "seconds": c.seconds})))
		}
	}
	return us
}
