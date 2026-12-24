package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"
)

// A finished sub-agent leaves the agents list when main's turn ends; one
// that runs, the person messaged, or is on screen stays; /agents <n> still
// opens a hidden one, and one that runs again is listed again.
func TestFinishedSubAgentsLeaveTheListWhenMainsTurnEnds(t *testing.T) {
	m, _ := subRig(t, true)
	m.busy = true // main's turn started both
	m.Update(subsMsg{[]subJSON{
		{SessionId: "s1", Task: "read the docs", State: "done"},
		{SessionId: "s2", Task: "write tests", State: "running"},
	}})
	if got := len(m.listed()); got != 2 {
		t.Fatalf("listed %d while main works, want 2", got)
	}
	m.Update(turnDoneMsg{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}})
	listed := m.listed()
	if len(listed) != 1 || listed[0].n != 2 {
		t.Fatalf("after main's turn listed = %v, want only agent 2", listed)
	}
	runCmd(typeLine(m, "/agents"))
	if v := m.View().Content; strings.Contains(v, "agent 1 · ") || !strings.Contains(v, "agent 2 · running") {
		t.Errorf("the list shows the finished agent or lacks the running one:\n%s", v)
	}
	m.key(tea.KeyPressMsg{Code: tea.KeyEscape})

	runCmd(typeLine(m, "/agents 1"))
	if m.viewing == nil || m.viewing.n != 1 {
		t.Fatalf("/agents 1 did not open the hidden agent: %+v", m.viewing)
	}
	runCmd(typeLine(m, "/main"))

	// Agent 2 finishes; the person had messaged it, so it stays.
	m.subByID("s2").talked = true
	m.Update(subsMsg{[]subJSON{
		{SessionId: "s1", Task: "read the docs", State: "done"},
		{SessionId: "s2", Task: "write tests", State: "done"},
	}})
	m.busy = true
	m.Update(turnDoneMsg{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}})
	if listed := m.listed(); len(listed) != 1 || listed[0].n != 2 {
		t.Errorf("an agent the person messaged left the list: %v", listed)
	}

	// Agent 1 runs again (main gave it work): it is listed again, number kept.
	m.Update(subsMsg{[]subJSON{
		{SessionId: "s1", Task: "read the docs", State: "running"},
		{SessionId: "s2", Task: "write tests", State: "done"},
	}})
	if listed := m.listed(); len(listed) != 2 || listed[0].n != 1 {
		t.Errorf("a hidden agent that runs again is not listed: %v", listed)
	}
}

// The agent on screen stays listed at main's turn end; forks are not tidied.
func TestTheViewedSubAgentAndForksStayListed(t *testing.T) {
	m := noSubsRig(t)
	m.busy = true
	m.Update(subsMsg{[]subJSON{
		{SessionId: "s1", Task: "read the docs", State: "done"},
		{SessionId: "f1", Task: "fork: an idea", State: "done"},
	}})
	m.switchTo(m.subByID("s1"))
	m.Update(turnDoneMsg{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}})
	if got := len(m.listed()); got != 2 {
		t.Errorf("listed %d, want the viewed agent and the fork", got)
	}
	m.switchTo(nil)
	m.busy = true
	m.Update(turnDoneMsg{resp: acp.PromptResponse{StopReason: acp.StopReasonEndTurn}})
	if listed := m.listed(); len(listed) != 1 || !listed[0].fork {
		t.Errorf("listed = %v, want only the fork", listed)
	}
}

// Finished sub-agents an older client's agent reports, seen while main is
// idle, are not listed.
func TestFinishedSubAgentsFromBeforeAreNotListed(t *testing.T) {
	m := noSubsRig(t)
	m.Update(subsMsg{[]subJSON{
		{SessionId: "s1", Task: "old work", State: "done"},
		{SessionId: "s2", Task: "still going", State: "running"},
	}})
	if listed := m.listed(); len(listed) != 1 || listed[0].task != "still going" {
		t.Errorf("listed = %v, want only the running one", listed)
	}
}

// noSubsRig is subRig with no sub-agents yet.
func noSubsRig(t *testing.T) *model {
	t.Helper()
	f := &fakeAgent{declare: true, subs: `{"subs":[]}`}
	m := newModel(f, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.connect()())
	if cmd := m.fetchSubs(); cmd != nil {
		m.Update(cmd())
	}
	return m
}
