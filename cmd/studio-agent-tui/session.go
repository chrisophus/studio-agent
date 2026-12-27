package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	acp "github.com/coder/acp-go-sdk"
)

// Extension methods the TUI calls on the agent (the first two it checks for at
// initialize; an agent without the last answers method not found).
const (
	contextMethod = "_studio-agent/context"
	compactMethod = "_studio-agent/compact"
	runMethod     = "_studio-agent/run"
)

// choice is one value of a config option.
type choice struct{ value, name string }

// sessState is what the TUI knows of the session's model, effort and context.
type sessState struct {
	hasOpts    bool
	model      string // current value of the model option
	effort     string
	modelVals  []choice
	effortVals []choice
	ctxOK      bool   // the agent declares _studio-agent/context
	compactOK  bool   // ... and _studio-agent/compact
	forkOK     bool   // the agent forks sessions (session/fork)
	joinOK     bool   // ... and declares _studio-agent/join
	undoOK     bool   // ... and _studio-agent/undo
	working    string // "compacting", "trimming context", or ""
	pickKind   string // "model", "effort" or "session" while a list is open
	pickIdx    int
	// found is what /resume lists, foundVals its lines.
	found     []acp.SessionInfo
	foundVals []choice
}

func metaTrue(m acp.Meta, key string) bool {
	var b bool
	raw, ok := m[key]
	return ok && json.Unmarshal(raw, &b) == nil && b
}

func metaInt(m acp.Meta, key string) int {
	var n int
	if raw, ok := m[key]; ok && json.Unmarshal(raw, &n) == nil {
		return n
	}
	return 0
}

// apply takes the options an agent sent; they replace what was known.
func (s *sessState) apply(opts []acp.SessionConfigOption) {
	s.hasOpts = len(opts) > 0
	for _, o := range opts {
		sel := o.Select
		if sel == nil {
			continue
		}
		var vals []choice
		if u := sel.Options.Ungrouped; u != nil {
			for _, v := range *u {
				vals = append(vals, choice{string(v.Value), v.Name})
			}
		}
		if g := sel.Options.Grouped; g != nil {
			for _, grp := range *g {
				for _, v := range grp.Options {
					vals = append(vals, choice{string(v.Value), v.Name})
				}
			}
		}
		switch sel.Id {
		case "model":
			s.model, s.modelVals = string(sel.CurrentValue), vals
		case "effort":
			s.effort, s.effortVals = string(sel.CurrentValue), vals
		}
	}
}

func (s *sessState) vals(kind string) []choice {
	switch kind {
	case "model":
		return s.modelVals
	case "session":
		return s.foundVals
	}
	return s.effortVals
}

func (s *sessState) current(kind string) string {
	switch kind {
	case "model":
		return s.model
	case "session":
		return "" // the one on screen is not listed
	}
	return s.effort
}

// modelID is the model id of a tier ("strong: claude-opus-5-5" gives
// "opus-5-5"); with an unknown tier, the tier itself.
func (s *sessState) modelID(tier string) string {
	for _, c := range s.modelVals {
		if c.value == tier {
			_, id, ok := strings.Cut(c.name, ": ")
			if !ok {
				id = c.name
			}
			return strings.TrimPrefix(id, "claude-")
		}
	}
	return tier
}

// label is the model and effort for the status line, or "".
func (s *sessState) label() string {
	if s.model == "" {
		return ""
	}
	l := s.modelID(s.model)
	if s.effort != "" && s.effort != "default" {
		l += " " + s.effort
	}
	return l
}

// tierOf maps what the user typed (a tier name, or a model id) to a value.
func (s *sessState) valueOf(kind, typed string) (string, bool) {
	for _, c := range s.vals(kind) {
		if c.value == typed {
			return c.value, true
		}
	}
	if kind == "model" {
		for _, c := range s.modelVals {
			if s.modelID(c.value) == typed || strings.HasSuffix(c.name, ": "+typed) {
				return c.value, true
			}
		}
	}
	return "", false
}

func kTokens(n int64) string { return fmt.Sprintf("%dk", n/1000) }

type (
	setDoneMsg struct {
		sid      acp.SessionId
		kind     string
		from, to string // values before and after
		resp     acp.SetSessionConfigOptionResponse
		err      error
		trim     bool
	}
	ctxMsg struct {
		info ctxInfo
		err  error
	}
	compactMsg struct {
		r   compactReply
		err error
	}
	clearMsg struct {
		old, sid acp.SessionId
		closed   bool // the old session was closed, which stops its jobs
		opts     []acp.SessionConfigOption
		err      error
	}
)

type ctxInfo struct {
	Used        int64 `json:"used"`
	Limit       int64 `json:"limit"`
	WarnAt      int64 `json:"warnAt"`
	CompactAt   int64 `json:"compactAt"`
	Messages    int   `json:"messages"`
	Compactions int   `json:"compactions"`
	Parts       map[string]struct {
		Tokens int64 `json:"tokens"`
	} `json:"parts"`
}

type compactReply struct {
	Before  int64   `json:"before"`
	After   int64   `json:"after"`
	Cost    float64 `json:"costUSD"`
	Skipped string  `json:"skipped"`
}

func (m *model) setOption(kind, value string, trim bool) tea.Cmd {
	sid, from := m.sid, m.sess.current(kind)
	if kind == "model" && trim {
		m.sess.working = "trimming context"
	}
	return func() tea.Msg {
		req := &acp.SetSessionConfigOptionValueId{SessionId: sid, ConfigId: acp.SessionConfigId(kind), Value: acp.SessionConfigValueId(value)}
		if kind == "model" && !trim {
			req.Meta = acp.Meta{"trim": json.RawMessage("false")}
		}
		resp, err := m.conn.SetSessionConfigOption(context.Background(), acp.SetSessionConfigOptionRequest{ValueId: req})
		return setDoneMsg{sid: sid, kind: kind, from: from, to: value, resp: resp, err: err, trim: trim}
	}
}

func (m *model) setDone(msg setDoneMsg) {
	m.sess.working = ""
	if msg.err != nil {
		m.note(errText(msg.err))
		return
	}
	before := m.sess.modelID(msg.from)
	if msg.kind == "effort" {
		before = msg.from
	}
	m.sess.apply(msg.resp.ConfigOptions)
	after := m.sess.modelID(msg.to)
	text := "model: " + before + " → " + after
	if msg.kind == "effort" {
		text = "effort: " + before + " → " + msg.to
	} else if !msg.trim {
		text += " · context kept"
	} else if raw, ok := msg.resp.Meta["trim"]; ok {
		var t struct {
			Before  int64   `json:"before"`
			After   int64   `json:"after"`
			Cost    float64 `json:"costUSD"`
			Skipped string  `json:"skipped"`
			Error   string  `json:"error"`
		}
		if json.Unmarshal(raw, &t) == nil {
			switch {
			case t.Error != "":
				text += " · trim failed: " + t.Error
			case t.Skipped != "":
				text += " · context kept"
			default:
				text += fmt.Sprintf(" · context %s → %s · %s", kTokens(t.Before), kTokens(t.After), costText(t.Cost))
			}
		}
	}
	m.note(text)
}

// isSessionCommand says whether the line starts one of the commands below.
func isSessionCommand(text string) bool {
	name, _, _ := strings.Cut(text, " ")
	switch name {
	case "/model", "/effort", "/context", "/mcp", "/compact", "/recap", "/undo", "/resume", "/clear", "/fork", "/join":
		return true
	}
	return false
}

// sessionCommand runs /model, /effort, /context, /compact, /undo, /resume,
// /clear, /fork and /join. It reports false for any other text.
func (m *model) sessionCommand(text string) (bool, tea.Cmd) {
	name, rest, _ := strings.Cut(text, " ")
	rest = strings.TrimSpace(rest)
	switch name {
	case "/model", "/effort":
		kind := name[1:]
		if !m.sess.hasOpts || len(m.sess.vals(kind)) == 0 {
			m.note("this agent has no " + kind + " option")
			return true, nil
		}
		if m.busy {
			m.note("the session is working; change the " + kind + " when the turn ends")
			return true, nil
		}
		if rest == "" {
			m.sess.pickKind = kind
			m.sess.pickIdx = 0
			for i, c := range m.sess.vals(kind) {
				if c.value == m.sess.current(kind) {
					m.sess.pickIdx = i
				}
			}
			m.layout()
			return true, nil
		}
		arg, keep := rest, false
		if kind == "model" {
			if a, ok := strings.CutSuffix(rest, " keep"); ok {
				arg, keep = strings.TrimSpace(a), true
			}
		}
		v, ok := m.sess.valueOf(kind, arg)
		if !ok {
			var have []string
			for _, c := range m.sess.vals(kind) {
				have = append(have, c.value)
			}
			m.note(fmt.Sprintf("no %s %q (have %s)", kind, arg, strings.Join(have, ", ")))
			return true, nil
		}
		return true, m.setOption(kind, v, !keep)
	case "/recap":
		if !m.rec.ok {
			m.note("this agent does not give recaps")
			return true, nil
		}
		m.note("asking for a recap…")
		return true, m.recapCmd(true)
	case "/context":
		if !m.sess.ctxOK {
			m.note("this agent does not report its context")
			return true, nil
		}
		sid := m.sid
		return true, func() tea.Msg {
			var info ctxInfo
			raw, err := m.conn.CallExtension(context.Background(), contextMethod, map[string]any{"sessionId": sid})
			if err == nil {
				err = json.Unmarshal(raw, &info)
			}
			return ctxMsg{info, err}
		}
	case "/mcp":
		return true, m.mcpCommand(rest)
	case "/compact":
		if !m.sess.compactOK {
			m.note("this agent cannot compact its context")
			return true, nil
		}
		if m.busy {
			m.note("the session is working; compact when the turn ends")
			return true, nil
		}
		sid := m.sid
		m.sess.working = "compacting"
		return true, func() tea.Msg {
			var r compactReply
			p := map[string]any{"sessionId": sid}
			if rest != "" {
				p["note"] = rest
			}
			raw, err := m.conn.CallExtension(context.Background(), compactMethod, p)
			if err == nil {
				err = json.Unmarshal(raw, &r)
			}
			return compactMsg{r, err}
		}
	case "/fork":
		return true, m.forkCommand(rest)
	case "/join":
		return true, m.joinCommand(rest)
	case "/undo":
		return true, m.undoCommand()
	case "/resume":
		return true, m.resumeCommand(rest)
	case "/clear":
		if len(m.parents) > 0 {
			m.note("this is a side thread; /join returns to the session it came from first")
			return true, nil
		}
		if m.busy {
			m.note("the session is working; clear when the turn ends")
			return true, nil
		}
		old, cwd := m.sid, m.opts.cwd
		if m.sessionCwd != "" {
			cwd = m.sessionCwd
		}
		model, effort := m.sess.model, m.sess.effort
		// A message sent now would go to the session being left, and its reply
		// would not be shown.
		m.sess.working = "starting a new session"
		return true, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			meta := acp.Meta{}
			meta["confirm"], _ = json.Marshal("destructive")
			meta["mode"], _ = json.Marshal("interactive")
			resp, err := m.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: m.mcpServers(), Meta: meta})
			if err != nil {
				return clearMsg{old: old, err: err}
			}
			opts := resp.ConfigOptions
			set := func(kind, value string) {
				if value == "" || err != nil {
					return
				}
				req := &acp.SetSessionConfigOptionValueId{SessionId: resp.SessionId, ConfigId: acp.SessionConfigId(kind), Value: acp.SessionConfigValueId(value)}
				if kind == "model" {
					req.Meta = acp.Meta{"trim": json.RawMessage("false")}
				}
				var r acp.SetSessionConfigOptionResponse
				if r, err = m.conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{ValueId: req}); err == nil {
					opts = r.ConfigOptions
				}
			}
			set("model", model)
			set("effort", effort)
			// The old session's jobs run until it is closed. An agent
			// without session/close is left as it is.
			closed := false
			if err == nil {
				_, cerr := m.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: old})
				closed = cerr == nil
			}
			return clearMsg{old: old, sid: resp.SessionId, opts: opts, err: err, closed: closed}
		}
	}
	return false, nil
}

// sessionMsg handles the answers of the commands above.
func (m *model) sessionMsg(msg tea.Msg) bool {
	switch msg := msg.(type) {
	case setDoneMsg:
		if msg.sid == m.sid {
			m.setDone(msg)
		}
	case ctxMsg:
		if msg.err != nil {
			m.note(errText(msg.err))
			break
		}
		m.cur().add(entry{kind: kindNote, text: m.contextBox(msg.info)})
		m.refresh()
		m.vp.GotoBottom()
	case mcpMsg:
		if msg.err != nil {
			m.note(errText(msg.err))
			break
		}
		m.note(mcpText(msg))
	case compactMsg:
		m.sess.working = ""
		switch {
		case msg.err != nil:
			m.note(errText(msg.err))
		case msg.r.Skipped != "":
			m.note("nothing to compact")
		default:
			m.dropSuggestion(false)
			m.note(fmt.Sprintf("context %s → %s · %s", kTokens(msg.r.Before), kTokens(msg.r.After), costText(msg.r.Cost)))
		}
	case undoMsg:
		m.undone(msg)
	case sessionsMsg:
		m.sessionsListed(msg)
	case clearMsg:
		m.sess.working = ""
		if msg.err != nil {
			m.note("could not start a new session: " + errText(msg.err))
			break
		}
		stopped := msg.closed && len(m.running) > 0
		m.dropSuggestion(false)
		m.sid = msg.sid
		m.tr = transcript{}
		m.subState = subState{subsOn: m.subsOn}
		m.running = nil
		m.sess.apply(msg.opts)
		note := fmt.Sprintf("new session %s; the old one is kept (continue it with -resume %s)", msg.sid, msg.old)
		if stopped {
			note += "; its background jobs were stopped"
		}
		m.note(note)
	default:
		return false
	}
	m.layout()
	return true
}

var partOrder = [][2]string{{"system", "system"}, {"user", "user"}, {"assistant", "assistant"}, {"toolOutput", "tool output"}, {"reasoning", "reasoning"}}

// contextBox is the text of the /context answer; bars scale to the width.
func (m *model) contextBox(c ctxInfo) string {
	pct := 0.0
	if c.Limit > 0 {
		pct = 100 * float64(c.Used) / float64(c.Limit)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "context: %s of %s tokens (%.0f%%)\n", kTokens(c.Used), kTokens(c.Limit), pct)
	fmt.Fprintf(&b, "warning at %s · compaction at %s\n", kTokens(c.WarnAt), kTokens(c.CompactAt))
	fmt.Fprintf(&b, "%d messages · %d compactions\n", c.Messages, c.Compactions)
	barW := max(m.width-30, 10)
	for _, p := range partOrder {
		t := c.Parts[p[0]].Tokens
		n := 0
		if c.Used > 0 {
			n = int(float64(barW) * float64(t) / float64(c.Used))
		}
		fmt.Fprintf(&b, "%-12s %7d %s\n", p[1], t, strings.Repeat("█", min(n, barW)))
	}
	return strings.TrimRight(b.String(), "\n")
}

// pickKey handles keys while a /model or /effort list is open.
func (m *model) pickKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	kind := m.sess.pickKind
	vals := m.sess.vals(kind)
	switch k.String() {
	case "up":
		m.sess.pickIdx = (m.sess.pickIdx + len(vals) - 1) % len(vals)
	case "down":
		m.sess.pickIdx = (m.sess.pickIdx + 1) % len(vals)
	case "esc", "ctrl+c":
		m.sess.pickKind = ""
	case "enter", "k":
		if k.String() == "k" && kind != "model" {
			return m, nil
		}
		v := vals[m.sess.pickIdx].value
		m.sess.pickKind = ""
		if kind == "session" {
			si := m.sess.found[m.sess.pickIdx]
			m.layout()
			return m, m.open(si)
		}
		m.layout()
		return m, m.setOption(kind, v, k.String() == "enter")
	}
	m.layout()
	return m, nil
}

func (m *model) pickHeight() int {
	if m.sess.pickKind == "" {
		return 0
	}
	return min(len(m.sess.vals(m.sess.pickKind)), maxPicks) + 1
}

// maxPicks is how many entries of a list show at once.
const maxPicks = 10

func (m *model) pickView() string {
	kind := m.sess.pickKind
	var lines []string
	hint := "up/down choose · enter set · esc close"
	vals := m.sess.vals(kind)
	switch kind {
	case "model":
		hint = "up/down choose · enter set and trim · k set and keep context · esc close"
	case "session":
		hint = fmt.Sprintf("%d of %d · up/down choose · enter open · esc close", m.sess.pickIdx+1, len(vals))
	}
	// A window that follows the choice.
	first := max(m.sess.pickIdx-maxPicks+1, 0)
	for i := first; i < min(first+maxPicks, len(vals)); i++ {
		c := vals[i]
		line := "  " + c.name
		if c.value == m.sess.current(kind) {
			line = "✓ " + c.name
		}
		// Cut short, not wrapped: the list's height is its number of lines.
		line = lipgloss.NewStyle().MaxWidth(max(m.width-2, 20)).Render(line)
		if i == m.sess.pickIdx {
			line = statusSt.Render(line)
		} else {
			line = dim.Render(line)
		}
		lines = append(lines, line)
	}
	lines = append(lines, dim.Render(hint))
	return strings.Join(lines, "\n") + "\n"
}

// argCompletions are the values of /model and /effort offered after a space.
func (m *model) argCompletions() []acp.AvailableCommand {
	v := m.input.Value()
	for _, kind := range []string{"model", "effort"} {
		rest, ok := strings.CutPrefix(v, "/"+kind+" ")
		if !ok || strings.ContainsAny(rest, " \t\n") {
			continue
		}
		var out []acp.AvailableCommand
		for _, c := range m.sess.vals(kind) {
			if strings.Contains(strings.ToLower(c.value), strings.ToLower(rest)) {
				out = append(out, acp.AvailableCommand{Name: kind + " " + c.value, Description: c.name})
			}
		}
		return out
	}
	return nil
}
