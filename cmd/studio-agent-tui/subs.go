package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"
)

// Sub-agents run as sessions of their own. The TUI asks for them at
// initialize (clientCapabilities._meta.subSessions); an agent that does not
// name `_studio-agent/subs` in its reply's _meta gets none of this.

const (
	subsMethod      = "_studio-agent/subs"
	mainPlaceholder = "Message (enter sends, shift+enter or alt+enter adds a line)"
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
	// talked is set once the person sends it a message: it is their
	// conversation then, and stays listed, as a fork does.
	talked bool
	// hidden is set once it has finished and main's turn has ended: main has
	// its result, so the agents list leaves it out (tidySubs). /agents <n>
	// still opens it, and it is listed again if it runs again.
	hidden bool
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

// listLine is the sub-agent's line in the agents list. A fork between turns
// is idle, waiting for a message or a /join, not done; and its turn count
// would be its parent's as well, so it has none.
func (s *sub) listLine() string {
	if s.fork {
		state := s.state
		if state == "done" {
			state = "idle, /join brings it back, /quit drops it"
		}
		return fmt.Sprintf("agent %d · %s · %s · %s", s.n, state, costText(s.cost), oneLine(s.task))
	}
	return fmt.Sprintf("agent %d · %s · %d %s · %s · %s",
		s.n, s.state, s.turns, plural(s.turns, "turn", "turns"), costText(s.cost), oneLine(s.task))
}

// subState is the model's part that concerns sub-agents.
type subState struct {
	subsOn     bool
	subs       []*sub
	viewing    *sub // nil: main is on screen
	agentsOpen bool
	agentsPick int
	// jobs is every job of the session, from an agent that describes them;
	// they follow the sub-agents in the list and enter opens jobView.
	jobs []jobDetail
	// jobsRaw is what the agent described; jobs is it without the done jobs
	// (the agent has dealt with them), unless allJobs (/jobs all). finished
	// counts the ones left out.
	jobsRaw  []jobDetail
	allJobs  bool
	finished int
	jobView  *jobView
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
			// One that had finished before this program saw it (an agent
			// kept from an earlier client) is not listed while main is idle.
			s.hidden = j.State != "running" && !m.busy && !j.Fork && !strings.HasPrefix(j.Task, "fork: ")
		}
		if j.State == "running" {
			s.hidden = false
		}
		if j.Task != "" {
			s.task = j.Task
		}
		// A fork made before this program started is known only from here.
		// An agent older than the fork field names it by its task alone,
		// and agents outlive the TUI that started them; a session that is not
		// a fork is refused by the join itself.
		s.fork = s.fork || j.Fork || strings.HasPrefix(j.Task, "fork: ")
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
		return len(m.listed()) + 1 + len(m.jobs) + m.finishedLine()
	}
	return len(m.listed()) + 1 + len(m.running)
}

// finishedLine is 1 when the list ends with the "finished jobs" line.
func (m *model) finishedLine() int {
	if m.finished > 0 {
		return 1
	}
	return 0
}

// setJobs takes the agent's description of its jobs and keeps the ones to
// list. A nil description (an older agent) stays nil.
func (m *model) setJobs(details []jobDetail) {
	m.jobsRaw = details
	m.jobs, m.finished = details, 0
	if details == nil || m.allJobs {
		return
	}
	m.jobs = []jobDetail{}
	for _, d := range details {
		if d.Done {
			m.finished++
		} else {
			m.jobs = append(m.jobs, d)
		}
	}
}

// jobsCommand handles /jobs all and /jobs: show every job, or only those the
// agent has not dealt with.
func (m *model) jobsCommand(arg string) {
	m.allJobs = arg == "all"
	m.setJobs(m.jobsRaw)
	m.agentsPick = min(m.agentsPick, max(m.agentsPicks()-1, 0))
	if !m.agentsOpen && (len(m.jobs) > 0 || m.finished > 0) {
		m.agentsOpen, m.agentsPick = true, 0
	}
	m.layout()
}

// listed is the sub-agents the agents list shows: a fork that /join or /quit
// ended leaves it at once (main's transcript keeps the note, and -resume its
// session), and a finished sub-agent once main's turn ends (tidySubs). Each keeps its number, so agent 2 is still agent 2 when agent 1
// leaves.
func (m *model) listed() []*sub {
	var out []*sub
	for _, s := range m.subs {
		if !s.over() && !s.hidden {
			out = append(out, s)
		}
	}
	return out
}

// tidySubs hides the sub-agents that have finished, at the end of main's
// turn: main has their results, and the list keeps to what is at work. Forks
// and sub-agents the person has messaged stay until they say otherwise; the
// one on screen stays until a later turn's end.
func (m *model) tidySubs() {
	for _, s := range m.subs {
		if s.fork || s.talked || s == m.viewing || s.pending > 0 || s.over() {
			continue
		}
		switch s.state {
		case "done", "failed", "cancelled":
			s.hidden = true
		}
	}
	if m.agentsOpen {
		m.agentsPick = min(m.agentsPick, m.agentsPicks()-1)
	}
}

// pickOf is the line of the agents list a sub-agent is on, main being 0; 0
// for one not listed.
func (m *model) pickOf(sb *sub) int {
	for i, s := range m.listed() {
		if s == sb {
			return i + 1
		}
	}
	return 0
}

// agentsPicks is how many lines of the list can be chosen: main, the
// sub-agents and the jobs the agent described.
func (m *model) agentsPicks() int { return 1 + len(m.listed()) + len(m.jobs) }

func (m *model) agentsListView() string {
	if !m.agentsOpen {
		return ""
	}
	lines := []string{"main"}
	for _, s := range m.listed() {
		lines = append(lines, s.listLine())
	}
	for _, j := range m.jobs {
		lines = append(lines, j.listLine())
	}
	picks := len(lines)
	if m.finished > 0 {
		lines = append(lines, fmt.Sprintf("… %d finished %s (/jobs all)", m.finished, plural(m.finished, "job", "jobs")))
	}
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

// openAgents opens the list of agents and jobs, if there is anything but main
// to show. It says whether it did.
func (m *model) openAgents() bool {
	if (!m.subsOn || len(m.listed()) == 0) && len(m.running) == 0 && len(m.jobs) == 0 && m.finished == 0 {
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
	var n int
	_, nerr := fmt.Sscanf(arg, "%d", &n)
	for _, s := range m.subs {
		if nerr == nil && s.n == n && s.over() {
			m.note(fmt.Sprintf("agent %d has ended (-resume %s continues it)", s.n, s.id))
			return
		}
		if nerr == nil && s.n == n && s.hidden && m.subsOn {
			m.switchTo(s) // finished and left out of the list, but still there
			return
		}
	}
	if !m.subsOn || len(m.listed()) == 0 {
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
		for _, s := range m.listed() {
			if nerr == nil && s.n == n {
				m.switchTo(s)
				return
			}
		}
		m.note("no agent " + arg + " (/agents lists them)")
	}
}

// agentsKey handles keys while the list is open.
func (m *model) agentsKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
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
		listed := m.listed()
		switch p := m.agentsPick; {
		case p == 0:
			m.switchTo(nil)
		case p <= len(listed):
			m.switchTo(listed[p-1])
		case p-1-len(listed) < len(m.jobs):
			return m, m.openJob(m.jobs[p-1-len(listed)].ID)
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
