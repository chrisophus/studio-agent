package main

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

const fourJobs = `{"jobs":["job 4: sleep 99"],"details":[
{"id":3,"command":"make test","state":"exited","exit":1,"seconds":12,"log":"/tmp/3.log"},
{"id":4,"command":"sleep 99","state":"running","seconds":65,"log":"/tmp/4.log","output":"line one\nline two\nline three"}]}`

// feed runs a command and gives its message (each of a batch's) to the
// model, and so on for what that returns; the panel's refresh ticks are
// dropped, so it ends.
func feed(m *model, cmd tea.Cmd) {
	jobViewPoll = time.Millisecond
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			feed(m, c)
		}
	case nil, jobViewTickMsg:
	default:
		_, next := m.Update(msg)
		feed(m, next)
	}
}

// Like Claude Code's monitor details: a job in the list opens a panel with its
// state, runtime, command and output; x stops it, left goes back to the list,
// esc closes both.
func TestJobDetailsPanel(t *testing.T) {
	m, f := subRig(t, true)
	f.jobs = fourJobs
	feed(m, m.fetchJobs())
	if len(m.jobs) != 2 || len(m.running) != 1 {
		t.Fatalf("jobs %+v running %q", m.jobs, m.running)
	}
	press(m, tea.KeyDown)
	v := m.View().Content
	for _, want := range []string{"job 3 · exited 1 · 12s · make test", "job 4 · running · 1m5s · sleep 99"} {
		if !strings.Contains(v, want) {
			t.Errorf("list lacks %q:\n%s", want, v)
		}
	}
	for range 5 {
		press(m, tea.KeyDown)
	}
	if m.agentsPick != 4 { // main, 2 agents, 2 jobs
		t.Fatalf("pick = %d, want 4", m.agentsPick)
	}
	_, cmd := m.key(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.jobView == nil || m.jobView.id != 4 {
		t.Fatalf("enter on job 4 did not open it: %+v", m.jobView)
	}
	feed(m, cmd)
	v = m.View().Content
	for _, want := range []string{"Job details", "running", "1m5s", "sleep 99", "line three", "Showing 3 lines", "x to stop"} {
		if !strings.Contains(v, want) {
			t.Errorf("panel lacks %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "agent 1 ·") {
		t.Errorf("the list is still drawn under the panel:\n%s", v)
	}
	_, cmd = m.key(runes("x"))
	feed(m, cmd)
	if len(f.stops) != 1 {
		t.Fatalf("stops sent: %v", f.stops)
	}
	if p, _ := f.stops[0].(map[string]any); p["id"] != 4 {
		t.Errorf("stop params: %v", f.stops[0])
	}
	if v = m.View().Content; !strings.Contains(v, "stopped") || strings.Contains(v, "x to stop") {
		t.Errorf("after the stop:\n%s", v)
	}
	if !strings.Contains(text(m, m.cur()), "stopped job 4") {
		t.Error("no note of the stop")
	}
	press(m, tea.KeyLeft)
	if m.jobView != nil || !m.agentsOpen || m.agentsPick != 4 {
		t.Errorf("left should go back to the list at job 4: view %v open %v pick %d", m.jobView, m.agentsOpen, m.agentsPick)
	}
	press(m, tea.KeyEnter)
	press(m, tea.KeyEscape)
	if m.jobView != nil || m.agentsOpen {
		t.Error("esc should close the panel and the list")
	}
}

// The panel's hint says esc/enter/space closes it; v2 names the space key
// "space", so it is pressed as a real key here.
func TestSpaceClosesJobPanel(t *testing.T) {
	m, f := subRig(t, true)
	f.jobs = fourJobs
	feed(m, m.fetchJobs())
	feed(m, m.openJob(3))
	if m.jobView == nil {
		t.Fatal("panel did not open")
	}
	m.key(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if m.jobView != nil {
		t.Error("space should close the job panel")
	}
}

// A finished job's panel has no stop key, and x does nothing.
func TestFinishedJobCannotBeStopped(t *testing.T) {
	m, f := subRig(t, true)
	f.jobs = fourJobs
	feed(m, m.fetchJobs())
	feed(m, m.openJob(3))
	if v := m.View().Content; strings.Contains(v, "x to stop") || !strings.Contains(v, "exited 1") {
		t.Errorf("panel:\n%s", v)
	}
	_, cmd := m.key(runes("x"))
	feed(m, cmd)
	if len(f.stops) != 0 {
		t.Error("x stopped a finished job")
	}
}
