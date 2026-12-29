package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
)

// errText is what to show for an error from a request to the agent: only the
// message of a JSON-RPC error (not its code or data), anything else as is.
// A spent usage limit shows only its opening sentence, which names the cause;
// the raw API answer follows it in the message.
func errText(err error) string {
	if re, ok := err.(*acp.RequestError); ok && re.Message != "" {
		var d struct {
			Class string `json:"errorClass"`
		}
		if json.Unmarshal(re.Data, &d) == nil && d.Class == "usage_limit" {
			first, _, _ := strings.Cut(re.Message, "\n")
			return first
		}
		return re.Message
	}
	return err.Error()
}

// conn is the part of the ACP connection the program uses.
type conn interface {
	Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error)
	NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error)
	LoadSession(context.Context, acp.LoadSessionRequest) (acp.LoadSessionResponse, error)
	UnstableForkSession(context.Context, acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error)
	ListSessions(context.Context, acp.ListSessionsRequest) (acp.ListSessionsResponse, error)
	Prompt(context.Context, acp.PromptRequest) (acp.PromptResponse, error)
	Cancel(context.Context, acp.CancelNotification) error
	CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error)
	SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error)
	CallExtension(ctx context.Context, method string, params any) (json.RawMessage, error)
}

// options are what the command line chose.
type options struct {
	cwd    string
	resume string // the id of a session to continue
	cwdSet bool   // -C was given
	tier   string
	yolo   bool // -yolo: new sessions run every command without asking
	// mcp are MCP servers (-mcp) sent with every session the program opens; the
	// agent merges them with the config's.
	mcp []config.MCPServer
	// historyFile keeps sent messages between runs; "" keeps them in memory only.
	historyFile string
	// agentErr gives what the agent wrote to stderr, to show with the errors
	// that say it failed; nil or "" shows nothing.
	agentErr func() string
}

// yoloNote says in the conversation that nothing is asked in this session.
const yoloNote = "-yolo: every command runs without asking, destructive ones too; the session keeps this when it is resumed"

// personMeta fills a new session's _meta: someone is typing, so the model is
// told a person is there, and the agent asks before a destructive command
// unless -yolo turned that off.
func (o options) personMeta(meta acp.Meta) {
	confirm := config.ConfirmDestructive
	if o.yolo {
		confirm = agent.ConfirmOff
	}
	meta["confirm"], _ = json.Marshal(confirm)
	meta["mode"], _ = json.Marshal("interactive")
}

type (
	connectedMsg struct {
		sid              acp.SessionId
		cwd              string // a resumed session's own directory
		subs             bool   // the agent lists sub-agents
		opts             []acp.SessionConfigOption
		ctxOK, compactOK bool
		forkOK, joinOK   bool
		undoOK           bool
		suggestOK        bool
		recapOK          bool
		unsteerOK        bool
		err              error
	}
	// backgroundMsg is the answer to ctrl-b: how many commands moved.
	// jobsMsg is the answer to the question of what quitting would stop.
	jobsMsg struct {
		jobs []string
		err  error
	}
	// shellMsg is the end of a command the person typed with "!".
	shellMsg struct {
		sid acp.SessionId
		err error
	}
	backgroundMsg struct {
		count int
		err   error
	}
	turnDoneMsg struct {
		resp acp.PromptResponse
		err  error
		// sid is the session the turn ran in; "" means the one on screen.
		sid acp.SessionId
	}
	// agentGoneMsg says the agent process ended.
	agentGoneMsg struct{}
	// agentStderrMsg carries what the agent wrote to stderr, read off the
	// event loop because it may wait for the last of it.
	agentStderrMsg struct{ text string }
	// detachedMsg says another client attached to the agent, which
	// stops talking to this one.
	detachedMsg struct{}
	// keptMsg is the agent's answer to the request to keep running after
	// the TUI leaves (k in the quit box): its pid, or why not.
	keptMsg struct {
		pid int
		err error
	}
)

// boxBorder is the width of the box's two side borders: a style's Width counts
// them (lipgloss v2), and the boxes are sized by what is inside.
const boxBorder = 2

var (
	dim      = lipgloss.NewStyle().Faint(true)
	italic   = lipgloss.NewStyle().Faint(true).Italic(true)
	userSty  = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	toolSty  = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	okSty    = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	failSty  = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	statusSt = lipgloss.NewStyle().Reverse(true).Bold(true).Padding(0, 1)
	footerSt = lipgloss.NewStyle().Faint(true).Padding(0, 1)
	// The input sits between two plain rules, as in Claude Code's terminal.
	inputSty = lipgloss.NewStyle().Border(lipgloss.NormalBorder(), true, false, true, false).BorderForeground(lipgloss.Color("8"))
	boxSty   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("3")).Padding(0, 1)
	workSty  = lipgloss.NewStyle().Foreground(lipgloss.Color("208")).Bold(true)
)

// workFrames is the glyph before a running turn's line, one a second, so the
// line moves and is seen.
var workFrames = []string{"·", "✢", "✳", "✶", "✻", "✽", "✻", "✶", "✳", "✢"}

// toolTail is how many lines of a call's output show unless the user asks to
// see all of it (ctrl+o).
const toolTail = 8

type model struct {
	statusH    int         // rendered height of the status bar at the last layout
	guard      *mouseGuard // set by main; esc waits a moment for it to rule out a cut mouse report
	md         mdRenderer
	conn       conn
	opts       options
	sid        acp.SessionId
	sessionCwd string // a resumed session's directory
	// elsewhere is set once another client attached to the agent.
	elsewhere bool

	tr         transcript
	vp         viewport.Model
	input      textarea.Model
	width      int
	height     int
	ready      bool
	connecting bool
	connErr    string
	// stderrAsked: the agent's stderr was asked for and not found empty,
	// so it is shown once whichever of the start error and the death is first.
	stderrAsked bool
	busy        bool
	// shell is true while a command typed with "!" runs on the main session.
	shell bool
	// agentStatus is what the agent says it is doing between model calls
	// (_studio-agent/status: "compacting context"), shown while busy.
	agentStatus string
	// unprompted is work the agent began on its own (a background job woke
	// it); the usage update that ends such a turn clears it. turnFailed is
	// whether the last turn ended in an error. reporter tells the terminal.
	unprompted bool
	wokenBusy  bool // busy was set by a woken turn, which ends without a turnDoneMsg
	turnFailed bool
	reporter   *statusReporter
	cancelling bool
	// busySince, streamed and workGen drive the "13s · ↓ 411 tokens" readout:
	// when the turn began, how many bytes of reply and reasoning have streamed
	// in since, and which one-second tick chain is current.
	busySince time.Time
	streamed  int
	// lastTook and lastDone are how long the last turn of the session on
	// screen took and when it ended, for the line above the status bar.
	lastTook time.Duration
	lastDone time.Time
	workGen  int
	expanded bool
	// perm is the question the agent is waiting on, if any. permWait holds
	// the questions that came while it was shown, oldest first: each has an
	// agent waiting on its reply, so none is dropped for another.
	perm     *permMsg
	permWait []permMsg
	// quitAsk is what quitting would stop (a turn, sub-agents, open forks,
	// jobs), one a line, while the user is asked.
	quitAsk []string
	// keeping is set while the agent is asked to keep running; kept is its
	// pid once it said it would, and the TUI then quits without ending it.
	keeping bool
	kept    int
	// running is the background jobs now running, shown under the input box.
	running []string
	// quit is set once the user asked to leave while a turn ran.
	quitting bool
	// commands are the agent's slash commands, from available_commands_update.
	commands []acp.AvailableCommand
	// pick is the chosen entry of the completion list, or -1.
	pick int
	subState
	forkState
	hist  historyState
	queue queueState
	sess  sessState
	sugg  suggestState
	rec   recapState
	files fileList
	// opening is the session /resume is loading, if any.
	opening *opening
}

// userBg is the shade behind what the user wrote: light or dark to match the
// terminal.
func userBg() color.Color {
	return lipgloss.LightDark(darkBackground())(lipgloss.Color("254"), lipgloss.Color("236"))
}

func userText() lipgloss.Style { return lipgloss.NewStyle().Background(userBg()) }

func newModel(c conn, o options) *model {
	ta := textarea.New()
	ta.Placeholder = mainPlaceholder
	// the prompt mark is on the first row only; the others are indented under it
	ta.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "❯ "
		}
		return "  "
	})
	ta.ShowLineNumbers = false
	ta.SetHeight(1)
	// The default marks the cursor's line with a background (ANSI 0 in dark
	// mode) that many dark themes draw almost as the text's own colour.
	st := ta.Styles()
	st.Focused.CursorLine = lipgloss.NewStyle()
	ta.SetStyles(st)
	ta.Focus()
	// shift+enter arrives only in a terminal that reports it (the kitty keyboard
	// protocol); alt+enter and ctrl+j arrive everywhere.
	ta.KeyMap.InsertNewline.SetKeys("shift+enter", "alt+enter", "ctrl+j")
	m := &model{conn: c, opts: o, input: ta, vp: viewport.New(viewport.WithWidth(80), viewport.WithHeight(20)), connecting: true, pick: -1}
	m.hist.load(o.historyFile)
	return m
}

// sessionID takes a session's id or the path of its directory, as `studio-agent
// run` prints it, and returns the id (the directory's name).
func sessionID(s string) string {
	s = strings.TrimRight(s, `/\`)
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		return s[i+1:]
	}
	return s
}

// listSessions prints each session: id, last change, title; newest first.
func listSessions(ctx context.Context, c conn, w io.Writer) error {
	l, err := c.ListSessions(ctx, acp.ListSessionsRequest{})
	if err != nil {
		return err
	}
	for _, si := range l.Sessions {
		at, title := "-", ""
		if si.UpdatedAt != nil {
			at = *si.UpdatedAt
		}
		if si.Title != nil {
			title = *si.Title
		}
		var held struct {
			Agent struct{ PID int } `json:"agent"`
		}
		if b, err := json.Marshal(si.Meta); err == nil && json.Unmarshal(b, &held) == nil && held.Agent.PID > 0 {
			title += fmt.Sprintf(" (running, pid %d)", held.Agent.PID)
		}
		fmt.Fprintf(w, "%s  %s  %s\n", si.SessionId, at, title)
	}
	return nil
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, m.connect(), jobsTick())
}

// jobsPoll is how often the running jobs are asked for, so the line under the
// input box notices a job that ended while the user was not typing.
var jobsPoll = 2 * time.Second

type (
	jobsTickMsg    struct{}
	workTickMsg    struct{ gen int }
	runningJobsMsg struct{ jobs []string }
)

// workEvery is how often the readout of a running turn is redrawn.
var workEvery = time.Second

// workTick redraws the status line each second while a turn runs.
func workTick(gen int) tea.Cmd {
	return tea.Tick(workEvery, func(time.Time) tea.Msg { return workTickMsg{gen} })
}

// startWork begins the readout of a turn that has just started and returns
// the command that keeps it ticking.
func (m *model) startWork() tea.Cmd {
	m.busySince, m.streamed, m.agentStatus = time.Now(), 0, ""
	return m.workTicker()
}

// workTicker starts a new chain of the readout's ticks, ending any other.
func (m *model) workTicker() tea.Cmd {
	m.workGen++
	return workTick(m.workGen)
}

// workText is the readout of a running turn: the time so far and the tokens
// that have streamed in, estimated from their text at four bytes to a token
// (the agent reports real counts only when a call ends).
func workText(elapsed time.Duration, streamed int) string {
	secs := int(elapsed.Seconds())
	t := fmt.Sprintf("%ds", secs)
	if secs >= 60 {
		t = fmt.Sprintf("%dm %02ds", secs/60, secs%60)
	}
	if n := streamed / 4; n > 0 {
		if n >= 1000 {
			t += fmt.Sprintf(" · ↓ %.1fk tokens", float64(n)/1000)
		} else {
			t += fmt.Sprintf(" · ↓ %d tokens", n)
		}
	}
	return t
}

func jobsTick() tea.Cmd {
	return tea.Tick(jobsPoll, func(time.Time) tea.Msg { return jobsTickMsg{} })
}

// fetchJobs asks the agent which jobs are running. A failure leaves the line
// as it was.
func (m *model) fetchJobs() tea.Cmd {
	sid := m.sid
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		raw, err := m.conn.CallExtension(ctx, "_studio-agent/jobs", map[string]any{"sessionId": sid, "details": true})
		var r struct {
			Jobs    []string    `json:"jobs"`
			Details []jobDetail `json:"details"`
		}
		if err != nil || json.Unmarshal(raw, &r) != nil {
			return nil
		}
		return jobsInfoMsg{r.Jobs, r.Details}
	}
}

// jobsLine is the one line under the input box naming the running jobs, or
// "" when there are none.
func (m *model) jobsLine() string {
	if len(m.running) == 0 || m.perm != nil || m.quitAsk != nil {
		return ""
	}
	text := m.running[0]
	if len(m.running) > 1 {
		// Each entry reads "job N: command"; the label already says "jobs".
		parts := make([]string, len(m.running))
		for i, j := range m.running {
			parts[i] = strings.TrimPrefix(j, "job ")
		}
		text = "jobs: " + strings.Join(parts, " · ")
	}
	return dim.MaxWidth(max(m.width, 1)).Render(text)
}

// costText prints a cost with four decimals below one cent, so a cheap session
// does not read $0.00; zero stays $0.00.
func costText(c float64) string {
	if c > 0 && c < 0.01 {
		return fmt.Sprintf("$%.4f", c)
	}
	return fmt.Sprintf("$%.2f", c)
}

func (m *model) connect() tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		ir, err := m.conn.Initialize(ctx, acp.InitializeRequest{
			ProtocolVersion:    acp.ProtocolVersionNumber,
			ClientInfo:         &acp.Implementation{Name: "studio-agent-tui", Version: "dev"},
			ClientCapabilities: acp.ClientCapabilities{Meta: acp.Meta{"subSessions": json.RawMessage("true")}},
		})
		if err != nil {
			return connectedMsg{err: fmt.Errorf("initialize: %s", errText(err))}
		}
		subs := agentListsSubs(ir)
		ctxOK, compactOK := metaTrue(ir.Meta, "context") || metaTrue(ir.AgentCapabilities.Meta, "context"), metaTrue(ir.Meta, "compact") || metaTrue(ir.AgentCapabilities.Meta, "compact")
		forkOK := ir.AgentCapabilities.SessionCapabilities.Fork != nil
		joinOK := metaTrue(ir.Meta, "join") || metaTrue(ir.AgentCapabilities.Meta, "join")
		undoOK := metaTrue(ir.Meta, "undo") || metaTrue(ir.AgentCapabilities.Meta, "undo")
		suggestOK := metaTrue(ir.Meta, "suggest") || metaTrue(ir.AgentCapabilities.Meta, "suggest")
		recapOK := metaTrue(ir.Meta, "recap") || metaTrue(ir.AgentCapabilities.Meta, "recap")
		unsteerOK := metaTrue(ir.Meta, "unsteer") || metaTrue(ir.AgentCapabilities.Meta, "unsteer")
		if m.opts.resume != "" {
			sid := acp.SessionId(sessionID(m.opts.resume))
			// The session keeps the directory it started in; ask which.
			cwd := m.opts.cwd
			if l, err := m.conn.ListSessions(ctx, acp.ListSessionsRequest{}); err == nil {
				for _, si := range l.Sessions {
					if si.SessionId == sid && si.Cwd != "" {
						cwd = si.Cwd
					}
				}
			}
			lr, err := m.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: sid, Cwd: cwd, McpServers: m.mcpServers()})
			return connectedMsg{sid: sid, cwd: cwd, err: err, subs: subs, undoOK: undoOK, opts: lr.ConfigOptions, ctxOK: ctxOK, compactOK: compactOK, forkOK: forkOK, joinOK: joinOK, suggestOK: suggestOK, recapOK: recapOK, unsteerOK: unsteerOK}
		}
		meta := acp.Meta{}
		if m.opts.tier != "" {
			meta["tier"], _ = json.Marshal(m.opts.tier)
		}
		m.opts.personMeta(meta)
		resp, err := m.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: m.opts.cwd, McpServers: m.mcpServers(), Meta: meta})
		return connectedMsg{sid: resp.SessionId, err: err, subs: subs, undoOK: undoOK, opts: resp.ConfigOptions, ctxOK: ctxOK, compactOK: compactOK, forkOK: forkOK, joinOK: joinOK, suggestOK: suggestOK, recapOK: recapOK, unsteerOK: unsteerOK}
	}
}

// promptCmd sends a prompt, or a steer when steer is set; steerID names a
// steer the user may take back. images are files dropped into the message,
// read and sent with it.
func (m *model) promptCmd(sid acp.SessionId, text string, steer bool, steerID string, images ...string) tea.Cmd {
	// Decided now: by the time the turn ends another session may be on screen
	// (/fork), and the turn still ended in this one.
	isSub := sid != m.sid
	return func() tea.Msg {
		req := acp.PromptRequest{SessionId: sid, Prompt: []acp.ContentBlock{acp.TextBlock(text)}}
		for _, p := range images {
			mime, data, err := loadImage(p)
			if err != nil {
				req.Prompt = append(req.Prompt, acp.TextBlock("[the client could not attach "+p+": "+err.Error()+"]"))
				continue
			}
			req.Prompt = append(req.Prompt, acp.ImageBlock(data, mime))
		}
		if steer {
			req.Meta = acp.Meta{"steer": json.RawMessage("true")}
			if steerID != "" {
				id, _ := json.Marshal(steerID)
				req.Meta["steerId"] = id
			}
		}
		resp, err := m.conn.Prompt(context.Background(), req)
		if steer {
			if err != nil && steerID != "" {
				return steerFailedMsg{steerID, err}
			}
			return steerAcceptedMsg{} // the running turn took it; that turn's end is what matters
		}
		if isSub {
			return subTurnDoneMsg{sid, resp.StopReason, err}
		}
		return turnDoneMsg{resp, err, sid}
	}
}

func (m *model) layout() {
	if m.width == 0 {
		return
	}
	m.input.SetWidth(m.width - 2)
	m.statusH = lipgloss.Height(m.statusLine())
	inputH := m.input.Height() + 4 + m.completionHeight() // box borders + blank line + status bar + list
	if m.jobsLine() != "" {
		inputH++
	}
	inputH += m.queueHeight()
	if m.agentsLine() != "" {
		inputH++
	}
	inputH += m.agentsListHeight()
	if m.jobView != nil {
		inputH = m.jobViewHeight() + 3 // blank line + status bar
	}
	if m.perm != nil {
		inputH = m.permHeight() + 2 // blank line + status bar
	} else if m.quitAsk != nil {
		inputH = strings.Count(m.quitView(), "\n") + 3 // + blank line + status bar
	}
	// a long cwd can wrap the status bar onto more than one line; every view
	// draws it
	inputH += m.statusH - 1
	// Whether the view was at the bottom is read before resizing it: a
	// shorter view (a queued message, the jobs line) would otherwise end above
	// the bottom and stop following what comes in.
	atBottom := m.vp.AtBottom()
	m.vp.SetWidth(m.width)
	m.vp.SetHeight(max(m.height-inputH-1, 3))
	m.vp.SetContent(m.render())
	if atBottom {
		m.vp.GotoBottom()
	}
}

// note adds a note and scrolls to the bottom so it is seen.
func (m *model) note(text string) {
	m.cur().add(entry{kind: kindNote, text: text})
	m.refresh()
	m.vp.GotoBottom()
}

// agentDetail is a command that reads the agent's stderr, which may sleep,
// and delivers it as an agentStderrMsg; nil if there is no source.
func (m *model) agentDetail() tea.Cmd {
	f := m.opts.agentErr
	if f == nil || m.stderrAsked {
		return nil
	}
	m.stderrAsked = true
	return func() tea.Msg { return agentStderrMsg{text: f()} }
}

// refresh redraws the conversation, staying at the bottom if it was there.
func (m *model) refresh() {
	atBottom := m.vp.AtBottom()
	m.vp.SetContent(m.render())
	if atBottom {
		m.vp.GotoBottom()
	}
}

func (m *model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height, m.ready = msg.Width, msg.Height, true
		m.layout()
		return m, nil

	case connectedMsg:
		m.connecting = false
		if msg.err != nil {
			m.connErr = errText(msg.err)
			m.tr.add(entry{kind: kindError, text: "could not start a session: " + errText(msg.err)})
			m.refresh()
			return m, m.agentDetail()
		} else {
			m.sid = msg.sid
			m.subsOn = msg.subs
			m.sess.apply(msg.opts)
			m.sess.ctxOK, m.sess.compactOK = msg.ctxOK, msg.compactOK
			m.sess.forkOK, m.sess.joinOK = msg.forkOK, msg.joinOK
			m.sess.undoOK = msg.undoOK
			m.sugg.ok, m.rec.ok = msg.suggestOK, msg.recapOK
			m.queue.unsteerOK = msg.unsteerOK
			m.sessionCwd = msg.cwd
			if msg.cwd != "" && m.opts.cwdSet && filepath.Clean(m.opts.cwd) != filepath.Clean(msg.cwd) {
				m.tr.add(entry{kind: kindNote, text: "-C " + m.opts.cwd + " is ignored: the session keeps its own directory, " + msg.cwd})
			}
			if m.opts.yolo {
				m.tr.add(entry{kind: kindNote, text: yoloNote})
			}
		}
		m.refresh()
		return m, nil

	case filesMsg:
		m.filesLoaded(msg)
		return m, nil

	case openedMsg:
		return m, m.opened(msg)

	case resumeMsg:
		m.sess.working = ""
		return m, m.open(msg.si)

	case updateMsg:
		if m.openingUpdate(msg) {
			return m, nil
		}
		if m.parkedUpdate(msg) {
			return m, nil
		}
		if sb := m.subFor(msg.sid); sb != nil {
			var tick tea.Cmd
			if sb.state == "running" && sb.since.IsZero() {
				// First seen through its updates: its turn counts from now.
				sb.since, tick = time.Now(), m.workTicker()
			}
			if sb.state == "running" {
				switch {
				case msg.u.AgentMessageChunk != nil:
					sb.streamed += len(blockText(msg.u.AgentMessageChunk.Content))
				case msg.u.AgentThoughtChunk != nil:
					sb.streamed += len(blockText(msg.u.AgentThoughtChunk.Content))
				}
			}
			sb.tr.apply(msg.u)
			if m.viewing == sb {
				m.refresh()
			}
			return m, tick
		}
		if c := msg.u.AvailableCommandsUpdate; c != nil {
			m.commands = c.AvailableCommands
			m.layout()
			return m, nil
		}
		if c := msg.u.ConfigOptionUpdate; c != nil {
			m.sess.apply(c.ConfigOptions)
			return m, nil
		}
		if m.busy && !m.connecting {
			switch {
			case msg.u.AgentMessageChunk != nil:
				m.streamed += len(blockText(msg.u.AgentMessageChunk.Content))
			case msg.u.AgentThoughtChunk != nil:
				m.streamed += len(blockText(msg.u.AgentThoughtChunk.Content))
			}
		}
		m.tr.apply(msg.u)
		if m.connecting {
			// A resumed session replays its history before it is ready.
			// It is drawn once, when connected, not after every update.
			return m, nil
		}
		m.refresh()
		return m, nil

	case steeredMsg:
		m.steered(msg)
		return m, nil

	case statusMsg:
		if msg.sid == m.sid {
			m.agentStatus = msg.status
		}
		return m, nil

	case takeBackMsg:
		m.takeBackDone(msg)
		return m, nil

	case steerAcceptedMsg:
		// Nothing to do: the queued line stays until the model reads it.
		return m, nil
	case steerFailedMsg:
		m.steerFailed(msg)
		return m, nil

	case wokenMsg:
		if o := m.opening; o != nil && msg.sid == o.sid {
			o.woken = msg.running
			return m, nil
		}
		// A session loaded mid-turn (attached to an agent kept running)
		// hears of the turn before the load returns and m.sid is set.
		loading := m.sid == "" && m.connecting && m.opts.resume != "" && msg.sid == acp.SessionId(sessionID(m.opts.resume))
		if msg.sid == acp.SessionId(m.sid) || loading {
			m.unprompted = msg.running
			if msg.running {
				m.turnFailed = false
				m.dropSuggestion(false)
				if !m.busy {
					// Shown as a turn of its own: working in the status line,
					// and what is typed meanwhile is a steer, queued until read.
					m.busy, m.wokenBusy = true, true
					return m, m.startWork()
				}
			} else {
				if !m.wokenBusy {
					return m, nil
				}
				// No turnDoneMsg follows a woken turn: end it as one.
				m.wokenBusy = false
				m.busy, m.cancelling = false, false
				m.permTurnOver()
				m.tidySubs()
				if m.viewing != nil {
					m.mainReady = true
				}
				m.layout()
				if m.quitting {
					return m, tea.Quit
				}
				if q := m.queuedFork; q != nil {
					m.queuedFork = nil
					return m, m.fork(q.prompt, q.asSub)
				}
			}
		} else if p := m.parkedByID(msg.sid); p != nil {
			p.unprompted = msg.running
			if !msg.running && p.wokenBusy {
				// No turnDoneMsg follows a woken turn.
				p.busy, p.cancelling, p.wokenBusy = false, false, false
			}
		}
		return m, nil

	case permAnsweredMsg:
		m.permAnswered(msg)
		return m, nil

	case permMsg:
		if m.perm != nil {
			m.permWait = append(m.permWait, msg) // asked when the one shown is answered
			m.layout()
			return m, nil
		}
		m.permShow(msg)
		m.layout()
		return m, nil

	case workTickMsg:
		if !(m.busy || m.subRunning()) || msg.gen != m.workGen {
			return m, nil
		}
		return m, workTick(m.workGen)

	case jobsTickMsg:
		if m.sid == "" || m.conn == nil {
			return m, jobsTick()
		}
		return m, tea.Batch(m.fetchJobs(), m.fetchSubs(), jobsTick())

	case subsMsg:
		return m, m.applySubs(msg.list)

	case subTurnDoneMsg:
		return m, m.turnEnded(msg)

	case jobsInfoMsg:
		if !slices.Equal(m.jobsRaw, msg.details) {
			m.setJobs(msg.details)
			m.agentsPick = min(m.agentsPick, max(m.agentsPicks()-1, 0))
			m.layout()
		}
		return m.update(runningJobsMsg{msg.jobs})

	case jobViewMsg, jobViewTickMsg, jobStoppedMsg:
		cmd, _ := m.jobViewUpdate(msg)
		return m, cmd

	case runningJobsMsg:
		if !slices.Equal(m.running, msg.jobs) {
			m.running = msg.jobs
			m.layout()
		}
		return m, nil

	case jobsMsg:
		ask := m.quitStops()
		if msg.err == nil {
			for _, j := range msg.jobs {
				ask = append(ask, "job "+j)
			}
		}
		if len(ask) == 0 {
			return m, tea.Quit
		}
		m.quitAsk = ask
		m.layout()
		return m, nil

	case shellMsg:
		m.shell = false
		m.cancelling = false
		if msg.err != nil {
			if re, ok := msg.err.(*acp.RequestError); ok && re.Code == -32601 {
				m.note("this agent cannot run commands for you")
			} else {
				m.note(errText(msg.err))
			}
		}
		m.refresh()
		return m, nil

	case backgroundMsg:
		switch {
		case msg.err != nil:
			m.cur().add(entry{kind: kindError, text: "could not move to the background: " + errText(msg.err)})
		case msg.count == 0:
			m.cur().add(entry{kind: kindNote, text: "no command is running in the foreground"})
		default:
			m.cur().add(entry{kind: kindNote, text: fmt.Sprintf("moved %d running command(s) to the background", msg.count)})
		}
		m.refresh()
		return m, nil

	case forkMsg:
		return m, m.forkDone(msg)

	case joinMsg:
		return m, m.joinDone(msg)

	case forkEndedMsg:
		if msg.err != nil {
			m.note("ending the fork failed: " + errText(msg.err))
		}
		return m, nil

	case turnDoneMsg:
		if msg.sid != "" && msg.sid != m.sid {
			m.parkedTurnDone(msg)
			return m, nil
		}
		if m.busy && !m.busySince.IsZero() {
			m.lastTook, m.lastDone = time.Since(m.busySince), time.Now()
		}
		m.busy, m.cancelling, m.wokenBusy = false, false, false
		m.permTurnOver()
		m.turnFailed = msg.err != nil
		m.tr.turnEnd(msg)
		m.tidySubs()
		if m.viewing != nil {
			m.mainReady = true
		}
		m.layout()
		if m.quitting {
			return m, tea.Quit
		}
		if q := m.queuedFork; q != nil {
			// Asked for again as it was asked, even with a sub-agent on screen now.
			m.queuedFork = nil
			return m, m.fork(q.prompt, q.asSub)
		}
		return m, tea.Batch(m.askSuggestion(msg), m.recapTurnEnded(msg))

	case keptMsg:
		m.keeping = false
		if msg.err != nil {
			m.quitAsk = nil
			m.layout()
			m.tr.add(entry{kind: kindError, text: "could not keep the agent running: " + errText(msg.err)})
			return m, nil
		}
		m.kept = msg.pid
		return m, tea.Quit

	case detachedMsg:
		m.elsewhere = true
		m.tr.add(entry{kind: kindError, text: "another client attached to this agent, which no longer talks to this one; the agent goes on there"})
		m.busy, m.perm, m.permWait, m.unprompted, m.wokenBusy = false, nil, nil, false, false
		m.tr.settle()
		m.layout()
		return m, nil

	case agentGoneMsg:
		if m.elsewhere {
			// Not ended: it went to another client, as already shown.
			return m, nil
		}
		m.tr.add(entry{kind: kindError, text: "the agent process ended"})
		m.busy, m.perm, m.permWait, m.unprompted, m.turnFailed, m.wokenBusy = false, nil, nil, false, true, false
		m.tr.settle()
		m.layout()
		return m, m.agentDetail()

	case agentStderrMsg:
		if msg.text == "" {
			m.stderrAsked = false // nothing yet: a later death may find it
		} else {
			m.tr.add(entry{kind: kindError, text: msg.text})
			m.refresh()
		}
		return m, nil

	case escConfirm:
		if m.guard != nil && m.guard.frag.After(msg.since) {
			return m, nil // the esc began a mouse report
		}
		return m.stop()
	case tea.MouseMsg:
		// The wheel scrolls the conversation; clicks do nothing.
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(msg)
		return m, cmd

	case tea.KeyPressMsg:
		m.recapInput()
		return m.key(msg)

	case tea.PasteMsg:
		m.recapInput()
		return m.paste(msg)

	case suggestMsg:
		m.showSuggestion(msg)
		return m, nil

	case recapTickMsg:
		return m, m.recapTick(msg)

	case recapMsg:
		m.recapDone(msg)
		return m, nil

	case tea.FocusMsg:
		m.recapFocus(true)
		return m, nil

	case tea.BlurMsg:
		m.recapFocus(false)
		return m, nil
	}
	if m.sessionMsg(msg) {
		return m, nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *model) cancel() {
	if !(m.busy || m.shell) || m.cancelling {
		return
	}
	m.cancelling = true
	sid := m.sid
	go func() { _ = m.conn.Cancel(context.Background(), acp.CancelNotification{SessionId: sid}) }()
}

func (m *model) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.perm != nil {
		return m.permKey(k)
	}
	if m.quitAsk != nil {
		return m.quitKey(k)
	}
	if m.jobView != nil {
		return m.jobViewKey(k)
	}
	if m.agentsOpen {
		return m.agentsKey(k)
	}
	if m.sess.pickKind != "" {
		return m.pickKey(k)
	}
	if m.acceptSuggestion(k.String()) {
		return m, nil
	}
	switch k.String() {
	case "ctrl+c":
		if m.viewing != nil && m.viewing.state == "running" {
			m.cancelSub()
			return m, m.takeSteers()
		}
		if (m.busy || m.shell) && !m.cancelling {
			m.cancel()
			return m, m.takeSteers()
		}
		return m.tryQuit()
	case "ctrl+d":
		if m.input.Value() == "" {
			return m.tryQuit()
		}
	case "esc":
		if m.guard == nil {
			return m.stop()
		}
		// A mouse report cut right after its ESC reads as a bare esc, and the
		// rest of it follows at once: wait for that before stopping anything.
		since := time.Now()
		return m, tea.Tick(escDelay, func(time.Time) tea.Msg { return escConfirm{since} })
	case "ctrl+o":
		m.expanded = !m.expanded
		m.refresh()
		return m, nil
	case "ctrl+b":
		// While the agent works, ctrl-b moves its foreground commands to the
		// background, as in Claude Code; idle, it pages up like pgup.
		if sb := m.viewing; sb != nil {
			if sb.state == "running" && !sb.over() {
				return m, m.backgroundCmd(sb.id)
			}
		} else if (m.busy || m.shell) && m.sid != "" {
			return m, m.backgroundCmd(m.sid)
		}
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(k)
		return m, cmd
	case "pgup", "pgdown", "ctrl+f":
		var cmd tea.Cmd
		m.vp, cmd = m.vp.Update(k)
		return m, cmd
	case "ctrl+u", "ctrl+k":
		// As in Claude Code and a shell, ctrl-u deletes to the start of the
		// line and ctrl-k to its end. At the edge of a line they take the line
		// break too, so that pressing on clears a pasted block.
		if k.String() == "ctrl+u" && m.inputColumn() == 0 && m.input.Line() > 0 {
			k = tea.KeyPressMsg{Code: tea.KeyBackspace}
		} else if k.String() == "ctrl+k" && m.atLineEnd() {
			k = tea.KeyPressMsg{Code: tea.KeyDelete}
		}
	case "enter":
		if cs := m.completions(); m.pick >= 0 && m.pick < len(cs) {
			m.complete(cs[m.pick].Name)
			if v := m.input.Value(); !strings.HasSuffix(v, " ") {
				m.input.SetValue(v + " ")
			}
			m.pick = -1
			m.layout()
			return m, nil
		}
		return m.submit()
	case "tab", "up", "down":
		if cs := m.completions(); len(cs) > 0 {
			m.choose(k.String(), cs)
			return m, nil
		}
		// Up on the input's first row takes back what waits (all the
		// messages, as Claude Code does) before it walks the messages sent
		// before.
		if k.String() == "up" && m.input.Line() == 0 {
			if ok, cmd := m.takeQueued(); ok {
				return m, cmd
			}
		}
		// With one visual row typed (no newline, no soft wrap) the arrows have no cursor to move: up and down
		// walk the messages sent before, and down from an empty input opens the agents and jobs. In a longer
		// input they stay with the cursor.
		// A recalled entry, however long, still walks history until it is edited.
		if k.String() != "tab" && (m.hist.recalled(m.input.Value()) || (!strings.Contains(m.input.Value(), "\n") && m.input.LineInfo().Height <= 1)) {
			if m.historyKey(k.String()) {
				return m, nil
			}
			if k.String() == "down" && m.input.Value() == "" && m.openAgents() {
				return m, nil
			}
			// Nothing to recall or open: the arrows scroll the conversation.
			if k.String() == "up" {
				m.vp.ScrollUp(1)
			} else {
				m.vp.ScrollDown(1)
			}
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	m.pick = -1
	// A suggestion stays while something is typed over it (the placeholder is
	// not shown then) and is back when the input is emptied again.
	m.layout()
	return m, tea.Batch(cmd, m.loadFiles())
}

// paste puts pasted text in the message box, as typing it would; while a
// question (permission, quit, a list) is open it is ignored, as keys other than
// its answers are.
func (m *model) paste(p tea.PasteMsg) (tea.Model, tea.Cmd) {
	if m.perm != nil || m.quitAsk != nil || m.jobView != nil || m.agentsOpen || m.sess.pickKind != "" {
		return m, nil
	}
	m.growInputFor(p.Content)
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(p)
	// This text box can scroll to the cursor only once it has drawn the new
	// text: draw it, then let it scroll.
	_ = m.input.View()
	m.input, _ = m.input.Update(nil)
	m.pick = -1
	m.layout()
	return m, cmd
}

// escDelay is how long a bare esc waits for the rest of a cut mouse report.
const escDelay = 50 * time.Millisecond

// escConfirm ends that wait.
type escConfirm struct{ since time.Time }

// stop is what esc does: stop the turn, or the sub-agent being viewed.
func (m *model) stop() (tea.Model, tea.Cmd) {
	// Messages still queued come back into the input, as in Claude Code:
	// the turn they were for has stopped.
	if m.viewing != nil {
		m.cancelSub()
		return m, m.takeSteers()
	}
	m.cancel()
	return m, m.takeSteers()
}

// tryQuit leaves, unless background jobs are running: quitting stops them, so
// the user is asked first.
func (m *model) tryQuit() (tea.Model, tea.Cmd) {
	if m.sid == "" {
		return m, tea.Quit
	}
	sid := m.sid
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		raw, err := m.conn.CallExtension(ctx, "_studio-agent/jobs", map[string]any{"sessionId": sid})
		var r struct {
			Jobs []string `json:"jobs"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		return jobsMsg{r.Jobs, err}
	}
}

// quitStops is what quitting would stop besides the jobs: main's turn, the
// sub-agents at work, and the forks not joined or ended.
func (m *model) quitStops() []string {
	var out []string
	if m.busy && !m.wokenBusy { // a turn only heard of is another client's: quitting leaves it
		out = append(out, "main's turn, at work now")
	}
	for _, s := range m.subs {
		working := s.state == "running" || s.pending > 0
		switch {
		case s.fork && !s.over():
			l := fmt.Sprintf("agent %d, a fork, not joined", s.n)
			if working {
				l += ", at work now"
			}
			out = append(out, l+" (-resume "+string(s.id)+" continues it)")
		case !s.fork && working:
			out = append(out, fmt.Sprintf("agent %d, a sub-agent at work: %s", s.n, oneLine(s.task)))
		}
	}
	return out
}

// quitKey answers the question of whether to quit and stop what still runs.
func (m *model) quitKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.keeping {
		// The agent is being detached: any answer now would leave the TUI
		// and the agent disagreeing. The reply decides.
		return m, nil
	}
	switch k.String() {
	case "y", "Y", "ctrl+c":
		return m, tea.Quit
	case "k", "K":
		m.keeping = true
		return m, m.keepCmd()
	case "n", "N", "esc":
		m.quitAsk = nil
		m.layout()
	}
	return m, nil
}

// keepCmd asks the agent to keep running once the TUI leaves: its turns,
// sub-agents, forks and jobs go on, and -resume attaches to it again.
func (m *model) keepCmd() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		raw, err := m.conn.CallExtension(ctx, "_studio-agent/detach", map[string]any{})
		var r struct {
			PID int `json:"pid"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err == nil && r.PID == 0 {
			err = errors.New("the agent gave no pid")
		}
		return keptMsg{r.PID, err}
	}
}

func (m *model) quitView() string {
	var b strings.Builder
	b.WriteString(toolSty.Render("quitting stops what still runs here:") + "\n")
	w := max(m.width-8, 16)
	for i, j := range m.quitAsk {
		if i == 6 {
			b.WriteString(fmt.Sprintf("  … and %d more\n", len(m.quitAsk)-6))
			break
		}
		b.WriteString("  " + cut(j, w) + "\n")
	}
	if m.keeping {
		b.WriteString("asking the agent to keep running…")
	} else {
		b.WriteString("y) quit and stop it all   k) keep it running   n) stay")
	}
	return boxSty.Width(max(m.width-4, 20) + boxBorder).Render(b.String())
}

// backgroundCmd asks the agent to move the foreground commands to jobs.
func (m *model) backgroundCmd(sid acp.SessionId) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		raw, err := m.conn.CallExtension(ctx, "_studio-agent/background", map[string]any{"sessionId": sid})
		var r struct {
			Count int `json:"count"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		return backgroundMsg{r.Count, err}
	}
}

// builtins are the TUI's own slash commands.
var builtins = []acp.AvailableCommand{
	{Name: "help", Description: "show the keys and commands"},
	{Name: "agents", Description: "list the sub-agents and switch to one (/agents <n>, /agents main)"},
	{Name: "model", Description: "show or set the model (/model <tier> [keep])"},
	{Name: "effort", Description: "show or set the effort (/effort <value>)"},
	{Name: "context", Description: "show what the context holds"},
	{Name: "mcp", Description: "list the session's MCP servers and whether they started (/mcp <server> lists its tools)"},
	{Name: "compact", Description: "compact the context now (/compact [note])"},
	{Name: "recap", Description: "a sentence or two on what this session is doing"},
	{Name: "undo", Description: "put back the files the last turn changed (again: the turn before it)"},
	{Name: "resume", Description: "go to another session of this directory (/resume all, /resume <id>)"},
	{Name: "clear", Description: "start a new session with the same model and effort"},
	{Name: "fork", Description: "follow a side thought in a copy of this session (/fork [message])"},
	{Name: "join", Description: "return from a /fork, bringing a short note of it back (/join [what to bring])"},
	{Name: "quit", Description: "leave"},
	{Name: "exit", Description: "leave"},
}

// allCommands is the TUI's commands and the agent's, the TUI's first.
func (m *model) allCommands() []acp.AvailableCommand {
	return append(append([]acp.AvailableCommand(nil), builtins...), m.commands...)
}

// completions are the files that match an "@" word being typed, or the
// commands that match what is typed, when the input starts with "/" and has no
// space yet.
func (m *model) completions() []acp.AvailableCommand {
	v := m.input.Value()
	if typed, ok := m.fileTyped(); ok {
		return m.fileCompletions(typed)
	}
	if a := m.argCompletions(); a != nil {
		return a
	}
	if !strings.HasPrefix(v, "/") || strings.ContainsAny(v, " \t\n") {
		return nil
	}
	typed := strings.ToLower(v[1:])
	var first, rest []acp.AvailableCommand
	for _, c := range m.allCommands() {
		name := strings.ToLower(c.Name)
		if strings.HasPrefix(name, typed) {
			first = append(first, c)
		} else if strings.Contains(name, typed) {
			rest = append(rest, c)
		}
	}
	return append(first, rest...)
}

// choose handles tab, up and down in the completion list.
func (m *model) choose(key string, cs []acp.AvailableCommand) {
	switch key {
	case "up":
		if m.pick <= 0 {
			m.pick = len(cs) - 1
		} else {
			m.pick--
		}
	case "down":
		m.pick = (m.pick + 1) % len(cs)
	case "tab":
		if m.pick >= 0 && m.pick < len(cs) {
			m.complete(cs[m.pick].Name)
		} else if _, file := m.fileTyped(); file {
			m.complete(cs[0].Name)
		} else {
			prefix := cs[0].Name
			for _, c := range cs[1:] {
				for !strings.HasPrefix(c.Name, prefix) {
					prefix = prefix[:len(prefix)-1]
				}
			}
			// Matches can be anywhere in a name, so the common prefix may not
			// extend what is typed; then keep the typed text.
			if len(cs) == 1 || strings.HasPrefix(strings.ToLower(prefix), strings.ToLower(m.input.Value()[1:])) {
				m.input.SetValue("/" + prefix)
			}
		}
		m.pick = -1
	}
	m.layout()
}

// maxCompletions is how many entries of the completion list show at once.
const maxCompletions = 8

// completionWindow is the entries that show: at most maxCompletions, a window
// that follows the chosen entry, and how many are hidden.
func (m *model) completionWindow() (shown []acp.AvailableCommand, hidden int) {
	cs := m.completions()
	if len(cs) <= maxCompletions {
		return cs, 0
	}
	start := 0
	if m.pick >= maxCompletions {
		start = m.pick - maxCompletions + 1
	}
	return cs[start : start+maxCompletions], len(cs) - maxCompletions
}

// completionHeight is the lines the completion list takes.
func (m *model) completionHeight() int {
	if m.sess.pickKind != "" {
		return m.pickHeight()
	}
	shown, hidden := m.completionWindow()
	if hidden > 0 {
		return len(shown) + 1
	}
	return len(shown)
}

// completionView is the list of matching commands, one per line.
func (m *model) completionView() string {
	if m.sess.pickKind != "" {
		return m.pickView()
	}
	shown, hidden := m.completionWindow()
	if len(shown) == 0 {
		return ""
	}
	w := 0
	for _, c := range m.completions() {
		w = max(w, len(c.Name))
	}
	mark := "/"
	if _, file := m.fileTyped(); file {
		mark = "@"
	}
	first := 0
	if m.pick >= maxCompletions {
		first = m.pick - maxCompletions + 1
	}
	var lines []string
	for i, c := range shown {
		line := mark + c.Name + strings.Repeat(" ", w-len(c.Name)+2) + firstLine(c.Description)
		line = lipgloss.NewStyle().MaxWidth(max(m.width, 20)).Render(line)
		if first+i == m.pick {
			line = statusSt.Render(line)
		} else {
			line = dim.Render(line)
		}
		lines = append(lines, line)
	}
	if hidden > 0 {
		lines = append(lines, dim.Render(fmt.Sprintf("… %d more", hidden)))
	}
	return strings.Join(lines, "\n") + "\n"
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

func (m *model) submit() (tea.Model, tea.Cmd) {
	text := strings.TrimSpace(m.input.Value())
	if text == "" {
		return m, nil
	}
	switch text {
	case "/quit", "/exit":
		m.input.Reset()
		if sb := m.viewing; sb != nil {
			return m, m.quitSub(sb)
		}
		return m.tryQuit()
	case "/help":
		m.input.Reset()
		m.cur().add(entry{kind: kindHelp})
		m.refresh()
		m.vp.GotoBottom()
		return m, nil
	}
	if text == "/jobs" || text == "/jobs all" {
		m.input.Reset()
		m.jobsCommand(strings.TrimSpace(strings.TrimPrefix(text, "/jobs")))
		return m, nil
	}
	if text == "/main" || text == "/agents" || strings.HasPrefix(text, "/agents ") {
		m.input.Reset()
		m.agentsCommand(strings.TrimSpace(strings.TrimPrefix(text, "/agents")), text == "/main")
		return m, nil
	}
	if m.viewing != nil && m.viewing.fork && (text == "/join" || strings.HasPrefix(text, "/join ")) {
		m.input.Reset()
		return m, m.joinSub(m.viewing, strings.TrimSpace(strings.TrimPrefix(text, "/join")))
	}
	if m.viewing != nil && isSessionCommand(text) {
		m.input.Reset()
		m.note("this applies to the main session; /main switches back")
		return m, nil
	}
	if strings.HasPrefix(text, "!") {
		if m.viewing != nil {
			m.input.Reset()
			m.note("this applies to the main session; /main switches back")
			return m, nil
		}
		if !m.connecting && m.sid != "" {
			return m, m.shellLine(text)
		}
	}
	if m.sess.working != "" && m.viewing == nil && !m.connecting && m.sid != "" {
		// The message stays in the input box to send when the work is done.
		m.note("wait for " + m.sess.working + " to finish")
		return m, nil
	}
	if m.shell && m.viewing == nil && !m.connecting && m.sid != "" {
		// The message (or session command) stays in the input box.
		m.note("wait for your command to finish")
		return m, nil
	}
	if strings.HasPrefix(text, "/") && !m.connecting && m.sid != "" && m.viewing == nil {
		if ok, cmd := m.sessionCommand(text); ok {
			m.input.Reset()
			m.layout()
			return m, cmd
		}
	}
	if m.connecting {
		m.note("still connecting; your message is kept, press enter again in a moment")
		return m, nil
	}
	if m.sid == "" {
		m.note("no session: " + m.connErr + " (your message was not sent)")
		return m, nil
	}
	m.input.Reset()
	return m, m.send(text)
}

// shellLine runs a line that starts with "!" as a shell command on the main
// session, with no model call. The agent runs it as it does the model's
// commands, so --sandbox and the job rules apply, and shows it as a command in
// the transcript; the model reads it with the next message. While a turn runs
// (or another such command), it is refused and the line stays in the input.
func (m *model) shellLine(text string) tea.Cmd {
	command := strings.TrimSpace(strings.TrimPrefix(text, "!"))
	if command == "" {
		m.input.Reset()
		m.note("type a command after !, for example !ls")
		return nil
	}
	if m.busy || m.shell || m.sess.working != "" {
		m.note("the session is working; run the command when it is done")
		return nil
	}
	m.input.Reset()
	m.hist.add(text)
	m.dropSuggestion(true)
	m.shell = true
	m.tr.add(entry{kind: kindUser, text: text})
	m.vp.GotoBottom()
	m.refresh()
	m.layout()
	sid := m.sid
	return func() tea.Msg {
		_, err := m.conn.CallExtension(context.Background(), runMethod, map[string]any{"sessionId": sid, "command": command})
		return shellMsg{sid, err}
	}
}

// send sends text to the session on screen: a prompt, or a steer while a turn
// runs there.
func (m *model) send(text string) tea.Cmd {
	m.hist.add(text)
	if sb := m.viewing; sb != nil {
		if sb.over() {
			m.note(fmt.Sprintf("agent %d has ended; /main goes back (-resume %s continues it)", sb.n, sb.id))
			return nil
		}
		sb.talked, sb.hidden = true, false
		steer := sb.state == "running"
		steerID := m.queueSteer(sb.id, text, steer)
		if steerID == "" {
			label := text
			if steer {
				label += "  (steer)"
			}
			sb.tr.add(entry{kind: kindUser, text: label})
		}
		sb.state = "running"
		var tick tea.Cmd
		if !steer {
			sb.pending++
			sb.since, sb.streamed = time.Now(), 0
			tick = m.workTicker()
		}
		m.vp.GotoBottom()
		m.refresh()
		m.layout()
		imgs := droppedImages(text)
		attached(&sb.tr, imgs)
		m.refresh()
		return tea.Batch(tick, m.promptCmd(sb.id, text, steer, steerID, imgs...))
	}
	m.turnFailed = false
	steer := m.busy
	steerID := m.queueSteer(m.sid, text, steer)
	if steerID == "" {
		label := text
		if steer {
			label += "  (steer)"
		}
		m.tr.add(entry{kind: kindUser, text: label})
	}
	var tick tea.Cmd
	if !m.busy {
		tick = m.startWork()
	}
	m.busy = true
	m.dropSuggestion(true) // sent something else: the suggestion went unused
	m.vp.GotoBottom()
	m.refresh()
	m.layout()
	imgs := droppedImages(text)
	attached(&m.tr, imgs)
	m.refresh()
	return tea.Batch(tick, m.promptCmd(m.sid, text, steer, steerID, imgs...))
}

// attached notes in tr each image sent with a message.
func attached(tr *transcript, images []string) {
	for _, p := range images {
		tr.add(entry{kind: kindNote, text: "image attached: " + filepath.Base(p)})
	}
}

// permShow makes q the question on screen.
func (m *model) permShow(q permMsg) {
	q.shown = time.Now()
	m.perm = &q
	if m.subByID(q.req.SessionId) == nil && m.parkedByID(q.req.SessionId) == nil {
		m.switchTo(nil) // the question is for main: show it
	}
}

// permAnswered takes back the question another client answered first: it is
// not shown (any more), and a note says so.
func (m *model) permAnswered(a permAnsweredMsg) {
	is := func(q permMsg) bool {
		return q.req.SessionId == a.sid && q.req.ToolCall.ToolCallId == a.call
	}
	cancelled := acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}
	if m.perm != nil && is(*m.perm) {
		m.perm.reply <- cancelled // the agent has the other client's answer
		m.perm = nil
	}
	keep := m.permWait[:0]
	for _, q := range m.permWait {
		if is(q) {
			q.reply <- cancelled
			continue
		}
		keep = append(keep, q)
	}
	m.permWait = keep
	// Also when the question is gone from the screen: this app's own answer
	// was then dropped, and its person should know another client's was used.
	m.tr.add(entry{kind: kindNote, text: "answered in another client", ofCall: true})
	m.permNext()
	m.layout()
}

// permNext shows the oldest waiting question when none is shown.
func (m *model) permNext() {
	if m.perm != nil || len(m.permWait) == 0 {
		return
	}
	q := m.permWait[0]
	m.permWait = m.permWait[1:]
	m.permShow(q)
}

// permDrop forgets the questions gone picks (their turn is over, so nobody
// waits on the reply), then shows the next one that is left.
func (m *model) permDrop(gone func(acp.SessionId) bool) {
	if m.perm != nil && gone(m.perm.req.SessionId) {
		m.perm = nil
	}
	keep := m.permWait[:0]
	for _, q := range m.permWait {
		if !gone(q.req.SessionId) {
			keep = append(keep, q)
		}
	}
	m.permWait = keep
	m.permNext()
}

// permTurnOver is the main session's turn ending: its questions, and its
// sub-agents', are over. A fork's turn is its own, so its question stays.
func (m *model) permTurnOver() {
	m.permDrop(func(sid acp.SessionId) bool { return m.parkedByID(sid) == nil })
}

// permEnterDelay is how long a question must be on screen with no key
// pressed before enter answers it: someone typing a message when the
// question comes up goes on typing, and the enter meant to send it must not
// allow a command they did not read.
const permEnterDelay = 700 * time.Millisecond

// permKey answers the agent's question: the number of an option, or the
// first letter of one of its kinds. Enter allows once, the answer most
// often given, once the question has been up for permEnterDelay with no
// other key pressed; any key that does not answer starts that wait again.
func (m *model) permKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	opts := m.perm.req.Options
	choose := func(i int) (tea.Model, tea.Cmd) {
		m.perm.reply <- acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(opts[i].OptionId)}
		m.tr.add(entry{kind: kindNote, text: "answered: " + opts[i].Name, ofCall: true})
		m.perm = nil
		m.permNext()
		m.layout()
		return m, nil
	}
	s := k.String()
	if len(s) == 1 && s[0] >= '1' && int(s[0]-'1') < len(opts) {
		return choose(int(s[0] - '1'))
	}
	if s == "enter" && time.Since(m.perm.shown) < permEnterDelay {
		m.perm.shown = time.Now()
		return m, nil
	}
	want := map[string]acp.PermissionOptionKind{
		"y": acp.PermissionOptionKindAllowOnce, "enter": acp.PermissionOptionKindAllowOnce,
		"a": acp.PermissionOptionKindAllowAlways,
		"n": acp.PermissionOptionKindRejectOnce, "esc": acp.PermissionOptionKindRejectOnce,
	}[s]
	if want != "" {
		for i, o := range opts {
			if o.Kind == want {
				return choose(i)
			}
		}
	}
	if s == "ctrl+c" {
		m.cancel()
	}
	if s == "ctrl+o" {
		m.expanded = !m.expanded // shows all of a long command
		m.layout()
	}
	m.perm.shown = time.Now()
	return m, nil
}

func (m *model) permHeight() int {
	if m.perm == nil {
		return 0
	}
	return strings.Count(m.permView(), "\n") + 1
}

func (m *model) permView() string {
	var b strings.Builder
	title, _ := m.perm.req.ToolCall.Title.Value()
	content, hasContent := m.perm.req.ToolCall.Content.Value()
	text := toolText(content)
	head, command, split := strings.Cut(text, "\n\n")
	if strings.HasPrefix(title, "Allow: ") && hasContent && split {
		// The title carries the command for other clients; the content has
		// it in full, so the box does not repeat it. The reason and directory
		// are not clipped with the command, so its tail is not hidden by them.
		b.WriteString(toolSty.Render("Allow this command?") + "\n")
		b.WriteString(head + "\n\n" + m.clip(command) + "\n")
	} else {
		b.WriteString(toolSty.Render(title) + "\n")
		if hasContent {
			b.WriteString(m.clip(text) + "\n")
		}
	}
	enter := true
	for i, o := range m.perm.req.Options {
		name := o.Name
		if enter && o.Kind == acp.PermissionOptionKindAllowOnce {
			name += " (enter)" // the first such option is the one enter picks
			enter = false
		}
		b.WriteString(fmt.Sprintf("%d) %s   ", i+1, name))
	}
	if n := len(m.permWait); n > 0 {
		b.WriteString("\n" + italic.Render(fmt.Sprintf("%d more to answer after this one", n)))
	}
	w := max(m.width-4, 20)
	return boxSty.Width(w + boxBorder).Render(strings.TrimRight(b.String(), " "))
}

// clip is a question's text, cut to its first lines unless ctrl+o shows all.
func (m *model) clip(s string) string {
	if m.expanded {
		// Never taller than the terminal: the title, reason and options stay
		// on screen, so the rest of the command is cut, with its count.
		// The budget counts screen rows, so the text is wrapped to the box's
		// inner width first.
		inner := max(max(m.width-4, 20)-boxSty.GetHorizontalFrameSize(), 1)
		s = lipgloss.NewStyle().Width(inner).Render(strings.TrimRight(s, "\n"))
		return clipLines(s, max(m.height-16, 5), "")
	}
	return clipLines(s, 10, " (ctrl+o shows all)")
}

func clipLines(s string, n int, hint string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… %d more lines%s", len(lines)-n, hint)
}

// render draws the whole conversation.
func (m *model) render() string {
	w := max(m.width, 20)
	wrap := lipgloss.NewStyle().Width(w)
	var parts []string
	// A replayed call that never got its result stays in progress: only a
	// session at work can have a command running.
	working := m.busy || m.shell
	if m.viewing != nil {
		working = m.viewing.state == "running" || m.viewing.pending > 0
	}
	entries := m.cur().entries
	// Finished work (commands, reasoning) is folded into a line, so prompts,
	// replies and the command that runs stand out. ctrl+o shows everything.
	folded := make([]bool, len(entries))
	if !m.expanded {
		folded = foldedEntries(entries, working)
	}
	// dir is where the last call shown ran, "" for the session's directory:
	// a call that starts with cd shows the directory only when it changes.
	dir := ""
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if folded[i] {
			j := i
			for j < len(entries) && folded[j] {
				j++
			}
			parts = append(parts, wrap.Render(dim.Render(foldLine(entries[i:j]))))
			for _, f := range entries[i:j] {
				if f.kind == kindTool {
					dir, _ = splitCd(f.title)
				}
			}
			i = j - 1
			continue
		}
		switch e.kind {
		case kindUser:
			parts = append(parts, renderUser(e.text, w))
		case kindAgent:
			parts = append(parts, m.md.render(strings.TrimRight(e.text, "\n"), w))
		case kindThought:
			parts = append(parts, wrap.Render(italic.Render(strings.TrimRight(e.text, "\n"))))
		case kindNote:
			parts = append(parts, wrap.Render(dim.Render(e.text)))
		case kindHelp:
			parts = append(parts, m.helpView(w))
		case kindError:
			parts = append(parts, wrap.Render(failSty.Render("error: "+e.text)))
		case kindTool:
			parts = append(parts, m.renderTool(e, wrap, working, &dir))
		}
	}
	return strings.Join(parts, "\n\n")
}

// lastPrompt is the index of the last user entry that started a turn (not a
// steer, which belongs to the turn it steered), or -1.
func lastPrompt(entries []entry) int {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].kind == kindUser && !entries[i].steer {
			return i
		}
	}
	return -1
}

// foldedEntries says which entries are folded: the commands and reasoning that
// are done. While a turn works, what stays is the commands that run and the
// newest entry. A command the user ran with "!" stays until the next prompt:
// its output is what they asked to see.
func foldedEntries(entries []entry, working bool) []bool {
	folded := make([]bool, len(entries))
	last := lastPrompt(entries)
	newest := -1
	if working {
		// A steer waits below the work it steers.
		newest = len(entries) - 1
		for newest >= 0 && entries[newest].kind == kindUser && entries[newest].steer {
			newest--
		}
	}
	for i, e := range entries {
		running := working && e.kind == kindTool && (e.status == acp.ToolCallStatusInProgress || e.status == acp.ToolCallStatusPending)
		own := i > 0 && i-1 == last && e.kind == kindTool && strings.HasPrefix(entries[last].text, "!")
		folded[i] = folds(e) && (i < last || !running && !own && i != newest)
	}
	return folded
}

// folds says whether an entry is of the kind that folds: a command, reasoning,
// or a note about a command.
func folds(e entry) bool {
	return e.kind == kindTool || e.kind == kindThought || (e.kind == kindNote && e.ofCall)
}

// foldLine is the line that stands for folded entries.
func foldLine(es []entry) string {
	var tools, failed, thoughts int
	for _, e := range es {
		switch e.kind {
		case kindTool:
			tools++
			if e.status == acp.ToolCallStatusFailed {
				failed++
			}
		case kindThought:
			thoughts++
		}
	}
	var what []string
	if tools > 0 {
		s := fmt.Sprintf("%d %s", tools, plural(tools, "command", "commands"))
		if failed > 0 {
			s += fmt.Sprintf(" (%d failed)", failed)
		}
		what = append(what, s)
	}
	if thoughts > 0 {
		what = append(what, fmt.Sprintf("%d %s", thoughts, plural(thoughts, "thought", "thoughts")))
	}
	if len(what) == 0 {
		what = append(what, fmt.Sprintf("%d %s", len(es), plural(len(es), "note", "notes")))
	}
	return "▸ " + strings.Join(what, ", ") + " (ctrl+o shows them)"
}

// renderUser draws a user entry as a full-width block with a gray background
// on every line; the "> " label keeps its colour and bold.
func renderUser(text string, w int) string {
	const label = "> "
	lines := strings.Split(lipgloss.NewStyle().Width(w).Render(label+text), "\n")
	for i, l := range lines {
		if i == 0 {
			l = strings.TrimPrefix(l, label)
			lines[i] = userSty.Background(userBg()).Render(label) + userText().Render(l)
			continue
		}
		lines[i] = userText().Render(l)
	}
	return strings.Join(lines, "\n")
}

var helpKeys = [][2]string{
	{"enter", "send the message"},
	{"shift+enter", "new line (Ghostty, kitty, WezTerm, iTerm2 and others; not through every multiplexer)"},
	{"alt+enter, ctrl+j", "new line in any terminal"},
	{"esc", "stop the turn (in a sub-agent's view: stop that sub-agent)"},
	{"ctrl+b", "move running commands to the background (idle: page up)"},
	{"ctrl+o", "show everything: finished commands and thoughts, all command output"},
	{"tab or →", "take the suggested message shown in the empty input"},
	{"pgup/pgdn", "scroll a page"},
	{"up/down, mouse wheel", "scroll (arrows move the cursor in a multi-line message)"},
	{"!<command>", "run a shell command yourself, with no model call; the model sees its output next turn"},
	{"@<name>", "complete a file's path (up/down choose, tab or enter takes it)"},
	{"/help", "show this list"},
	{"/quit or ctrl+c", "leave"},
}

// helpView draws the key list in a box, in the normal text colour.
func (m *model) helpView(w int) string {
	var b strings.Builder
	b.WriteString(lipgloss.NewStyle().Bold(true).Render("Keys") + "\n")
	kw := 0
	for _, k := range helpKeys {
		kw = max(kw, lipgloss.Width(k[0]))
	}
	for _, k := range helpKeys {
		b.WriteString(lipgloss.NewStyle().Bold(true).Width(kw+2).Render(k[0]) + k[1] + "\n")
	}
	b.WriteString("\n" + lipgloss.NewStyle().Bold(true).Render("Commands") + "\n")
	cw := 0
	cmds := builtins
	for _, c := range cmds {
		cw = max(cw, len(c.Name)+1)
	}
	for _, c := range cmds {
		b.WriteString(lipgloss.NewStyle().Bold(true).Width(cw+2).Render("/"+c.Name) + firstLine(c.Description) + "\n")
	}
	if n := len(m.commands); n == 1 {
		b.WriteString("1 skill: type / to list them, keep typing to filter\n")
	} else if n > 1 {
		b.WriteString(fmt.Sprintf("%d skills: type / to list them, keep typing to filter\n", n))
	}
	b.WriteString("\nA message sent while the agent works steers it.")
	return boxSty.Width(max(w-4, 20) + boxBorder).Render(b.String())
}

// splitCd splits a command title that starts with "cd <dir> && " (or ";")
// into the directory and the rest; dir is "" when it does not.
func splitCd(title string) (dir, rest string) {
	t, ok := strings.CutPrefix(title, "cd ")
	if !ok {
		return "", title
	}
	for _, sep := range []string{" && ", "; "} {
		if d, r, ok := strings.Cut(t, sep); ok && d != "" && !strings.ContainsAny(d, "&;|") && strings.TrimSpace(r) != "" {
			return strings.Trim(d, `"'`), r
		}
	}
	return "", title
}

// renderTool draws a call. Its "cd <dir> && " is left out unless ctrl+o
// shows everything, and the directory is named, dim, only when it is not
// where the call before it ran (*dir, updated).
func (m *model) renderTool(e entry, wrap lipgloss.Style, working bool, dir *string) string {
	mark, sty := "●", toolSty
	switch e.status {
	case acp.ToolCallStatusCompleted:
		sty = okSty
	case acp.ToolCallStatusFailed:
		sty = failSty
	}
	d, cmd := splitCd(e.title)
	where := ""
	if m.expanded {
		cmd = e.title
		if e.command != "" {
			cmd = e.command // all of it, lines and all
		}
	} else if d != *dir && d != "" {
		where = dim.Render("  in " + d)
	}
	if !m.expanded && e.command != "" {
		cmd = collapsedCommand(cmd, e.command)
	}
	*dir = d
	s := sty.Render(mark) + " " + toolSty.Render("$ "+cmd) + where
	running := working && e.status == acp.ToolCallStatusInProgress
	// ctrl+b is offered where it applies: under the command it moves.
	const bg = "  ctrl+b backgrounds it"
	if running && strings.TrimSpace(e.text) == "" {
		// Output streams in as the command writes it; until then say so, or
		// ctrl-o seems to show only the commands before this one.
		return wrap.Render(s + "\n" + dim.Render("  no output yet") + "\n" + dim.Render(bg))
	}
	if out := strings.TrimRight(e.text, "\n"); out != "" {
		lines := strings.Split(out, "\n")
		if !m.expanded && len(lines) > toolTail {
			s += "\n" + dim.Render(fmt.Sprintf("  … %d earlier lines (ctrl+o shows all)", len(lines)-toolTail))
			lines = lines[len(lines)-toolTail:]
		}
		for _, l := range lines {
			s += "\n" + dim.Render("  "+l)
		}
	}
	for _, l := range m.renderDiffs(e.diffs) {
		s += "\n" + l
	}
	if running {
		s += "\n" + dim.Render(bg)
	}
	return wrap.Render(s)
}

func (m *model) statusLine() string {
	var parts []string
	if sb := m.viewing; sb != nil {
		st := "ready"
		switch {
		case sb.state == "running":
			st = "working"
			if sb.joinWait {
				st += " · joins when the turn ends"
			}
		case sb.state != "" && sb.state != "done":
			st = sb.state
		}
		parts = append(parts, fmt.Sprintf("agent %d · %s", sb.n, st))
		if m.mainReady {
			parts = append(parts, "main is ready")
		}
	} else {
		switch {
		case m.connecting:
			parts = append(parts, "starting…")
		case m.sid == "":
			parts = append(parts, "no session")
		case m.sess.working != "":
			parts = append(parts, m.sess.working)
		case m.cancelling:
			parts = append(parts, "stopping…")
		case m.perm != nil:
			parts = append(parts, "waiting for you")
		case m.busy && m.agentStatus != "":
			parts = append(parts, m.agentStatus)
		}
		// "working" and "ready" are not said here: the line above the
		// input already says whether a turn runs.
		if len(m.parents) > 0 {
			parts = append(parts, "side thread")
		}
	}
	if l := m.sess.label(); l != "" && m.viewing == nil {
		parts = append(parts, l)
	}
	if m.viewing == nil && m.sid != "" {
		if dir := cmp.Or(m.sessionCwd, m.opts.cwd); dir != "" {
			parts = append(parts, shortDir(dir))
		}
	}
	if u := m.cur().usage; u.known {
		parts = append(parts, fmt.Sprintf("context %dk/%dk", u.used/1000, u.size/1000), costText(u.cost))
	}
	return footerSt.Width(max(m.width, 1)).Render(strings.Join(parts, " · "))
}

// View is the screen: the text from render, on the alternate screen, with mouse
// reports for clicks, wheel and motion with a button down, and focus reports.
func (m *model) View() tea.View {
	v := tea.NewView(m.screen())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.ReportFocus = true
	return v
}

// screen is the text of the screen.
func (m *model) screen() string {
	if !m.ready {
		return "starting…"
	}
	bottom := inputSty.Render(m.input.View())
	if m.perm != nil {
		bottom = m.permView()
	} else if m.quitAsk != nil {
		bottom = m.quitView()
	} else if m.jobView != nil {
		return m.vp.View() + "\n" + m.activityLine() + "\n" + m.jobViewView() + "\n" + m.statusLine()
	}
	if line := m.queueLine(); line != "" {
		bottom = line + "\n" + bottom
	}
	footerExtra := ""
	if !m.agentsOpen { // the open list already shows the jobs and agents
		if line := m.jobsLine(); line != "" {
			footerExtra += "\n" + line
		}
		if line := m.agentsLine(); line != "" {
			footerExtra += "\n" + line
		}
	}
	// The footer is last on every screen, under the input or the question.
	return m.vp.View() + "\n" + m.activityLine() + "\n" + m.completionView() + bottom + "\n" + m.statusLine() + footerExtra + m.agentsListView()
}

// activityLine is the line between the conversation and the status bar. It
// says what the session on screen is doing, where the eye is, as Claude Code
// does: a running turn with its time and tokens, or how long the last one
// took; and scrolled up, how much is below and how to get there.
func (m *model) activityLine() string {
	var parts []string
	if t := m.activityText(); t != "" {
		parts = append(parts, t)
	}
	if !m.vp.AtBottom() {
		n := m.vp.TotalLineCount() - m.vp.YOffset() - m.vp.Height()
		parts = append(parts, toolSty.Render(fmt.Sprintf("↓ %d more lines below · pgdown or scroll down", n)))
	}
	if len(parts) == 0 {
		return ""
	}
	// Cut short, not wrapped: a second line would push the view off the top.
	return lipgloss.NewStyle().MaxWidth(max(m.width, 1)).Render(" " + strings.Join(parts, dim.Render(" · ")))
}

func (m *model) activityText() string {
	frame := func(since time.Time) string {
		return workFrames[int(time.Since(since)/time.Second)%len(workFrames)]
	}
	const keys = " · esc stops"
	if sb := m.viewing; sb != nil {
		if sb.state != "running" {
			return ""
		}
		t := fmt.Sprintf("agent %d working…", sb.n)
		if !sb.since.IsZero() {
			t += " (" + workText(time.Since(sb.since), sb.streamed) + keys + ")"
		}
		return workSty.Render(frame(sb.since) + " " + t)
	}
	switch {
	case m.sid == "" || m.connecting:
		return ""
	case m.perm != nil:
		return workSty.Render("? Waiting for your answer")
	case m.cancelling:
		return workSty.Render(frame(m.busySince) + " Stopping…")
	case m.sess.working != "":
		return workSty.Render(frame(m.busySince) + " " + m.sess.working)
	case m.busy:
		verb := "Working"
		if m.agentStatus != "" {
			verb = strings.ToUpper(m.agentStatus[:1]) + m.agentStatus[1:]
		}
		return workSty.Render(frame(m.busySince) + " " + verb + "… (" + workText(time.Since(m.busySince), m.streamed) + keys + ")")
	case !m.lastDone.IsZero():
		verb := "Worked"
		if m.turnFailed {
			verb = "Failed after working"
		}
		return dim.Render(fmt.Sprintf("✻ %s for %s · done %s", verb, workText(m.lastTook, 0), m.lastDone.Format("3:04 PM")))
	}
	return ""
}

// agentDied says the conversation ended because the agent process did.
func (m *model) agentDied() bool {
	n := len(m.tr.entries)
	return n > 0 && m.tr.entries[n-1].kind == kindError
}

// hangUp ends the connection to the agent by closing its input. Quitting
// without keeping the agent cancels what runs first: the agent holds the end
// of its input back until a running turn is answered, and a cancelled turn
// saves the messages queued behind it.
func (m *model) hangUp(in io.Closer) {
	if m.kept == 0 {
		m.cancelRunning()
	}
	in.Close()
}

// cancelRunning sends session/cancel for the main session (unless its turn is
// another client's) and for every fork with a turn running. It is for quitting without keeping the agent: the
// agent waits for a running turn before it ends, so the turn is stopped first.
// The notifications are written before it returns.
func (m *model) cancelRunning() {
	ids := []acp.SessionId{}
	// A turn heard of (woken: another client's prompt) is not this app's to stop.
	if m.sid != "" && !m.wokenBusy {
		ids = append(ids, m.sid)
	}
	for _, s := range m.subs {
		if s.fork && s.state == "running" {
			ids = append(ids, s.id)
		}
	}
	for _, id := range ids {
		_ = m.conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id})
	}
}

// maxInputRows is the most rows the input grows to; past it, it scrolls.
const maxInputRows = 10

// inputRows is how many rows the typed text takes at the input's width, with
// words wrapped as the text box wraps them. At least one.
func inputRows(text string, width int) int {
	if width < 1 {
		return 1
	}
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		n, col := 1, 0
		for _, w := range strings.Fields(line) {
			l := lipgloss.Width(w)
			if col > 0 && col+1+l > width {
				n++
				col = 0
			}
			if col > 0 {
				col++
			}
			for l > width { // a word longer than the row breaks across rows
				n++
				l -= width
			}
			col += l
		}
		// Trailing spaces keep the cursor on the row; one more can start a row.
		if t := strings.TrimRight(line, " "); len(t) < len(line) && col+len(line)-len(t) > width {
			n++
		}
		rows += n
	}
	return max(rows, 1)
}

// fitInput makes the input as tall as what is typed, so it grows with the text
// instead of scrolling inside a fixed box.
func (m *model) fitInput() {
	if m.width == 0 {
		return
	}
	h := m.inputHeightFor(m.input.Value())
	if h != m.input.Height() {
		m.input.SetHeight(h)
		m.layout()
	}
}

// inputHeightFor is how tall the input is with text in it.
func (m *model) inputHeightFor(text string) int {
	// room is left for the conversation: at most a third of the screen
	limit := max(min(maxInputRows, m.height/3), 1)
	w := m.input.Width() - 2 // the prompt mark
	return min(inputRows(text, w), limit)
}

// growInputFor makes the input as tall as it will be once pasted is in it,
// before it goes in. The text box scrolls to keep the cursor in view only
// while it takes the text: grown after, it shows the rows the one-row box had
// scrolled to (the blank ones past the end) or the top, without the cursor.
func (m *model) growInputFor(pasted string) {
	if m.width == 0 {
		return
	}
	if h := m.inputHeightFor(m.input.Value() + pasted); h > m.input.Height() {
		m.input.SetHeight(h)
		m.layout()
	}
}

// inputColumn is the cursor's column in its line of the input, in runes.
func (m *model) inputColumn() int {
	li := m.input.LineInfo()
	return li.StartColumn + li.ColumnOffset
}

// atLineEnd says whether the cursor is at the end of a line of the input that
// has another line after it.
func (m *model) atLineEnd() bool {
	lines := strings.Split(m.input.Value(), "\n")
	row := m.input.Line()
	return row < len(lines)-1 && m.inputColumn() >= len([]rune(lines[row]))
}

// shortDir is a directory for the footer: the home directory as ~, and the
// end of it when it is long.
func shortDir(dir string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rest, ok := strings.CutPrefix(dir, home); ok && (rest == "" || rest[0] == '/') {
			dir = "~" + rest
		}
	}
	const maxW = 40
	if r := []rune(dir); len(r) > maxW {
		dir = "…" + string(r[len(r)-maxW+1:])
	}
	return dir
}
