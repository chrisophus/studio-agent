package main

import (
	"strings"
	"testing"
)

func TestJobsLineShowsOnlyWhileJobsRun(t *testing.T) {
	m := newModel(nil, options{})
	m.width, m.height, m.ready = 100, 30, true
	m.layout()
	h := m.vp.Height
	lines := strings.Count(m.View(), "\n") + 1 // the screen's height without the line
	if strings.Contains(m.View(), "job") {
		t.Fatal("a jobs line with no jobs running")
	}

	m.Update(runningJobsMsg{[]string{"job 1: sleep 120", "job 2: make test"}})
	v := m.View()
	if !strings.Contains(v, "jobs: job 1: sleep 120 · job 2: make test") {
		t.Errorf("no jobs line:\n%s", v)
	}
	if m.vp.Height != h-1 {
		t.Errorf("the conversation is %d lines tall, want %d (one less for the jobs line)", m.vp.Height, h-1)
	}
	if got := strings.Count(v, "\n") + 1; got != lines {
		t.Errorf("the screen is %d lines with the jobs line, %d without: it must not grow", got, lines)
	}

	m.Update(runningJobsMsg{nil})
	if strings.Contains(m.View(), "jobs:") || m.vp.Height != h {
		t.Errorf("the line stays after the jobs ended (height %d, want %d)", m.vp.Height, h)
	}
}
