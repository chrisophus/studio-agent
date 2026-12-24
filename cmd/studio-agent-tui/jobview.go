package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

// jobDetail is one job as the agent describes it (agent.JobDetail).
type jobDetail struct {
	ID       int     `json:"id"`
	Name     string  `json:"name"`
	Command  string  `json:"command"`
	Watch    string  `json:"watch"`
	State    string  `json:"state"`
	Exit     int     `json:"exit"`
	Seconds  float64 `json:"seconds"`
	Draining bool    `json:"draining"`
	Done     bool    `json:"done"`
	Log      string  `json:"log"`
	Output   string  `json:"output"`
}

type (
	// jobsInfoMsg is the agent's answer to the jobs poll: the running jobs'
	// labels and, from an agent that has them, every job's details.
	jobsInfoMsg struct {
		jobs    []string
		details []jobDetail
	}
	// jobViewMsg is a fresh look at the job on screen, with its output.
	jobViewMsg struct {
		id     int
		detail *jobDetail
		err    error
	}
	jobViewTickMsg struct{ id int }
	jobStoppedMsg  struct {
		id  int
		err error
	}
)

// jobViewPoll is how often the job on screen is asked for again.
var jobViewPoll = time.Second

// jobView is the open job details panel.
type jobView struct {
	id     int
	detail *jobDetail
	err    string
}

func (d jobDetail) label() string {
	if d.Name != "" {
		return fmt.Sprintf("job %d (%s)", d.ID, d.Name)
	}
	return fmt.Sprintf("job %d", d.ID)
}

// stateText is the job's state as the list and the panel show it.
func (d jobDetail) stateText() string {
	switch d.State {
	case "running":
		return "running"
	case "stopped":
		return "stopped"
	}
	s := fmt.Sprintf("exited %d", d.Exit)
	if d.Draining {
		s += ", a process it started still runs"
	}
	return s
}

func (d jobDetail) runtime() string {
	return (time.Duration(d.Seconds) * time.Second).String()
}

// listLine is the job's line in the agents and jobs list.
func (d jobDetail) listLine() string {
	return fmt.Sprintf("%s · %s · %s · %s", d.label(), d.stateText(), d.runtime(), oneLine(d.Command))
}

// openJob opens the panel for job id and asks for its output.
func (m *model) openJob(id int) tea.Cmd {
	m.jobView = &jobView{id: id}
	for i := range m.jobs {
		if m.jobs[i].ID == id {
			d := m.jobs[i]
			m.jobView.detail = &d
		}
	}
	m.layout()
	return m.fetchJob(id)
}

// fetchJob asks the agent for job id with its output.
func (m *model) fetchJob(id int) tea.Cmd {
	sid := m.sid
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		raw, err := m.conn.CallExtension(ctx, "_studio-agent/jobs", map[string]any{"sessionId": sid, "details": true, "output": true})
		var r struct {
			Details []jobDetail `json:"details"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err != nil {
			return jobViewMsg{id: id, err: err}
		}
		for i := range r.Details {
			if r.Details[i].ID == id {
				return jobViewMsg{id: id, detail: &r.Details[i]}
			}
		}
		return jobViewMsg{id: id, err: fmt.Errorf("the agent no longer has job %d", id)}
	}
}

func (m *model) stopJob(id int) tea.Cmd {
	sid := m.sid
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, err := m.conn.CallExtension(ctx, "_studio-agent/job_stop", map[string]any{"sessionId": sid, "id": id})
		return jobStoppedMsg{id: id, err: err}
	}
}

// jobViewUpdate handles the panel's messages; ok is false for others.
func (m *model) jobViewUpdate(msg tea.Msg) (cmd tea.Cmd, ok bool) {
	switch msg := msg.(type) {
	case jobViewMsg:
		if m.jobView == nil || m.jobView.id != msg.id {
			return nil, true
		}
		if msg.err != nil {
			m.jobView.err = msg.err.Error()
		} else {
			m.jobView.detail, m.jobView.err = msg.detail, ""
		}
		m.layout()
		id := msg.id
		return tea.Tick(jobViewPoll, func(time.Time) tea.Msg { return jobViewTickMsg{id} }), true
	case jobViewTickMsg:
		if m.jobView == nil || m.jobView.id != msg.id || m.conn == nil {
			return nil, true
		}
		return m.fetchJob(msg.id), true
	case jobStoppedMsg:
		if msg.err != nil {
			m.note(fmt.Sprintf("could not stop job %d: %v", msg.id, msg.err))
		} else {
			m.note(fmt.Sprintf("stopped job %d; the agent is told with your next message", msg.id))
		}
		if m.jobView != nil && m.jobView.id == msg.id && m.conn != nil {
			return tea.Batch(m.fetchJob(msg.id), m.fetchJobs()), true
		}
		return nil, true
	}
	return nil, false
}

// jobViewKey handles keys while the panel is open: left goes back to the
// list, esc, enter and space close both, x stops the job.
func (m *model) jobViewKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "left":
		m.jobView = nil
		m.layout()
	case "esc", "enter", "space", " ":
		m.jobView, m.agentsOpen = nil, false
		m.layout()
	case "x":
		if d := m.jobView.detail; d != nil && d.State == "running" || d != nil && d.Draining {
			return m, m.stopJob(m.jobView.id)
		}
	case "ctrl+c":
		m.jobView, m.agentsOpen = nil, false
		m.layout()
	}
	return m, nil
}

// jobOutputLines is how many lines of output the panel shows.
func (m *model) jobOutputLines() int {
	return min(max(m.height/2-8, 3), 20)
}

func (m *model) jobViewHeight() int {
	return strings.Count(m.jobViewView(), "\n") + 1
}

// jobViewView is the panel: state, runtime, command, the end of the output
// in a box, and the keys.
func (m *model) jobViewView() string {
	v := m.jobView
	w := max(m.width, 30)
	var b strings.Builder
	b.WriteString(userSty.Render("Job details") + "\n\n")
	d := v.detail
	if d == nil {
		b.WriteString(dim.Render("loading…") + "\n")
	} else {
		state := d.stateText()
		switch {
		case d.State == "running":
			state = okSty.Render(state)
		case d.State == "exited" && d.Exit != 0:
			state = failSty.Render(state)
		}
		field := func(name, value string) {
			b.WriteString(dim.Render(fmt.Sprintf("%-9s", name)) + value + "\n")
		}
		field("Job:", d.label())
		field("Status:", state)
		field("Runtime:", d.runtime())
		field("Command:", cut(d.Command, max(w-12, 10)))
		if d.Watch != "" {
			field("Watch:", cut(d.Watch, max(w-12, 10)))
		}
		field("Log:", d.Log)
		b.WriteString("\n")
		n := m.jobOutputLines()
		lines := []string{}
		if out := strings.TrimRight(d.Output, "\n"); out != "" {
			lines = strings.Split(out, "\n")
		}
		shown := lines
		if len(shown) > n {
			shown = shown[len(shown)-n:]
		}
		body := make([]string, n)
		for i := range body {
			if i < len(shown) {
				body[i] = cut(shown[i], max(w-6, 10))
			}
		}
		b.WriteString(boxSty.Width(max(w-4, 20)+boxBorder).Render(strings.Join(body, "\n")) + "\n")
		switch {
		case len(lines) == 0:
			b.WriteString(dim.Render("no output yet") + "\n")
		case len(lines) > n:
			b.WriteString(italic.Render(fmt.Sprintf("Showing the last %d of %d lines (the whole output is in the log)", n, len(lines))) + "\n")
		default:
			b.WriteString(italic.Render(fmt.Sprintf("Showing %d %s", len(lines), plural(len(lines), "line", "lines"))) + "\n")
		}
	}
	if v.err != "" {
		b.WriteString(failSty.Render(v.err) + "\n")
	}
	keys := "← to go back · esc/enter/space to close"
	if d != nil && (d.State == "running" || d.Draining) {
		keys += " · x to stop"
	}
	b.WriteString("\n" + dim.Render(keys))
	return b.String()
}
