package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// Sub-agents run as sessions of their own. The TUI asks for them at
// initialize (clientCapabilities._meta.subSessions); an agent that does not
// name `_studio-agent/subs` in its reply's _meta gets none of this.

const (
	subsMethod      = "_studio-agent/subs"
	mainPlaceholder = "Message (enter sends, alt+enter adds a line)"
)

// agentListsSubs says whether the agent declared the method that lists sub-agents.
func agentListsSubs(r acp.InitializeResponse) bool {
	raw, ok := r.Meta["subs"]
	if !ok {
		raw, ok = r.AgentCapabilities.Meta["subs"]
	}
	var name string
	return ok && json.Unmarshal(raw, &name) == nil && name == subsMethod
}

// sub is one sub-agent of the session, with a transcript of its own.
type sub struct {
	n     int  // the agent's number for it; only a locally guessed one is corrected, once
	local bool // n was guessed here, not given by the agent
	id    acp.SessionId
	task  string
	state string // running, done, failed, cancelled
	turns int
	cost  float64
	tr    transcript
	// announced is set once the start line is in main's transcript.
	announced bool
	// ended is set once the end line of the parent's turn is in main's transcript.
	ended bool
	// pending is the prompts (not steers) the TUI sent that have not returned.
	// While it is above zero the sub-agent is running, whatever a poll says.
	pending int
	// settling is set when our turn ended: a poll issued before may still say running.
	settling bool
	// fork is set for a sub-agent made with /fork.
	fork bool
	// since and streamed drive its "13s · ↓ 411 tokens" readout, as
	// busySince and streamed do main's: when its turn began (zero when not
	// seen) and the bytes of reply and reasoning streamed in since.
	since    time.Time
	streamed int
	// joinWait is set by /join while the fork works: it joins, bringing
	// joinKeep, when its turn ends.
	joinWait bool
	joinKeep string
	joinSeq  int // its place among what is queued
}

// over says whether /join or /quit ended the fork: nothing changes its state
// after that.
func (s *sub) over() bool { return s.state == "joined" || s.state == "ended" }

// subState is the model's part that concerns sub-agents.
type subState struct {
	subsOn     bool
	subs       []*sub
	viewing    *sub // nil: main is on screen
	agentsOpen bool
	agentsPick int
	// jobs is every job of the session, from an agent that describes them;
	// they follow the sub-agents in the list and enter opens jobView.
	jobs    []jobDetail
	jobView *jobView
	// mainReady is set when main's turn ended while a sub-agent was on screen.
	mainReady bool
}

type (
	subsMsg struct{ list []subJSON }
	// subTurnDoneMsg ends a prompt sent to a sub-agent.
	subTurnDoneMsg struct {
		sid  acp.SessionId
		stop acp.StopReason
		err  error
	}
)

type subJSON struct {
	SessionId string  `json:"sessionId"`
	Task      string  `json:"task"`
	State     string  `json:"state"`
	Turns     int     `json:"turns"`
	CostUSD   float64 `json:"costUSD"`
	Fork      bool    `json:"fork"`
	Number    int     `json:"number"`
}

// cur is the transcript on screen.
func (m *model) cur() *transcript {
	if m.viewing != nil {
		return &m.viewing.tr
	}
	return &m.tr
}

// nextNumber is the number for a new agent: the one the agent gave (it keeps
// them across its own restarts), else one above every number seen. Numbers of
// ended agents stay taken.
func nextNumber(subs []*sub, given int) int {
	if given > 0 {
		return given
	}
	n := 0
	for _, s := range subs {
		n = max(n, s.n)
	}
	return n + 1
}

// subByNumber is the agent called "agent n", nil when there is none.
func (m *model) subByNumber(n int) *sub {
	for _, s := range m.subs {
		if s.n == n {
			return s
		}
	}
	return nil
}

func (m *model) subByID(id acp.SessionId) *sub {
	for _, s := range m.subs {
		if s.id == id {
			return s
		}
	}
	return nil
}

// subFor is the sub-agent an update belongs to, nil for the main session. An
// update under an id that is neither starts a sub-agent's transcript.
func (m *model) subFor(id acp.SessionId) *sub {
	if !m.subsOn || id == "" || id == m.sid || m.sid == "" {
		return nil
	}
	if s := m.subByID(id); s != nil {
		return s
	}
	s := &sub{n: nextNumber(m.subs, 0), local: true, id: id, state: "running"}
	m.subs = append(m.subs, s)
	return s
}

func (m *model) fetchSubs() tea.Cmd {
	if !m.subsOn {
		return nil
	}
	sid := m.sid
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		raw, err := m.conn.CallExtension(ctx, subsMethod, map[string]any{"sessionId": sid})
		var r struct {
			Subs []subJSON `json:"subs"`
		}
		if err != nil || json.Unmarshal(raw, &r) != nil {
			return nil
		}
		return subsMsg{r.Subs}
	}
}

func endWord(state string) string {
	switch state {
	case "cancelled":
		return "stopped"
	case "failed":
		return "failed"
	}
	return "done"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// applySubs takes the agent's list in, and marks each start and end in main's
// transcript. It returns the tick of the readout when a sub-agent started
// running.
func (m *model) applySubs(list []subJSON) tea.Cmd {
	var tick tea.Cmd
	// First correct every guessed number, so a collision is judged against
	// the agent's numbers and not against other guesses.
	for _, j := range list {
		if s := m.subByID(acp.SessionId(j.SessionId)); s != nil && s.local && j.Number > 0 {
			s.n = j.Number
			s.local = false
		}
	}
	for _, j := range list {
		s := m.subByID(acp.SessionId(j.SessionId))
		if s == nil {
			s = &sub{n: nextNumber(m.subs, j.Number), id: acp.SessionId(j.SessionId), state: "running", since: time.Now()}
			m.subs = append(m.subs, s)
			tick = m.workTicker()
		}
		if j.Task != "" {
			s.task = j.Task
		}
		// A fork made before this program started is known only from here.
		s.fork = s.fork || j.Fork
		if !s.announced {
			s.announced = true
			m.tr.add(entry{kind: kindNote, text: fmt.Sprintf("agent %d started: %s", s.n, oneLine(s.task))})
		}
		s.turns, s.cost = j.Turns, j.CostUSD
		if s.pending > 0 || s.over() {
			continue // our own turn is still running (a poll may predate it), or it has ended
		}
		if s.settling {
			if j.State == "running" {
				continue
			}
			s.settling = false
		}
		wasRunning := s.state == "running"
		s.state = j.State
		if !wasRunning && j.State == "running" {
			s.since, s.streamed = time.Now(), 0
			tick = m.workTicker()
		}
		if wasRunning && j.State != "running" && !s.ended {
			s.ended = true
			m.endLine(s)
		}
	}
	m.layout()
	return tick
}

// subRunning says a sub-agent is running, so the readout keeps ticking for
// when it is on screen.
func (m *model) subRunning() bool {
	for _, s := range m.subs {
		if s.state == "running" {
			return true
		}
	}
	return false
}

// endLine marks a sub-agent's end in main's transcript.
func (m *model) endLine(s *sub) {
	m.tr.add(entry{kind: kindNote, text: fmt.Sprintf("agent %d %s · %d %s · %s",
		s.n, endWord(s.state), s.turns, plural(s.turns, "turn", "turns"), costText(s.cost))})
}

// turnEnded takes the end of a turn the TUI started in a sub-agent, and runs
// the /join that waited for it.
func (m *model) turnEnded(msg subTurnDoneMsg) tea.Cmd {
	s := m.subByID(msg.sid)
	if s == nil {
		return nil
	}
	if s.pending > 0 {
		s.pending--
	}
	if msg.err != nil {
		s.tr.add(entry{kind: kindError, text: errText(msg.err)})
	}
	if s.pending == 0 && !s.over() {
		switch {
		case msg.err != nil:
			s.state = "failed"
		case msg.stop == acp.StopReasonCancelled:
			s.state = "cancelled"
		default:
			s.state = "done"
		}
		s.settling = true
	}
	if m.viewing == s {
		m.refresh()
	}
	m.layout()
	if s.pending == 0 && s.joinWait {
		s.joinWait = false
		if msg.stop == acp.StopReasonCancelled && msg.err == nil {
			// Stopped by hand: whether to join still is the user's call.
			text := strings.TrimSpace("/join " + s.joinKeep)
			if m.viewing == s && m.input.Value() == "" {
				m.input.SetValue(text)
				m.input.CursorEnd()
				m.note(fmt.Sprintf("agent %d stopped; the queued /join is back in the input (enter joins)", s.n))
			} else {
				m.note(fmt.Sprintf("agent %d stopped; the queued /join did not run", s.n))
			}
			return nil
		}
		return m.joinSub(s, s.joinKeep)
	}
	return nil
}

func oneLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}

func cut(s string, n int) string {
	r := []rune(oneLine(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:max(n-1, 0)]) + "…"
}

// agentsLine is the line under the input box naming the running sub-agents.
func (m *model) agentsLine() string {
	if m.perm != nil || m.quitAsk != nil {
		return ""
	}
	var run []*sub
	for _, s := range m.subs {
		if s.state == "running" {
			run = append(run, s)
		}
	}
	if len(run) == 0 {
		return ""
	}
	per := max((m.width-10*len(run))/len(run), 10)
	parts := make([]string, len(run))
	for i, s := range run {
		parts[i] = fmt.Sprintf("agent %d: %s", s.n, cut(s.task, per))
	}
	return dim.MaxWidth(max(m.width, 1)).Render(strings.Join(parts, " · "))
}

func (m *model) agentsListHeight() int {
	if !m.agentsOpen {
		return 0
	}
	if m.jobs != nil {
		return len(m.subs) + 1 + len(m.jobs)
	}
	return len(m.subs) + 1 + len(m.running)
}

// agentsPicks is how many lines of the list can be chosen: main, the
// sub-agents and the jobs the agent described.
func (m *model) agentsPicks() int { return 1 + len(m.subs) + len(m.jobs) }

func (m *model) agentsListView() string {
	if !m.agentsOpen {
		return ""
	}
	lines := []string{"main"}
	for _, s := range m.subs {
		lines = append(lines, fmt.Sprintf("agent %d · %s · %d %s · %s · %s",
			s.n, s.state, s.turns, plural(s.turns, "turn", "turns"), costText(s.cost), oneLine(s.task)))
	}
	for _, j := range m.jobs {
		lines = append(lines, j.listLine())
	}
	picks := len(lines)
	if m.jobs == nil {
		lines = append(lines, m.running...) // an older agent: jobs are listed, not chosen
	}
	for i, l := range lines {
		l = lipglossMax(l, m.width)
		if i == m.agentsPick && i < picks {
			lines[i] = statusSt.Render(l)
		} else {
			lines[i] = dim.Render(l)
		}
	}
	return "\n" + strings.Join(lines, "\n")
}

func lipglossMax(s string, w int) string { return dim.MaxWidth(max(w-2, 20)).Render(s) }

// switchTo puts a sub-agent (or, with nil, main) on screen.
func (m *model) switchTo(s *sub) {
	m.viewing, m.agentsOpen = s, false
	if s == nil {
		m.mainReady = false
		m.input.Placeholder = m.mainPlaceholder()
	} else {
		m.input.Placeholder = fmt.Sprintf("Message agent %d (enter %s)", s.n, "steers it while it runs, else starts a new turn")
	}
	m.layout()
	m.vp.GotoBottom()
}

// pickOf is the place of a sub-agent in the list: main is 0.
func (m *model) pickOf(s *sub) int {
	for i, x := range m.subs {
		if x == s {
			return i + 1
		}
	}
	return 0
}

// openAgents opens the list of agents and jobs, if there is anything but main
// to show. It says whether it did.
func (m *model) openAgents() bool {
	if (!m.subsOn || len(m.subs) == 0) && len(m.running) == 0 && len(m.jobs) == 0 {
		return false
	}
	m.agentsOpen, m.agentsPick = true, 0
	if m.viewing != nil {
		m.agentsPick = m.pickOf(m.viewing)
	}
	m.layout()
	return true
}

// agentsCommand handles /agents, /agents <n>, /agents main and /main.
func (m *model) agentsCommand(arg string, isMain bool) {
	if !m.subsOn || len(m.subs) == 0 {
		m.note("no sub-agents in this session")
		return
	}
	switch {
	case isMain || arg == "main":
		m.switchTo(nil)
	case arg == "":
		m.agentsOpen, m.agentsPick = true, 0
		if m.viewing != nil {
			m.agentsPick = m.pickOf(m.viewing)
		}
		m.layout()
	default:
		var n int
		var sb *sub
		if _, err := fmt.Sscanf(arg, "%d", &n); err != nil || n < 1 {
			sb = nil
		} else {
			sb = m.subByNumber(n)
		}
		if sb == nil {
			m.note("no agent " + arg + " (/agents lists them)")
			return
		}
		m.switchTo(sb)
	}
}

// agentsKey handles keys while the list is open.
func (m *model) agentsKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "up":
		if m.agentsPick == 0 {
			m.agentsOpen = false // up from the top goes back to the input
			m.layout()
			return m, nil
		}
		m.agentsPick--
	case "down":
		m.agentsPick = min(m.agentsPick+1, m.agentsPicks()-1)
	case "enter", "right":
		switch p := m.agentsPick; {
		case p == 0:
			m.switchTo(nil)
		case p <= len(m.subs):
			m.switchTo(m.subs[p-1])
		case p-1-len(m.subs) < len(m.jobs):
			return m, m.openJob(m.jobs[p-1-len(m.subs)].ID)
		}
		return m, nil
	case "esc":
		m.agentsOpen = false
		m.layout()
	}
	return m, nil
}

// cancelSub stops the sub-agent on screen.
func (m *model) cancelSub() {
	sb := m.viewing
	if sb == nil || sb.state != "running" {
		return
	}
	go func() { _ = m.conn.Cancel(context.Background(), acp.CancelNotification{SessionId: sb.id}) }()
}
