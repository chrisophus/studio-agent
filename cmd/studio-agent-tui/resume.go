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

// /resume lists the sessions kept on disk and puts the chosen one on screen
// in place of this one, which is closed and stays on disk.

const undoMethod = "_studio-agent/undo"

// opening is a session being loaded: its conversation arrives as updates
// before the load is answered, while the old session is still on screen.
type opening struct {
	sid      acp.SessionId
	tr       transcript
	commands []acp.AvailableCommand
	opts     []acp.SessionConfigOption
	woken    bool
}

type (
	sessionsMsg struct {
		list []acp.SessionInfo
		all  bool
		err  error
	}
	openedMsg struct {
		old, sid acp.SessionId
		cwd      string
		resp     acp.LoadSessionResponse
		closed   bool
		held     bool // another agent had it when it was listed
		err      error
	}
	undoMsg struct {
		sid acp.SessionId
		r   undoReply
		err error
	}
)

type undoReply struct {
	Files     []string `json:"files"`
	Request   string   `json:"request"`
	Committed bool     `json:"committed"`
	Left      int      `json:"left"`
}

// resumeCommand runs /resume [id | all].
func (m *model) resumeCommand(arg string) tea.Cmd {
	if len(m.parents) > 0 {
		m.note("this is a side thread; /join returns to the session it came from first")
		return nil
	}
	if stops := m.quitStops(); len(stops) > 0 {
		m.note("changing the session would stop what still runs; wait for it or stop it first:\n" + strings.Join(stops, "\n"))
		return nil
	}
	m.sess.working = "listing sessions"
	cwd := m.workDir()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		req := acp.ListSessionsRequest{}
		if arg == "" {
			req.Cwd = &cwd
		}
		l, err := m.conn.ListSessions(ctx, req)
		if err != nil || arg == "" || arg == "all" {
			return sessionsMsg{l.Sessions, arg == "all", err}
		}
		id := acp.SessionId(sessionID(arg))
		for _, si := range l.Sessions {
			if si.SessionId == id {
				return resumeMsg{si}
			}
		}
		return sessionsMsg{err: fmt.Errorf("there is no session %s", id)}
	}
}

// resumeMsg is the session /resume <id> named, found on disk.
type resumeMsg struct{ si acp.SessionInfo }

// sessionsListed opens the list of sessions to choose from.
func (m *model) sessionsListed(msg sessionsMsg) {
	m.sess.working = ""
	if msg.err != nil {
		m.note("could not list the sessions: " + errText(msg.err))
		return
	}
	m.sess.found, m.sess.foundVals = nil, nil
	for _, si := range msg.list {
		if si.SessionId == m.sid {
			continue
		}
		m.sess.found = append(m.sess.found, si)
		m.sess.foundVals = append(m.sess.foundVals, choice{string(si.SessionId), sessionLine(si, msg.all, time.Now())})
	}
	if len(m.sess.found) == 0 {
		if msg.all {
			m.note("there are no other sessions")
		} else {
			m.note("there are no other sessions in this directory; /resume all lists those of every directory")
		}
		return
	}
	m.sess.pickKind, m.sess.pickIdx = "session", 0
}

// sessionLine is a session in the list: how long ago it changed, its
// directory when the list has several, and its title.
func sessionLine(si acp.SessionInfo, dir bool, now time.Time) string {
	age := "-"
	if si.UpdatedAt != nil {
		if t, err := time.Parse(time.RFC3339, *si.UpdatedAt); err == nil {
			age = ago(now.Sub(t))
		}
	}
	line := fmt.Sprintf("%-8s ", age)
	if dir {
		line += shortDir(si.Cwd) + "  "
	}
	if si.Title != nil {
		line += cleanLine(firstLine(*si.Title))
	} else {
		line += string(si.SessionId)
	}
	if _, held := si.Meta["agent"]; held {
		line += " (running)"
	}
	return line
}

func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", d/time.Minute)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", d/time.Hour)
	}
	return fmt.Sprintf("%dd ago", d/(24*time.Hour))
}

// open loads a session and, once it is there, closes the one on screen.
func (m *model) open(si acp.SessionInfo) tea.Cmd {
	if si.SessionId == m.sid {
		m.note("that session is on screen")
		return nil
	}
	old := m.sid
	m.opening = &opening{sid: si.SessionId}
	m.sess.working = "opening the session"
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		resp, err := m.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: si.SessionId, Cwd: si.Cwd, McpServers: m.mcpServers()})
		msg := openedMsg{old: old, sid: si.SessionId, cwd: si.Cwd, resp: resp, err: err}
		_, msg.held = si.Meta["agent"]
		if err == nil {
			_, cerr := m.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: old})
			msg.closed = cerr == nil
		}
		return msg
	}
}

// openingUpdate takes an update of the session being loaded.
func (m *model) openingUpdate(msg updateMsg) bool {
	o := m.opening
	if o == nil || msg.sid != o.sid {
		return false
	}
	switch {
	case msg.u.AvailableCommandsUpdate != nil:
		o.commands = msg.u.AvailableCommandsUpdate.AvailableCommands
	case msg.u.ConfigOptionUpdate != nil:
		o.opts = msg.u.ConfigOptionUpdate.ConfigOptions
	default:
		o.tr.apply(msg.u)
	}
	return true
}

// opened puts the loaded session on screen.
func (m *model) opened(msg openedMsg) tea.Cmd {
	o := m.opening
	m.opening = nil
	m.sess.working = ""
	defer m.layout()
	if msg.err != nil || o == nil {
		text := "could not open the session: " + errText(msg.err)
		if msg.held {
			text = fmt.Sprintf("another agent still runs that session: quit and join it with studio-agent-tui -resume %s", msg.sid)
		}
		m.note(text)
		return nil
	}
	stopped := msg.closed && len(m.running) > 0
	m.dropSuggestion(false)
	m.sid, m.sessionCwd, m.tr = msg.sid, msg.cwd, o.tr
	m.subState = subState{subsOn: m.subsOn}
	m.running = nil
	m.turnFailed, m.lastDone = false, time.Time{}
	if o.commands != nil {
		m.commands = o.commands
	}
	m.sess.apply(msg.resp.ConfigOptions)
	if o.opts != nil {
		m.sess.apply(o.opts)
	}
	var u struct {
		Used int64   `json:"used"`
		Size int64   `json:"size"`
		Cost float64 `json:"costUSD"`
	}
	if raw, ok := msg.resp.Meta["usage"]; ok && json.Unmarshal(raw, &u) == nil {
		m.tr.usage.used, m.tr.usage.size, m.tr.usage.cost, m.tr.usage.known = u.Used, u.Size, u.Cost, true
	}
	note := fmt.Sprintf("session %s; the one before is kept (/resume %s returns to it)", msg.sid, msg.old)
	if stopped {
		note += "; its background jobs were stopped"
	}
	m.note(note)
	if o.woken {
		// The session is at work on a turn already.
		m.busy, m.wokenBusy, m.unprompted = true, true, true
		return m.startWork()
	}
	return nil
}

// undoCommand runs /undo: the agent puts back the files its last turn changed.
func (m *model) undoCommand() tea.Cmd {
	if !m.sess.undoOK {
		m.note("this agent cannot undo")
		return nil
	}
	if m.busy {
		m.note("the session is working; undo when the turn ends")
		return nil
	}
	sid := m.sid
	m.sess.working = "undoing"
	return func() tea.Msg {
		var r undoReply
		raw, err := m.conn.CallExtension(context.Background(), undoMethod, map[string]any{"sessionId": sid})
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		return undoMsg{sid, r, err}
	}
}

func (m *model) undone(msg undoMsg) {
	m.sess.working = ""
	if msg.err != nil {
		m.note(errText(msg.err))
		return
	}
	n := len(msg.r.Files)
	text := fmt.Sprintf("undid the changes of “%s” to %d %s:", cleanLine(msg.r.Request), n, plural(n, "file", "files"))
	for i, f := range msg.r.Files {
		if i == 20 {
			text += fmt.Sprintf("\n  … %d more", n-i)
			break
		}
		text += "\n  " + cleanLine(f)
	}
	if msg.r.Committed {
		text += "\nThe commits of that turn are still in the history: the files now differ from them."
	}
	if msg.r.Left > 0 {
		text += fmt.Sprintf("\n/undo again goes back one more turn (%d left).", msg.r.Left)
	}
	m.dropSuggestion(false)
	m.note(text)
}
