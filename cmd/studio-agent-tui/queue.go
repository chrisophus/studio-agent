package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"
)

// queueState is what waits to happen: messages sent to a working session
// that its model has not read yet (steers), and the /join and /fork that wait
// for a turn to end. They show above the input; up takes the newest back.
type queueState struct {
	// unsteerOK says the agent declares "unsteer": a steer can be taken back
	// until it says the model has it. Without it a steer is past recall once
	// sent, and is shown in the conversation at once.
	unsteerOK bool
	steers    []*pendingSteer
	// seq orders everything queued, so up takes back the newest.
	seq int
}

// pendingSteer is a steer the agent holds for its next model call.
type pendingSteer struct {
	seq    int
	sid    acp.SessionId
	id     string
	text   string
	taking bool // an unsteer is under way
}

type (
	// statusMsg is the agent saying what it does between model calls
	// ("compacting context"), or "" when that ends.
	statusMsg struct {
		sid    acp.SessionId
		status string
	}
	// steeredMsg is the agent saying its model has these steers.
	steeredMsg struct {
		sid acp.SessionId
		ids []string
	}
	// takeBackMsg is the agent's answer to taking messages back: which it
	// gave back (the others its model has read).
	takeBackMsg struct {
		steers  []*pendingSteer
		removed []bool
		err     error
	}
	// steerAcceptedMsg is the agent's answer to a steer it queued for the
	// running turn. Nothing on screen changes; tests wait for it.
	steerAcceptedMsg struct{}
	// steerFailedMsg is a steer the agent refused.
	steerFailedMsg struct {
		id  string
		err error
	}
)

func (m *model) nextSeq() int {
	m.queue.seq++
	return m.queue.seq
}

// queuedItem is one line of what waits, as the queue line and up see it.
type queuedItem struct {
	seq   int
	label string
	steer *pendingSteer  // set for a message
	take  func() tea.Cmd // takes a command (/join, /fork) off the queue
}

// queuedHere is what waits for the session on screen, oldest first. In main
// that includes a /join waiting on any fork, since /join there joins it.
func (m *model) queuedHere() []queuedItem {
	var items []queuedItem
	here := m.sid
	if m.viewing != nil {
		here = m.viewing.id
	}
	for _, p := range m.queue.steers {
		if p.sid == here {
			items = append(items, queuedItem{seq: p.seq, label: oneLine(p.text), steer: p})
		}
	}
	for _, s := range m.subs {
		if s.joinWait && (m.viewing == nil || m.viewing == s) {
			label := "/join"
			if m.viewing == nil {
				label = fmt.Sprintf("/join agent %d", s.n)
			}
			items = append(items, queuedItem{seq: s.joinSeq, label: label, take: func() tea.Cmd {
				s.joinWait = false
				m.putBack(strings.TrimSpace("/join " + s.joinKeep))
				return nil
			}})
		}
	}
	if q := m.queuedFork; q != nil && m.viewing == nil {
		items = append(items, queuedItem{seq: q.seq, label: "/fork", take: func() tea.Cmd {
			m.queuedFork = nil
			m.putBack(strings.TrimSpace("/fork " + q.prompt))
			return nil
		}})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].seq < items[j].seq })
	return items
}

// maxQueueLines is how many queued items show above the input; older ones
// are counted on one line.
const maxQueueLines = 4

// queueLine shows what waits above the input, one item a line, oldest first;
// "" when nothing does.
func (m *model) queueLine() string {
	items := m.queuedHere()
	if len(items) == 0 || m.perm != nil || m.quitAsk != nil {
		return ""
	}
	var lines []string
	if n := len(items) - maxQueueLines; n > 0 {
		lines = append(lines, fmt.Sprintf("queued: %d more before these", n))
		items = items[n:]
	}
	for i, it := range items {
		l := "queued: " + it.label
		if i == len(items)-1 {
			l = "queued: " + it.label + "  (↑ to edit)"
		}
		lines = append(lines, l)
	}
	sty := dim.MaxWidth(max(m.width, 1))
	for i, l := range lines {
		lines[i] = sty.Render(l)
	}
	return strings.Join(lines, "\n")
}

// queueHeight is the rows queueLine takes.
func (m *model) queueHeight() int {
	if l := m.queueLine(); l != "" {
		return strings.Count(l, "\n") + 1
	}
	return 0
}

// takeQueued is up with something queued, as in Claude Code: every message
// waiting here comes back into the input together, one a line, above what
// is typed there already. With no message waiting it takes the newest /join
// or /fork. It says false when nothing waits here.
func (m *model) takeQueued() (bool, tea.Cmd) {
	items := m.queuedHere()
	if len(items) == 0 {
		return false, nil
	}
	if cmd := m.takeSteers(); cmd != nil {
		return true, cmd
	}
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].take != nil {
			cmd := items[i].take()
			m.layout()
			return true, cmd
		}
	}
	return true, nil // only messages already being taken back
}

// takeSteers asks the agent for every message queued here that its model has
// not read; nil when there is none to ask for.
func (m *model) takeSteers() tea.Cmd {
	var ps []*pendingSteer
	for _, it := range m.queuedHere() {
		if it.steer != nil && !it.steer.taking {
			it.steer.taking = true
			ps = append(ps, it.steer)
		}
	}
	if len(ps) == 0 {
		return nil
	}
	return func() tea.Msg {
		out := takeBackMsg{steers: ps, removed: make([]bool, len(ps))}
		for i, p := range ps {
			raw, err := m.conn.CallExtension(context.Background(), "_studio-agent/unsteer", map[string]any{"sessionId": p.sid, "steerId": p.id})
			var r struct {
				Removed bool `json:"removed"`
			}
			if err == nil {
				err = json.Unmarshal(raw, &r)
			}
			if err != nil && out.err == nil {
				out.err = err
			}
			out.removed[i] = r.Removed
		}
		return out
	}
}

// putBack puts taken-back text in the input, or says where it went when the
// input has something in it already.
func (m *model) putBack(text string) {
	if m.input.Value() == "" {
		m.input.SetValue(text)
		m.input.CursorEnd()
		return
	}
	m.note("taken back: " + text)
}

// steerByID finds a pending steer, with its place in the list.
func (m *model) steerByID(id string) (int, *pendingSteer) {
	for i, p := range m.queue.steers {
		if p.id == id {
			return i, p
		}
	}
	return -1, nil
}

func (m *model) dropSteer(i int) {
	m.queue.steers = append(m.queue.steers[:i:i], m.queue.steers[i+1:]...)
}

// takeBackDone puts the messages the agent gave back into the input, in the
// order they were sent, above what is typed there.
func (m *model) takeBackDone(msg takeBackMsg) {
	var texts []string
	late := 0
	for i, p := range msg.steers {
		p.taking = false
		j, still := m.steerByID(p.id)
		if !msg.removed[i] {
			if still == nil || msg.err == nil {
				late++
			}
			continue
		}
		if still != nil {
			m.dropSteer(j)
		}
		texts = append(texts, p.text)
	}
	if len(texts) > 0 {
		if cur := m.input.Value(); cur != "" {
			texts = append(texts, cur)
		}
		m.input.SetValue(strings.Join(texts, "\n"))
		m.input.CursorEnd()
	}
	switch {
	case msg.err != nil:
		m.note("could not take every message back: " + errText(msg.err))
	case late == 1 && len(msg.steers) == 1:
		m.note("too late to take that back: the agent has read it")
	case late > 0:
		m.note(fmt.Sprintf("%d of the messages were read already; the rest are back in the input", late))
	}
	m.layout()
}

// steered moves steers the model has read into the conversation they went
// to, where they now belong.
func (m *model) steered(msg steeredMsg) {
	here := false
	for _, id := range msg.ids {
		i, p := m.steerByID(id)
		if p == nil {
			continue
		}
		m.dropSteer(i)
		if tr := m.transcriptOf(p.sid); tr != nil {
			tr.add(entry{kind: kindUser, text: p.text + "  (steer)", steer: true})
			here = here || tr == m.cur()
		}
	}
	m.refresh()
	if here { // the user's own message leaves the queue: show where it went
		m.vp.GotoBottom()
	}
	m.layout()
}

func (m *model) steerFailed(msg steerFailedMsg) {
	if i, p := m.steerByID(msg.id); p != nil {
		m.dropSteer(i)
		if tr := m.transcriptOf(p.sid); tr != nil {
			tr.add(entry{kind: kindError, text: "this message was not sent: " + p.text + " (" + errText(msg.err) + ")"})
		}
		m.refresh()
		m.layout()
	}
}

// transcriptOf is the conversation of a session, on screen or not.
func (m *model) transcriptOf(sid acp.SessionId) *transcript {
	if sid == m.sid {
		return &m.tr
	}
	if s := m.subByID(sid); s != nil {
		return &s.tr
	}
	if p := m.parkedByID(sid); p != nil {
		return &p.tr
	}
	return nil
}

// forgetSteers drops what was queued for a session that has ended.
func (m *model) forgetSteers(sid acp.SessionId) {
	kept := m.queue.steers[:0]
	for _, p := range m.queue.steers {
		if p.sid != sid {
			kept = append(kept, p)
		}
	}
	m.queue.steers = kept
}

// queueSteer records a steer the user may take back and returns its id; ""
// when it is no steer or the agent cannot give one back.
func (m *model) queueSteer(sid acp.SessionId, text string, steer bool) string {
	if !steer || !m.queue.unsteerOK {
		return ""
	}
	seq := m.nextSeq()
	p := &pendingSteer{seq: seq, sid: sid, id: fmt.Sprintf("tui-%d", seq), text: text}
	m.queue.steers = append(m.queue.steers, p)
	return p.id
}
