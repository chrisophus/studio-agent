package acpserver

import (
	"context"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// A sub-agent runs inside the agent's process as a session of its own. When
// the driver asked for it (initialize, _meta.subSessions) the server keeps
// each one in its session map under its own id while the parent is open, so
// the driver can watch, steer and continue it.

// subInfo is one sub-agent of an open session.
type subInfo struct {
	id        acp.SessionId
	parent    acp.SessionId
	parentDir string
	task      string
	tier      string
	started   time.Time
	// fork is set for a fork listed here: the driver can join it.
	fork bool
	// number names it among its parent's agents; never reused, not after the
	// agent restarts either.
	number int

	mu sync.Mutex
	// stopped is set when the driver cancelled the turn the parent started.
	stopped bool
	state   string
	turns   int
	cost    float64
}

func (i *subInfo) setState(st string) {
	i.mu.Lock()
	i.state = st
	i.mu.Unlock()
}

// watch wraps a Usage callback to keep the turns and cost the list shows.
func (i *subInfo) watch(next func(agent.SessionUsage)) func(agent.SessionUsage) {
	return func(u agent.SessionUsage) {
		i.mu.Lock()
		i.turns, i.cost = u.Turns, u.Cost
		i.mu.Unlock()
		if next != nil {
			next(u)
		}
	}
}

// finish records how a turn ended.
func (i *subInfo) finish(stop string, err error) {
	st := "done"
	switch {
	case err != nil:
		st = "failed"
	case stop == "cancelled":
		st = "cancelled"
	case stop != llm.StopEnd:
		st = "failed"
	}
	i.setState(st)
}

type subJSON struct {
	SessionId string  `json:"sessionId"`
	Task      string  `json:"task"`
	Tier      string  `json:"tier"`
	State     string  `json:"state"`
	Turns     int     `json:"turns"`
	CostUSD   float64 `json:"costUSD"`
	StartedAt string  `json:"startedAt"`
	// Fork says the sub-agent is a fork, which the driver can join.
	Fork bool `json:"fork,omitempty"`
	// Number is the agent number among the session's agents: taken once, for good.
	Number int `json:"number,omitempty"`
}

func (s *server) listSubs(parent acp.SessionId) []subJSON {
	s.mu.Lock()
	infos := append([]*subInfo(nil), s.subs[parent]...)
	s.mu.Unlock()
	out := []subJSON{}
	for _, i := range infos {
		i.mu.Lock()
		out = append(out, subJSON{string(i.id), i.task, i.tier, i.state, i.turns, i.cost, i.started.UTC().Format(time.RFC3339), i.fork, i.number})
		i.mu.Unlock()
	}
	return out
}

// nextSubNumber gives the next agent number of the parent session whose
// directory is dir, and records it in that session's event log. The first call
// in a process starts from the log, so a restart goes on where it stopped. s.mu
// is held.
func (s *server) nextSubNumber(parent acp.SessionId, dir, id string) int {
	n, ok := s.subSeq[parent]
	if !ok {
		n = agent.LastSubNumber(dir)
	}
	n++
	s.subSeq[parent] = n
	_ = agent.RecordSubNumber(dir, id, n)
	return n
}

// attach makes sess tell the server of its sub-agents, when the driver asked.
func (s *server) attach(sess *agent.Session) {
	s.mu.Lock()
	on := s.subSessions
	s.mu.Unlock()
	sess.SetPeers(peerHost{s})
	if on {
		sess.SetSubHost(subHost{s})
	}
}

// dropSubs stops and forgets the sub-agents of a session that was closed or
// deleted. A turn continued in a sub-agent may still be running: like
// CloseSession does for the parent, each one is cancelled and waited for
// (idle) before it is removed and closed. s.mu is not held while waiting.
func (s *server) dropSubs(ctx context.Context, parent acp.SessionId) {
	s.mu.Lock()
	infos := s.subs[parent]
	delete(s.subs, parent)
	s.mu.Unlock()
	for _, i := range infos {
		release, err := s.idle(ctx, i.id)
		s.mu.Lock()
		sess := s.sessions[i.id]
		delete(s.sessions, i.id)
		delete(s.subOf, i.id)
		delete(s.prompted, i.id)
		s.mu.Unlock()
		if err != nil {
			// The request ended first; leave the turn cancelled and drop the session.
			s.mu.Lock()
			cancel := s.cancels[i.id]
			s.mu.Unlock()
			if cancel != nil {
				cancel()
			}
			continue
		}
		if sess != nil {
			sess.Close()
		}
		release()
	}
}

// forgetSub removes a sub-agent that was closed or deleted by its own id from
// the lists, so it is no longer listed or treated as registered.
func (s *server) forgetSub(id acp.SessionId) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info := s.subOf[id]
	if info == nil {
		return
	}
	delete(s.subOf, id)
	delete(s.prompted, id)
	kept := s.subs[info.parent][:0:0]
	for _, i := range s.subs[info.parent] {
		if i != info {
			kept = append(kept, i)
		}
	}
	s.subs[info.parent] = kept
}

type subHost struct{ s *server }

// SubStart registers a sub-agent before its first turn and returns what that
// turn runs with.
func (h subHost) SubStart(ctx context.Context, parent, sub *agent.Session, task, tier string) (context.Context, agent.Events, func(string, string, error) bool) {
	s := h.s
	id := acp.SessionId(sub.Meta.ID)
	if len(task) > 200 {
		task = agent.CutBytes(task, 200)
	}
	info := &subInfo{id: id, parent: acp.SessionId(parent.Meta.ID), parentDir: parent.Dir, task: task, tier: tier, started: time.Now(), state: "running"}
	pctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.sessions[info.parent] == nil {
		// The parent was closed or deleted while this sub-agent started:
		// dropSubs may have run already, so register nothing and stop the turn.
		s.mu.Unlock()
		cancel()
		return pctx, agent.Events{}, func(string, string, error) bool { return false }
	}
	s.sessions[id] = sub
	s.held(id)
	info.number = s.nextSubNumber(info.parent, parent.Dir, string(id))
	s.subOf[id] = info
	s.subs[info.parent] = append(s.subs[info.parent], info)
	s.busy[id] = true
	s.cancels[id] = cancel
	s.prompted[id] = true
	s.mu.Unlock()
	ev := s.eventsFor(pctx, id, sub, time.Time{}, false)
	ev.Usage = info.watch(ev.Usage)
	return pctx, ev, func(text, stop string, err error) bool {
		info.finish(stop, err)
		s.open.clear(id)
		s.mu.Lock()
		// Recorded before busy clears, so a `send` waiting on this turn reads it.
		s.replies[id] = reply{text, stop, err}
		delete(s.busy, id)
		delete(s.cancels, id)
		adopted := s.adopted[id]
		if adopted {
			delete(s.adopted, id)
			delete(s.waking, id)
		}
		s.mu.Unlock()
		if adopted {
			// A client that loaded the sub-agent mid-turn hears of its end.
			s.notifyWoken(id, false)
		}
		info.mu.Lock()
		byDriver := info.stopped && stop == "cancelled"
		info.stopped = false
		info.mu.Unlock()
		cancel()
		return byDriver
	}
}

// registerFork lists a fork as a sub-agent of the session it was copied from,
// when the driver asked for sub-sessions. It is idle until the driver prompts it.
func (s *server) registerFork(parent acp.SessionId, parentDir string, fork *agent.Session, task string) (int, bool) {
	if len(task) > 200 {
		task = agent.CutBytes(task, 200)
	}
	id := acp.SessionId(fork.Meta.ID)
	info := &subInfo{id: id, parent: parent, parentDir: parentDir, task: "fork: " + task, tier: fork.Meta.Tier, started: time.Now(), state: "done", fork: true}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.subSessions || s.sessions[parent] == nil {
		return 0, false
	}
	// A sub-agent has no Confirm handler, so a flagged command must be refused.
	fork.RefuseUnasked()
	info.number = s.nextSubNumber(parent, parentDir, string(id))
	s.subOf[id] = info
	s.subs[parent] = append(s.subs[parent], info)
	s.prompted[id] = true
	return info.number, true
}

// restoreForks lists again, as sub-agents of the session id read from dir, the
// side threads on disk forked from it that were neither joined nor closed, as
// idle forks (state "done") the driver can join. s.mu is held. The forks stay
// on disk until the driver opens one. threads were read before s.mu was taken.
func (s *server) restoreForks(id acp.SessionId, dir string, threads []agent.SideThread) {
	known := map[acp.SessionId]bool{}
	for _, i := range s.subs[id] {
		known[i.id] = true
	}
	var numbers map[string]int
	if len(threads) > 0 {
		numbers = agent.SubNumbers(dir)
	}
	for _, t := range threads {
		fid := acp.SessionId(t.Meta.ID)
		if known[fid] || s.subOf[fid] != nil {
			continue
		}
		task := t.Meta.Title
		if !strings.HasPrefix(task, agent.ForkTitle) {
			task = "fork: " + task
		}
		info := &subInfo{id: fid, parent: id, parentDir: dir, task: agent.CutBytes(task, 200), tier: t.Meta.Tier, started: t.Meta.Created, state: "done", fork: true}
		// The number it had; one made before numbers were recorded gets a new one.
		if info.number = numbers[t.Meta.ID]; info.number == 0 {
			info.number = s.nextSubNumber(id, dir, t.Meta.ID)
		}
		s.subOf[fid] = info
		s.subs[id] = append(s.subs[id], info)
		s.prompted[fid] = true
	}
}
