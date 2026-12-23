package main

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// The messages the agent's side of the conversation sends to the program.
type (
	updateMsg struct {
		u   acp.SessionUpdate
		sid acp.SessionId
	}
	// permMsg asks the user; the answer goes back on reply.
	permMsg struct {
		req   acp.RequestPermissionRequest
		reply chan acp.RequestPermissionResponse
		// shown is when the question came on screen (see permEnterDelay).
		shown time.Time
	}
)

// wokenMsg is the agent starting or ending a turn on its own (a background
// job woke it).
type wokenMsg struct {
	sid     acp.SessionId
	running bool
}

// permAnsweredMsg says another client answered a question the agent asked
// this one too (the clients of a shared agent all get it): it is taken back.
type permAnsweredMsg struct {
	sid  acp.SessionId
	call acp.ToolCallId
}

// leftNote is what the shared agent says when this client's input ends: the
// agent ended (stopped), or goes on for viewers other clients.
type leftNote struct {
	stopped bool
	viewers int
	pid     int
	running bool // nobody else is joined, but what runs is finished first

}

// client is what the agent may ask of this side: show updates, ask the user
// before a destructive command. Everything else (files, terminals) is
// declined; the capabilities sent at initialize say so.
type client struct {
	send func(tea.Msg)
	// left is closed once the agent has said what became of it; note is set
	// before that.
	left     chan struct{}
	leftOnce sync.Once
	note     leftNote
}

var _ acp.Client = (*client)(nil)

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	c.send(updateMsg{n.Update, n.SessionId})
	return nil
}

func (c *client) RequestPermission(ctx context.Context, r acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	reply := make(chan acp.RequestPermissionResponse, 1)
	c.send(permMsg{req: r, reply: reply})
	select {
	case resp := <-reply:
		return resp, nil
	case <-ctx.Done():
		return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
	}
}

func unsupported(method string) error {
	return acp.NewRequestError(-32601, method+" is not supported by this client", nil)
}

func (c *client) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, unsupported("fs/read_text_file")
}
func (c *client) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, unsupported("fs/write_text_file")
}
func (c *client) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, unsupported("terminal/create")
}
func (c *client) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, unsupported("terminal/kill")
}
func (c *client) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, unsupported("terminal/output")
}
func (c *client) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, unsupported("terminal/release")
}
func (c *client) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, unsupported("terminal/wait_for_exit")
}
func (c *client) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, unsupported("elicitation/create")
}
func (c *client) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

// HandleExtensionMethod hears of turns the agent starts on its own, of
// steers its model has read, and of what it does between model calls.
func (c *client) HandleExtensionMethod(_ context.Context, method string, params json.RawMessage) (any, error) {
	if method == "_studio-agent/detached" {
		c.send(detachedMsg{})
		return nil, nil
	}
	switch method {
	case "_studio-agent/answered":
		var p struct {
			SessionID  acp.SessionId  `json:"sessionId"`
			ToolCallID acp.ToolCallId `json:"toolCallId"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		c.send(permAnsweredMsg{p.SessionID, p.ToolCallID})
		return nil, nil
	case "_studio-agent/left":
		var p struct {
			Stopped bool `json:"stopped"`
			Viewers int  `json:"viewers"`
			PID     int  `json:"pid"`
			Running bool `json:"running"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		c.leftOnce.Do(func() {
			c.note = leftNote{p.Stopped, p.Viewers, p.PID, p.Running}
			if c.left != nil {
				close(c.left)
			}
		})
		return nil, nil
	}
	if method != "_studio-agent/woken_turn" && method != "_studio-agent/steered" && method != "_studio-agent/status" {
		return nil, acp.NewMethodNotFound(method)
	}
	var p struct {
		SessionID acp.SessionId `json:"sessionId"`
		Running   bool          `json:"running"`
		SteerIDs  []string      `json:"steerIds"`
		Status    string        `json:"status"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	switch method {
	case "_studio-agent/status":
		c.send(statusMsg{p.SessionID, p.Status})
	case "_studio-agent/steered":
		c.send(steeredMsg{p.SessionID, p.SteerIDs})
	default:
		c.send(wokenMsg{p.SessionID, p.Running})
	}
	return nil, nil
}
