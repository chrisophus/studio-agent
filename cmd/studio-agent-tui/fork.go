package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// /fork copies the session on screen (session/fork) and puts the copy, a side
// thread, on screen; the session it came from stays open in the agent, as it
// was, and goes on working if it was. /join asks the agent for a short note
// of the side thread, which the agent adds to that session's conversation,
// and puts that session back on screen. The side thread is kept on disk.

// joinMethod is the extension method an agent that can join declares at
// initialize (_meta.join).
const joinMethod = "_studio-agent/join"

// parked is a session that is not on screen: one the session on screen was
// forked from. Its updates and the end of its turn still reach it.
type parked struct {
	sid                                      acp.SessionId
	tr                                       transcript
	busy, cancelling, unprompted, turnFailed bool
	busySince                                time.Time
	streamed                                 int
	subs                                     subState
	running                                  []string
	sess                                     sessState
}

// forkState is the model's part that concerns side threads.
type forkState struct {
	// parents are the sessions the one on screen was forked from, the
	// nearest last; empty when it is no side thread made with /fork.
	parents []*parked
}

type (
	forkMsg struct {
		from, sid acp.SessionId
		// busy says the original was working, so the fork starts from what
		// it last saved.
		busy   bool
		prompt string
		opts   []acp.SessionConfigOption
		err    error
	}
	joinMsg struct {
		fork acp.SessionId
		r    joinReply
		err  error
	}
)

type joinReply struct {
	Parent    string  `json:"parentSessionId"`
	Summary   string  `json:"summary"`
	Cost      float64 `json:"costUSD"`
	Delivered string  `json:"delivered"`
	Skipped   string  `json:"skipped"`
}

// forkCommand runs /fork [message].
func (m *model) forkCommand(prompt string) tea.Cmd {
	if !m.sess.forkOK {
		m.note("this agent cannot fork a session")
		return nil
	}
	from, cwd := m.sid, m.opts.cwd
	if m.sessionCwd != "" {
		cwd = m.sessionCwd
	}
	m.sess.working = "forking"
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		resp, err := m.conn.UnstableForkSession(ctx, acp.UnstableForkSessionRequest{SessionId: from, Cwd: cwd, McpServers: []acp.McpServer{}})
		return forkMsg{from: from, sid: resp.SessionId, busy: metaTrue(resp.Meta, "forkedWhileBusy"), prompt: prompt, opts: resp.ConfigOptions, err: err}
	}
}

// forkDone puts the fork on screen and parks the session it came from.
func (m *model) forkDone(msg forkMsg) tea.Cmd {
	m.sess.working = ""
	defer m.layout()
	if msg.err != nil {
		m.note("could not fork: " + errText(msg.err))
		return nil
	}
	if msg.from != m.sid {
		return nil
	}
	p := &parked{sid: m.sid, tr: m.tr, busy: m.busy, cancelling: m.cancelling, unprompted: m.unprompted, turnFailed: m.turnFailed,
		busySince: m.busySince, streamed: m.streamed, subs: m.subState, running: m.running, sess: m.sess}
	m.parents = append(m.parents, p)
	m.sid = msg.sid
	// The side thread shows the conversation it starts with.
	m.tr = transcript{entries: slices.Clone(p.tr.entries), usage: p.tr.usage}
	m.tr.settle()
	m.busy, m.cancelling, m.unprompted, m.turnFailed = false, false, false, false
	m.subState = subState{subsOn: p.subs.subsOn}
	m.running = nil
	if len(msg.opts) > 0 {
		m.sess.apply(msg.opts)
	}
	note := fmt.Sprintf("side thread %s, forked from %s, which stays as it is; /join [what to bring] returns to it with a short note of this thread", msg.sid, msg.from)
	if msg.busy {
		note += fmt.Sprintf("\n%s is working and goes on: this thread starts from its last completed step, without the reply and the commands that were still running above", msg.from)
	}
	m.note(note)
	if msg.prompt == "" {
		return nil
	}
	return m.send(msg.prompt)
}

// joinCommand runs /join [what to bring back].
func (m *model) joinCommand(keep string) tea.Cmd {
	switch {
	case len(m.parents) == 0:
		m.note("this session is not a side thread: /join works in a session made with /fork")
		return nil
	case !m.sess.joinOK:
		m.note("this agent cannot join a side thread")
		return nil
	case m.busy:
		m.note("the side thread is working; join when the turn ends")
		return nil
	}
	fork, parent := m.sid, m.parents[len(m.parents)-1].sid
	m.sess.working = "joining"
	return func() tea.Msg {
		p := map[string]any{"sessionId": fork, "parentSessionId": parent}
		if keep != "" {
			p["note"] = keep
		}
		var r joinReply
		raw, err := m.conn.CallExtension(context.Background(), joinMethod, p)
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		return joinMsg{fork, r, err}
	}
}

// joinDone puts the session the side thread came from back on screen, with
// the note the agent added to its conversation.
func (m *model) joinDone(msg joinMsg) tea.Cmd {
	m.sess.working = ""
	defer m.layout()
	if msg.err != nil {
		m.note("could not join: " + errText(msg.err))
		return nil
	}
	if msg.fork != m.sid || len(m.parents) == 0 {
		return nil
	}
	p := m.parents[len(m.parents)-1]
	m.parents = m.parents[:len(m.parents)-1]
	m.sid, m.tr = p.sid, p.tr
	m.busy, m.cancelling, m.unprompted, m.turnFailed = p.busy, p.cancelling, p.unprompted, p.turnFailed
	m.busySince, m.streamed = p.busySince, p.streamed
	m.subState, m.running, m.sess = p.subs, p.running, p.sess
	m.switchTo(m.viewing)
	kept := fmt.Sprintf("side thread %s is kept (continue it with -resume %s)", msg.fork, msg.fork)
	switch {
	case msg.r.Skipped != "":
		m.note(fmt.Sprintf("back in %s; %s. Nothing was brought back: %s", p.sid, kept, msg.r.Skipped))
	case msg.r.Delivered == "steer":
		m.note(fmt.Sprintf("back in %s; %s. Its note (%s) went to the running turn as a steer:\n%s", p.sid, kept, costText(msg.r.Cost), msg.r.Summary))
	default:
		m.note(fmt.Sprintf("back in %s; %s. Its note (%s) is in this conversation for your next message:\n%s", p.sid, kept, costText(msg.r.Cost), msg.r.Summary))
	}
	if !m.busy {
		return nil
	}
	m.workGen++
	return workTick(m.workGen)
}

func (m *model) parkedByID(id acp.SessionId) *parked {
	for _, p := range m.parents {
		if p.sid == id {
			return p
		}
	}
	return nil
}

// parkedUpdate takes an update that belongs to a parked session or to one of
// its sub-agents, and says whether it did. An update under an unknown id
// starts a sub-agent; while the session on screen is idle and a parked one
// works, it is the parked one's.
func (m *model) parkedUpdate(msg updateMsg) bool {
	if len(m.parents) == 0 {
		return false
	}
	for _, p := range m.parents {
		if p.sid == msg.sid {
			switch {
			case msg.u.ConfigOptionUpdate != nil:
				p.sess.apply(msg.u.ConfigOptionUpdate.ConfigOptions)
			case msg.u.AvailableCommandsUpdate == nil:
				p.tr.apply(msg.u)
			}
			return true
		}
		for _, s := range p.subs.subs {
			if s.id == msg.sid {
				s.tr.apply(msg.u)
				return true
			}
		}
	}
	if !m.subsOn || msg.sid == "" || msg.sid == m.sid || m.subByID(msg.sid) != nil || m.busy {
		return false
	}
	for i := len(m.parents) - 1; i >= 0; i-- {
		if p := m.parents[i]; p.busy {
			s := &sub{n: len(p.subs.subs) + 1, id: msg.sid, state: "running"}
			p.subs.subs = append(p.subs.subs, s)
			s.tr.apply(msg.u)
			return true
		}
	}
	return false
}

// parkedTurnDone takes the end of a turn that ran in a parked session.
func (m *model) parkedTurnDone(msg turnDoneMsg) {
	p := m.parkedByID(msg.sid)
	if p == nil {
		return
	}
	p.busy, p.cancelling = false, false
	p.turnFailed = msg.err != nil
	p.tr.turnEnd(msg)
	if m.perm != nil && m.perm.req.SessionId == p.sid {
		m.perm = nil // the turn that asked is over
	}
	how := "finished its turn"
	if msg.err != nil {
		how = "ended its turn with an error"
	}
	m.note(fmt.Sprintf("%s %s", p.sid, how))
}

// turnEnd settles the conversation at the end of a turn and says how the
// turn ended when that was not a plain end.
func (t *transcript) turnEnd(msg turnDoneMsg) {
	t.settle()
	switch {
	case msg.err != nil:
		t.add(entry{kind: kindError, text: errText(msg.err)})
	case msg.resp.StopReason == acp.StopReasonCancelled:
		t.add(entry{kind: kindNote, text: "stopped"})
	case msg.resp.StopReason == acp.StopReasonMaxTokens:
		t.add(entry{kind: kindNote, text: "the reply was cut off (output or context limit)"})
	case msg.resp.StopReason == acp.StopReasonRefusal:
		t.add(entry{kind: kindNote, text: "the model refused"})
	}
}
