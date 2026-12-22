package acpserver

import (
	"sync"

	acp "github.com/coder/acp-go-sdk"
)

// openCall is a bash call of a running turn that has begun and not ended: a
// turn saves its calls only when they finish, so a client that loads the
// session mid-turn is told of these separately (see LoadSession).
type openCall struct {
	id      string
	command string
	timeout int
	output  string // all the output so far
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

// end forgets a call that ended; o.mu must be held.
func (o *openCalls) end(sid acp.SessionId, id string) {
	list := o.calls[sid]
	for i, c := range list {
		if c.id == id {
			o.calls[sid] = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(o.calls[sid]) == 0 {
		delete(o.calls, sid)
	}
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
	}
	return us
}
