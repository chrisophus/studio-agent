package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// scrolledModel is a busy session with a long conversation, viewed at the
// bottom, whose agent can take steers back (so they queue above the input).
func scrolledModel(t *testing.T) *model {
	t.Helper()
	m := newModel(nil, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(connectedMsg{sid: "s"})
	m.queue.unsteerOK = true
	for i := 0; i < 100; i++ {
		m.tr.add(entry{kind: kindNote, text: "filler"})
	}
	m.refresh()
	m.vp.GotoBottom()
	m.busy = true
	return m
}

// A message queued while the agent works adds a line above the input; the
// view must stay at the bottom, so what comes next is seen.
func TestQueuedSteerKeepsTheViewAtTheBottom(t *testing.T) {
	m := scrolledModel(t)
	submitText(m, "steer me")
	if len(m.queue.steers) != 1 {
		t.Fatalf("not queued: %d", len(m.queue.steers))
	}
	if !m.vp.AtBottom() {
		t.Fatalf("queueing a steer left the view off the bottom (offset %d)", m.vp.YOffset())
	}
	m.tr.add(entry{kind: kindNote, text: "the reply"})
	m.refresh()
	if !strings.Contains(m.vp.View(), "the reply") {
		t.Fatalf("the reply is not on screen:\n%s", m.vp.View())
	}
}

// When the model reads a queued message it moves into the conversation; the
// view goes to the bottom to show it, even if scrolled up.
func TestSteerReadScrollsToIt(t *testing.T) {
	m := scrolledModel(t)
	submitText(m, "steer me")
	m.vp.GotoTop()
	m.steered(steeredMsg{sid: "s", ids: []string{m.queue.steers[0].id}})
	if !m.vp.AtBottom() || !strings.Contains(m.vp.View(), "steer me  (steer)") {
		t.Fatalf("the read steer is not on screen:\n%s", m.vp.View())
	}
}

// Sending a message goes to the bottom, even when scrolled up.
func TestSendScrollsToTheBottom(t *testing.T) {
	m := scrolledModel(t)
	m.busy = false
	m.vp.GotoTop()
	submitText(m, "hello")
	if !m.vp.AtBottom() || !strings.Contains(m.vp.View(), "hello") {
		t.Fatalf("sent message not on screen:\n%s", m.vp.View())
	}
}

// Scrolled up, the line under the conversation says there is more below and
// how to get there; at the bottom it is blank.
func TestScrolledUpSaysThereIsMoreBelow(t *testing.T) {
	m := scrolledModel(t)
	if strings.Contains(m.View().Content, "more lines below") {
		t.Fatal("at the bottom, yet it says there is more below")
	}
	m.vp.GotoTop()
	if !strings.Contains(m.View().Content, "more lines below") {
		t.Fatalf("scrolled up, nothing says so:\n%s", m.View().Content)
	}
	if h := strings.Count(m.View().Content, "\n"); h != strings.Count(func() string { m.vp.GotoBottom(); return m.View().Content }(), "\n") {
		t.Fatal("the hint changed the screen's height")
	}
}
