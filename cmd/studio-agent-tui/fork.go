package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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
	wokenBusy                                bool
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
	// queuedFork is a /fork the agent refused because the session was
	// mid-command; it runs when the turn ends, whichever agent is on screen
	// then. nil when none waits.
	queuedFork *queuedFork
}

// queuedFork is a /fork waiting for the turn to end, as it was asked.
type queuedFork struct {
	seq    int
	prompt string
	asSub  bool
}

type (
	forkMsg struct {
		from, sid acp.SessionId
		// busy says the original was working, so the fork starts from what
		// it last saved.
		busy   bool
		prompt string
		asSub  bool
		// askedSub says the fork was asked for as a sub-agent.
		askedSub bool
		// number is the agent number the agent gave the fork, 0 when it gave none.
		number int
		opts   []acp.SessionConfigOption
		err    error
	}
	joinMsg struct {
		fork acp.SessionId
		r    joinReply
		err  error
		// closeErr is from ending the fork's session after the join.
		closeErr error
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
	// With sub-agents on, a fork is one: it is listed under /agents and the
	// session on screen stays where it is.
	return m.fork(prompt, m.subsOn && m.viewing == nil)
}

// fork asks the agent to copy the main session, as a sub-agent or as a side
// thread.
func (m *model) fork(prompt string, asSub bool) tea.Cmd {
	from, cwd := m.sid, m.opts.cwd
	if m.sessionCwd != "" {
		cwd = m.sessionCwd
	}
	m.sess.working = "forking"
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		// A side thread: the session goes on, and keeps its own spending.
		req := acp.UnstableForkSessionRequest{SessionId: from, Cwd: cwd, McpServers: []acp.McpServer{}, Meta: acp.Meta{"sideThread": json.RawMessage("true")}}
		if asSub {
			task, _ := json.Marshal(prompt)
			req.Meta["asSub"], req.Meta["task"] = json.RawMessage("true"), task
		}
		resp, err := m.conn.UnstableForkSession(ctx, req)
		return forkMsg{from: from, sid: resp.SessionId, busy: metaTrue(resp.Meta, "forkedWhileBusy"), prompt: prompt, asSub: asSub && metaTrue(resp.Meta, "asSub"), askedSub: asSub, number: metaInt(resp.Meta, "agentNumber"), opts: resp.ConfigOptions, err: err}
	}
}

// forkDone puts the fork on screen and parks the session it came from.
func (m *model) forkDone(msg forkMsg) tea.Cmd {
	m.sess.working = ""
	defer m.layout()
	if msg.err != nil {
		if msg.from == m.sid && m.busy && refusedWhileWorking(msg.err) {
			m.queuedFork = &queuedFork{seq: m.nextSeq(), prompt: msg.prompt, asSub: msg.askedSub}
			m.note("the session is mid-command; /fork is queued and runs when the turn ends")
			return nil
		}
		m.note("could not fork: " + errText(msg.err))
		return nil
	}
	if msg.from != m.sid {
		return nil
	}
	if msg.asSub {
		return m.forkAsSub(msg)
	}
	p := &parked{sid: m.sid, tr: m.tr, busy: m.busy, cancelling: m.cancelling, unprompted: m.unprompted, turnFailed: m.turnFailed, wokenBusy: m.wokenBusy,
		busySince: m.busySince, streamed: m.streamed, subs: m.subState, running: m.running, sess: m.sess}
	m.parents = append(m.parents, p)
	m.sid = msg.sid
	// The side thread shows the conversation it starts with.
	m.tr = transcript{entries: slices.Clone(p.tr.entries), usage: p.tr.usage}
	m.tr.settle()
	m.busy, m.cancelling, m.unprompted, m.turnFailed, m.wokenBusy = false, false, false, false, false
	m.lastDone = time.Time{}
	m.dropSuggestion(false)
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
		return m.joinMain(keep)
	case !m.sess.joinOK:
		m.note("this agent cannot join a side thread")
		return nil
	case m.busy:
		m.note("the side thread is working; join when the turn ends")
		return nil
	}
	m.sess.working = "joining"
	return m.joinCall(m.sid, m.parents[len(m.parents)-1].sid, keep)
}

// joinCall asks the agent for the fork's note in the parent's conversation,
// then ends the fork's session: a joined fork is done (its files are kept, so
// -resume can continue it).
func (m *model) joinCall(fork, parent acp.SessionId, keep string) tea.Cmd {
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
		msg := joinMsg{fork: fork, r: r, err: err}
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, msg.closeErr = m.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: fork})
		}
		return msg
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
	ended := fmt.Sprintf("it has ended (-resume %s continues it)", msg.fork)
	if msg.closeErr != nil {
		ended = "ending it failed: " + errText(msg.closeErr)
	}
	if s := m.subByID(msg.fork); s != nil && s.fork {
		s.state, s.joinWait = "joined", false
		m.forgetSteers(s.id)
		if m.viewing == s {
			m.switchTo(nil)
		}
		if msg.r.Skipped != "" {
			m.note(fmt.Sprintf("agent %d joined; %s. Nothing was brought back: %s", s.n, ended, msg.r.Skipped))
		} else {
			m.note(fmt.Sprintf("agent %d joined; %s. Its note (%s) is in this conversation for your next message:\n%s", s.n, ended, costText(msg.r.Cost), msg.r.Summary))
		}
		return nil
	}
	if msg.fork != m.sid || len(m.parents) == 0 {
		return nil
	}
	p := m.parents[len(m.parents)-1]
	m.parents = m.parents[:len(m.parents)-1]
	m.sid, m.tr = p.sid, p.tr
	m.busy, m.cancelling, m.unprompted, m.turnFailed, m.wokenBusy = p.busy, p.cancelling, p.unprompted, p.turnFailed, p.wokenBusy
	m.dropSuggestion(false)
	m.busySince, m.streamed = p.busySince, p.streamed
	m.subState, m.running, m.sess = p.subs, p.running, p.sess
	m.lastDone = time.Time{}
	m.switchTo(m.viewing)
	kept := fmt.Sprintf("side thread %s %s", msg.fork, ended)
	switch {
	case msg.r.Skipped != "":
		m.note(fmt.Sprintf("back in %s; %s. Nothing was brought back: %s", p.sid, kept, msg.r.Skipped))
	case msg.r.Delivered == "steer":
		m.note(fmt.Sprintf("back in %s; %s. Its note (%s) went to the running turn as a steer:\n%s", p.sid, kept, costText(msg.r.Cost), msg.r.Summary))
	default:
		m.note(fmt.Sprintf("back in %s; %s. Its note (%s) is in this conversation for your next message:\n%s", p.sid, kept, costText(msg.r.Cost), msg.r.Summary))
	}
	if !m.busy && !m.subRunning() {
		return nil
	}
	return m.workTicker()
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
			s := &sub{n: nextNumber(p.subs.subs, 0), id: msg.sid, state: "running", since: time.Now()}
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
	gone := p.sid
	m.permDrop(func(sid acp.SessionId) bool { return sid == gone }) // the turn that asked is over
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

// forkAsSub adds the fork to the sub-agents and starts it on the message,
// leaving the session on screen as it is.
func (m *model) forkAsSub(msg forkMsg) tea.Cmd {
	s := &sub{n: nextNumber(m.subs, msg.number), id: msg.sid, task: "fork: " + msg.prompt, state: "done", announced: true, fork: true}
	s.tr = transcript{entries: slices.Clone(m.tr.entries), usage: m.tr.usage}
	s.tr.settle()
	m.subs = append(m.subs, s)
	note := fmt.Sprintf("agent %d started: forked from this conversation (/agents %d to watch it, /join there brings a note back)", s.n, s.n)
	if msg.busy {
		note += "; this session is working, so the fork starts from its last completed step"
	}
	m.note(note)
	if msg.prompt == "" {
		return nil
	}
	s.state, s.pending = "running", s.pending+1
	s.since = time.Now()
	s.tr.add(entry{kind: kindUser, text: msg.prompt})
	return tea.Batch(m.promptCmd(s.id, msg.prompt, false, ""), m.workTicker())
}

// joinSub runs /join for a fork that is a sub-agent: the agent writes a note
// of it into the session it was forked from, the fork ends, and main is
// shown. A fork that is working joins when its turn ends.
func (m *model) joinSub(s *sub, keep string) tea.Cmd {
	switch {
	case !s.fork:
		m.note("this agent was not made with /fork")
		return nil
	case !m.sess.joinOK:
		m.note("this agent cannot join a side thread")
		return nil
	case s.over():
		m.note(fmt.Sprintf("agent %d has ended already", s.n))
		return nil
	case m.sess.working == "joining":
		m.note("a join is under way")
		return nil
	case s.state == "running":
		s.joinWait, s.joinKeep, s.joinSeq = true, keep, m.nextSeq()
		m.note(fmt.Sprintf("agent %d is working: it joins when its turn ends (↑ takes the /join back)", s.n))
		m.layout()
		return nil
	}
	m.sess.working = "joining"
	m.note(fmt.Sprintf("joining agent %d: writing its note…", s.n))
	return m.joinCall(s.id, m.sid, keep)
}

// forkEndedMsg says the fork /quit ended has closed.
type forkEndedMsg struct {
	fork acp.SessionId
	err  error
}

// quitSub runs /quit with a sub-agent on screen: it does not quit the
// program. A fork ends without bringing anything back (its turn, if any, is
// stopped) and main is shown; any other sub-agent belongs to main's work, so
// /quit only says how to leave it.
func (m *model) quitSub(s *sub) tea.Cmd {
	if !s.fork {
		m.note("/quit quits from main: /main goes back to it")
		return nil
	}
	if s.over() {
		m.switchTo(nil)
		return nil
	}
	running := s.state == "running"
	s.state, s.joinWait = "ended", false
	m.forgetSteers(s.id)
	m.switchTo(nil)
	m.note(fmt.Sprintf("agent %d ended without bringing a note back (-resume %s continues it); /quit here quits studio-agent", s.n, s.id))
	m.layout()
	id := s.id
	return func() tea.Msg {
		if running {
			_ = m.conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id})
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := m.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: id})
		return forkEndedMsg{id, err}
	}
}

// joinMain runs /join in the main session: with one fork that has not joined
// among the sub-agents, it joins that one.
func (m *model) joinMain(keep string) tea.Cmd {
	var open []*sub
	for _, s := range m.subs {
		if s.fork && !s.over() {
			open = append(open, s)
		}
	}
	switch len(open) {
	case 0:
		m.note("there is no fork to join: /join works in a session made with /fork, or with a fork among the agents")
		return nil
	case 1:
		return m.joinSub(open[0], keep)
	}
	m.note(fmt.Sprintf("%d forks are open: open one with /agents N and /join there", len(open)))
	return nil
}

// refusedWhileWorking says whether the agent refused a fork only because the
// session is working: it is mid-command, or has not saved yet. Asking again
// when the turn ends works.
func refusedWhileWorking(err error) bool {
	t := errText(err)
	return strings.Contains(t, "fork it ") || strings.Contains(t, "has not been saved yet")
}
