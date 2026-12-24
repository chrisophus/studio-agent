package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The real agent behind the real program: /fork of an idle session answers
// the message in the copy, /join brings a note back, and the original's next
// request has the note but not the side thread.
func TestForkAndJoinAnIdleSession(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Text: "the fork answers"},
		fakellm.Step{Text: "NOTE: bring this back"},
		fakellm.Step{Text: "the original goes on"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("main work\r")
	r.waitFor("first answer")
	r.waitForAfter("first answer", "· done ")

	r.type_("/fork a side question\r")
	r.waitFor("started: forked from this conversation")
	r.type_("/agents 1\r")
	r.waitFor("the fork answers")
	r.waitForAfter("the fork answers", "ready")
	side := strings.Join(r.llm.Messages(1), "\n")
	if !strings.Contains(side, "main work") || !strings.Contains(side, "first answer") || !strings.Contains(side, "a side question") {
		t.Errorf("the fork's request:\n%s", side)
	}

	r.type_("/join only the gist\r")
	r.waitFor("agent 1 joined; it has ended")
	r.waitFor("NOTE: bring this back")
	r.waitForAfter("agent 1 joined", "· done ")
	if !strings.Contains(r.llm.System(2)+strings.Join(r.llm.Messages(2), "\n"), "only the gist") {
		t.Errorf("the note request lacks what to bring: %s", r.llm.System(2))
	}

	r.type_("carry on\r")
	r.waitFor("the original goes on")
	msgs := r.llm.Messages(3)
	all := strings.Join(msgs, "\n")
	if !strings.Contains(all, "[from a side thread, session ") || !strings.Contains(all, "NOTE: bring this back") ||
		!strings.Contains(msgs[len(msgs)-1], "carry on") || strings.Contains(all, "a side question") {
		t.Errorf("the original's next request:\n%s", all)
	}
}

// /fork while the original works: the fork starts from what the original
// last saved, the original's turn ends where it ran (not on screen), and
// /join puts the original back with what it did meanwhile.
func TestForkWhileTheOriginalWorks(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Commands: []string{"touch started; while [ ! -f go ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "the fork answers"},
		fakellm.Step{Text: "the original is done"},
		fakellm.Step{Text: "NOTE: from the side"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("the long task\r")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(r.cwd, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command never started")
		}
	}
	r.type_("/fork a side question\r")
	r.waitFor("the fork starts from its last completed step")
	r.type_("/agents 1\r")
	r.waitFor("the fork answers")
	side := strings.Join(r.llm.Messages(1), "\n")
	if !strings.Contains(side, "the long task") || !strings.Contains(side, "a side question") || strings.Contains(side, "touch started") {
		t.Errorf("the fork's request:\n%s", side)
	}

	if err := os.WriteFile(filepath.Join(r.cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the fork answers")
	r.type_("/main\r")
	r.waitFor("the original is done") // the original kept working, on its own screen
	if rest := strings.Join(r.llm.Messages(2), "\n"); strings.Contains(rest, "a side question") {
		t.Errorf("the original's turn was disturbed:\n%s", rest)
	}

	r.type_("/agents 1\r")
	r.type_("/join\r")
	r.waitFor("agent 1 joined")
	r.waitFor("NOTE: from the side")
	r.waitFor("is in this")
}

// /join while the fork works waits for its turn to end, here typed in main;
// the joined fork has ended and is gone from the agents list.
func TestJoinWaitsForTheForksTurnAndEndsIt(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Commands: []string{"touch started; while [ ! -f go ]; do sleep 0.05; done"}},
		fakellm.Step{Text: "the fork is done"},
		fakellm.Step{Text: "NOTE: what the fork did"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("main work\r")
	r.waitForAfter("first answer", "· done ")
	r.type_("/fork a long side task\r")
	r.waitFor("started: forked from this conversation")
	r.waitForFile("started") // the fork's first request is in
	r.type_("/join\r")
	r.waitFor("agent 1 is working: it joins when its turn ends")
	if n := r.llm.Requests(); n != 2 {
		t.Errorf("%d requests: the join must wait for the fork's turn", n)
	}
	if err := os.WriteFile(filepath.Join(r.cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r.waitFor("agent 1 joined; it has ended")
	r.waitFor("NOTE: what the fork did")
	r.type_("/agents 1\r") // a joined fork leaves the list and cannot be opened
	r.waitFor("agent 1 has ended (-resume")
	if n := r.llm.Requests(); n != 4 {
		t.Errorf("%d requests: a joined fork took a message", n)
	}
}

// /quit with a fork on screen ends the fork, not the program.
func TestQuitInAForkEndsTheForkOnly(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Text: "the fork answers"},
		fakellm.Step{Text: "main goes on"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("main work\r")
	r.waitForAfter("first answer", "· done ")
	r.type_("/fork a side question\r")
	r.waitFor("started: forked from this conversation")
	r.type_("/agents 1\r")
	r.waitFor("the fork answers")
	r.waitForAfter("the fork answers", "ready")
	r.type_("/quit\r")
	r.waitFor("agent 1 ended without bringing a note back")
	r.type_("carry on\r")
	r.waitFor("main goes on")
	if all := strings.Join(r.llm.Messages(2), "\n"); strings.Contains(all, "a side question") {
		t.Errorf("main got the fork: %s", all)
	}
}

// forkModel is a connected model whose fake agent forks and joins.
func forkModel(t *testing.T) (*model, *cfgAgent) {
	t.Helper()
	f := &cfgAgent{offer: true, model: "strong", effort: "default"}
	m := newModel(f, options{})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(m.connect()())
	m.sess.forkOK, m.sess.joinOK = true, true
	return m, f
}

func TestJoinRefusedOutsideAFork(t *testing.T) {
	m, f := forkModel(t)
	if cmd := typeLine(m, "/join bring it"); cmd != nil {
		t.Error("/join outside a fork sent something")
	}
	if got := text(m, &m.tr); !strings.Contains(got, "there is no fork to join") {
		t.Errorf("transcript:\n%s", got)
	}
	if len(f.calls) != 0 || m.sid != "main" {
		t.Errorf("calls %v, sid %s", f.calls, m.sid)
	}
}

func TestForkParksTheOriginalAndJoinReturns(t *testing.T) {
	m, f := forkModel(t)
	f.forkMeta = acp.Meta{"forkedWhileBusy": []byte("true")}
	f.join = `{"parentSessionId":"main","summary":"[from a side thread, session fork1]\nthe gist","costUSD":0.02,"delivered":"steer"}`
	m.Update(updateMsg{u: acp.UpdateAgentMessageText("before the fork"), sid: "main"})
	m.busy = true // the original is working

	m.Update(typeLine(m, "/fork")())
	if m.sid != "fork1" || len(m.parents) != 1 || m.parents[0].sid != "main" || !m.parents[0].busy || m.busy {
		t.Fatalf("after /fork: sid %s, parents %v, busy %v", m.sid, m.parents, m.busy)
	}
	got := text(m, &m.tr)
	if !strings.Contains(got, "before the fork") || !strings.Contains(got, "forked from main") || !strings.Contains(got, "last completed step") {
		t.Errorf("the side thread's transcript:\n%s", got)
	}
	if len(f.forks) != 1 || f.forks[0].SessionId != "main" {
		t.Errorf("fork requests: %+v", f.forks)
	}
	// The original's updates and the end of its turn stay with it.
	m.Update(updateMsg{u: acp.UpdateAgentMessageText("original goes on"), sid: "main"})
	m.Update(turnDoneMsg{sid: "main"})
	if got := text(m, &m.tr); strings.Contains(got, "original goes on") || !strings.Contains(got, "main finished its turn") {
		t.Errorf("the side thread's transcript:\n%s", got)
	}
	if m.parents[0].busy || !strings.Contains(text(m, &m.parents[0].tr), "original goes on") {
		t.Errorf("the original's transcript:\n%s", text(m, &m.parents[0].tr))
	}
	// A side thread is not cleared, and a working one is not joined.
	if cmd := typeLine(m, "/clear"); cmd != nil || !strings.Contains(text(m, &m.tr), "/join returns to the session it came from first") {
		t.Errorf("/clear in a side thread:\n%s", text(m, &m.tr))
	}
	m.busy = true
	if cmd := typeLine(m, "/join"); cmd != nil || !strings.Contains(text(m, &m.tr), "join when the turn ends") {
		t.Errorf("/join of a working side thread:\n%s", text(m, &m.tr))
	}
	m.busy = false

	m.Update(typeLine(m, "/join the gist")())
	if m.sid != "main" || len(m.parents) != 0 {
		t.Fatalf("after /join: sid %s, parents %v", m.sid, m.parents)
	}
	got = text(m, &m.tr)
	for _, want := range []string{"before the fork", "original goes on", "back in main", "-resume fork1", "as a steer", "[from a side thread, session fork1]\nthe gist"} {
		if !strings.Contains(got, want) {
			t.Errorf("the original's transcript lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "forked from main") {
		t.Errorf("the side thread's notes are in the original:\n%s", got)
	}
	last := f.params[len(f.params)-1].(map[string]any)
	if f.calls[len(f.calls)-1] != joinMethod || last["sessionId"] != acp.SessionId("fork1") || last["parentSessionId"] != acp.SessionId("main") || last["note"] != "the gist" {
		t.Errorf("join call %v %v", f.calls, last)
	}
}

func TestJoinThatFailsStaysInTheSideThread(t *testing.T) {
	m, f := forkModel(t)
	f.joinErr = acp.NewRequestError(-32602, "the session this side thread was forked from, main, is gone", nil)
	m.Update(typeLine(m, "/fork")())
	m.Update(typeLine(m, "/join")())
	if m.sid != "fork1" || len(m.parents) != 1 || m.sess.working != "" {
		t.Errorf("after a failed join: sid %s, parents %d, working %q", m.sid, len(m.parents), m.sess.working)
	}
	if got := text(m, &m.tr); !strings.Contains(got, "could not join: the session this side thread was forked from, main, is gone") {
		t.Errorf("transcript:\n%s", got)
	}
}

func TestForkAndJoinAreListed(t *testing.T) {
	m, _ := forkModel(t)
	help := m.helpView(100)
	if !strings.Contains(help, "/fork") || !strings.Contains(help, "/join") {
		t.Errorf("help:\n%s", help)
	}
	for _, name := range []string{"fork", "join"} {
		m.input.SetValue("/" + name[:2])
		cs := m.completions()
		if len(cs) == 0 || cs[0].Name != name {
			t.Errorf("completions of /%s: %v", name[:2], cs)
		}
	}
	m2 := newModel(&fakeAgent{}, options{})
	m2.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m2.Update(m2.connect()())
	if cmd := typeLine(m2, "/fork"); cmd != nil || !strings.Contains(text(m2, &m2.tr), "cannot fork") {
		t.Errorf("/fork with an agent that cannot fork:\n%s", text(m2, &m2.tr))
	}
}

// A fork the agent refuses because the session is mid-command is queued and
// asked again, with its message, when the turn ends.
func TestForkRefusedWhileWorkingIsQueued(t *testing.T) {
	for _, why := range []string{
		"session main is working on a prompt and its saved conversation ends with a command that has no result yet; fork it when the prompt ends",
		"could not fork session main: it has not been saved yet",
	} {
		m, f := forkModel(t)
		f.forkErr = why
		m.busy = true

		m.Update(typeLine(m, "/fork look elsewhere")())
		if !strings.Contains(text(m, &m.tr), "queued") || m.queuedFork == nil || len(m.parents) != 0 {
			t.Fatalf("%q: not queued:\n%s", why, text(m, &m.tr))
		}
		if cmd := typeLine(m, "/fork"); cmd != nil && len(f.forks) > 1 {
			t.Fatalf("a second fork went out while the first waits")
		}
		_, cmd := m.Update(turnDoneMsg{sid: "main"})
		if cmd == nil {
			t.Fatalf("%q: the queued fork did not run when the turn ended", why)
		}
		m.Update(cmd())
		f.mu.Lock()
		n := len(f.forks)
		f.mu.Unlock()
		if n != 2 || m.queuedFork != nil {
			t.Errorf("%q: forks asked %d, still queued %v", why, n, m.queuedFork != nil)
		}
	}
}

// A queued fork runs when the main session's turn ends even if a sub-agent is
// on screen then, and is asked for as it was first asked (a sub-agent).
func TestQueuedForkRunsWithASubAgentOnScreen(t *testing.T) {
	m, f := forkModel(t)
	m.subsOn = true
	f.forkErr = "could not fork session main: it has not been saved yet"
	m.busy = true
	m.Update(typeLine(m, "/fork look elsewhere")())
	if m.queuedFork == nil {
		t.Fatalf("not queued:\n%s", text(m, &m.tr))
	}
	s := &sub{n: 1, id: "agent1", task: "other work", state: "running"}
	m.subs = append(m.subs, s)
	m.switchTo(s)
	_, cmd := m.Update(turnDoneMsg{sid: "main"})
	if cmd == nil {
		t.Fatal("the queued fork waited although the turn ended")
	}
	cmd()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.forks) != 2 || string(f.forks[1].Meta["asSub"]) != "true" || string(f.forks[1].Meta["task"]) != `"look elsewhere"` {
		t.Errorf("forks: %+v", f.forks)
	}
	if m.queuedFork != nil {
		t.Error("still queued")
	}
}

// ctrl+b in a fork's view moves the fork's running command to the
// background, as it does in main.
func TestCtrlBInAForkBackgroundsItsCommand(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Commands: []string{"touch started; sleep 20"}},
		fakellm.Step{Text: "the fork carries on"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("main work\r")
	r.waitForAfter("first answer", "· done ")
	r.type_("/fork a long side task\r")
	r.waitFor("started: forked from this conversation")
	r.type_("/agents 1\r")
	r.waitForFile("started")
	r.waitFor("ctrl+b backgrounds")
	r.type_("\x02") // ctrl+b
	r.waitFor("moved 1 running command")
	r.waitFor("the fork carries on")
}

// The status line of a fork started with /fork <message> counts its turn's
// time as main's does.
func TestForkStatusShowsItsTurnTime(t *testing.T) {
	r := newRig(t,
		fakellm.Step{Text: "first answer"},
		fakellm.Step{Commands: []string{"touch started; sleep 20"}},
		fakellm.Step{Text: "done"})
	r.waitFor(filepath.Base(r.cwd))
	r.type_("main work\r")
	r.waitForAfter("first answer", "· done ")
	r.type_("/fork a long side task\r")
	r.waitFor("started: forked from this conversation")
	r.type_("/agents 1\r")
	r.waitForFile("started")
	r.waitFor("agent 1 working… (2s")
}

// A fork the program learns of from the agent's list (it was made before a
// restart) is still a fork: /join in its view joins it.
func TestJoinAForkFromTheAgentsList(t *testing.T) {
	m, f := forkModel(t)
	m.subsOn = true
	m.applySubs([]subJSON{{SessionId: "fork1", Task: "fork: look elsewhere", State: "done", Fork: true}})
	s := m.subByID("fork1")
	if s == nil {
		t.Fatal("the fork is not listed")
	}
	m.switchTo(s)
	cmd := typeLine(m, "/join")
	if cmd == nil {
		t.Fatalf("/join sent nothing:\n%s", text(m, m.cur()))
	}
	cmd()
	if len(f.calls) == 0 || f.calls[len(f.calls)-1] != joinMethod {
		t.Errorf("calls %v:\n%s", f.calls, text(m, m.cur()))
	}
}

// A sub-agent first seen from its updates gets the agent's number once the
// list arrives.
func TestStreamedSubTakesTheAgentsNumber(t *testing.T) {
	m, _ := forkModel(t)
	m.subsOn = true
	s := m.subFor("streamed")
	if s == nil || s.n != 1 {
		t.Fatalf("first seen: %+v", s)
	}
	m.applySubs([]subJSON{{SessionId: "streamed", Task: "x", State: "running", Number: 3}})
	if s.n != 3 || m.subByNumber(3) != s {
		t.Errorf("after the list: n = %d", s.n)
	}
}

// Two guessed numbers are both corrected, even when the agent's numbers
// overlap the guesses.
func TestStreamedSubsOverlappingGuessesAreCorrected(t *testing.T) {
	m, _ := forkModel(t)
	m.subsOn = true
	a, b := m.subFor("a"), m.subFor("b")
	m.applySubs([]subJSON{
		{SessionId: "a", Task: "a", State: "running", Number: 2},
		{SessionId: "b", Task: "b", State: "running", Number: 3},
	})
	if a.n != 2 || b.n != 3 || m.subByNumber(2) != a {
		t.Errorf("a = %d, b = %d", a.n, b.n)
	}
}

// A number is never reused: the fork after a restart (the list is empty then)
// is the number the agent gave it, an ended agent keeps its place, and /agents
// finds an agent by its number, not by its place in the list.
func TestAgentNumbersComeFromTheAgentAndStayTaken(t *testing.T) {
	m, f := forkModel(t)
	m.subsOn = true
	m.forkAsSub(forkMsg{from: "main", sid: "fork1", number: 1})
	m.subs[0].state = "joined"

	// The agent restarted: a fork now is agent 2 although the list had one agent.
	f.forkMeta = acp.Meta{"asSub": []byte("true"), "agentNumber": []byte("2")}
	m.Update(typeLine(m, "/fork second")())
	if len(m.subs) != 2 || m.subs[1].n != 2 {
		t.Fatalf("subs after the second fork: %+v", m.subs)
	}

	// A TUI that reattaches after the agent restarted takes numbers from the list.
	m2, _ := forkModel(t)
	m2.subsOn = true
	m2.applySubs([]subJSON{{SessionId: "a", Task: "fork: old", State: "done", Fork: true, Number: 4}, {SessionId: "b", Task: "fork: new", State: "done", Fork: true, Number: 7}})
	if m2.subs[0].n != 4 || m2.subs[1].n != 7 {
		t.Fatalf("numbers: %d, %d", m2.subs[0].n, m2.subs[1].n)
	}
	m2.agentsCommand("7", false)
	if m2.viewing == nil || m2.viewing.id != "b" {
		t.Errorf("/agents 7 shows %v", m2.viewing)
	}
	m2.switchTo(nil)
	m2.agentsCommand("1", false)
	if !strings.Contains(text(m2, &m2.tr), "no agent 1") {
		t.Errorf("transcript:\n%s", text(m2, &m2.tr))
	}
	// An agent that gives no numbers: one above the highest seen.
	m2.applySubs([]subJSON{{SessionId: "c", Task: "x", State: "running"}})
	if got := m2.subs[2].n; got != 8 {
		t.Errorf("unnumbered agent is %d, want 8", got)
	}
}

// An agent older than the subs list's fork field (it outlives the TUI that
// started it) names a fork only by its task: the fork can still be joined,
// and the list shows it idle, without its parent's turns.
func TestJoinAForkFromAnOlderAgentsList(t *testing.T) {
	m, f := forkModel(t)
	m.subsOn = true
	m.applySubs([]subJSON{{SessionId: "fork1", Task: "fork: look elsewhere", State: "done", Turns: 1214}})
	s := m.subByID("fork1")
	if s == nil || !s.fork {
		t.Fatalf("not a fork: %+v", s)
	}
	m.agentsOpen = true
	if v := m.agentsListView(); !strings.Contains(v, "agent 1 · idle, /join brings it back, /quit drops it") || strings.Contains(v, "1214") {
		t.Errorf("list: %s", v)
	}
	m.switchTo(s)
	cmd := typeLine(m, "/join")
	if cmd == nil {
		t.Fatalf("/join sent nothing:\n%s", text(m, m.cur()))
	}
	cmd()
	if len(f.calls) == 0 || f.calls[len(f.calls)-1] != joinMethod {
		t.Errorf("calls %v:\n%s", f.calls, text(m, m.cur()))
	}
}

// TestQuitAForkFromAnOlderAgentsList: /quit in a fork rebuilt from an
// older agent's list (no fork field) ends it, as in a fork made here,
// instead of saying /quit belongs to main.
func TestQuitAForkFromAnOlderAgentsList(t *testing.T) {
	m, _ := forkModel(t)
	m.subsOn = true
	m.applySubs([]subJSON{{SessionId: "fork1", Task: "fork: look elsewhere", State: "done", Turns: 1214}})
	s := m.subByID("fork1")
	m.switchTo(s)
	cmd := typeLine(m, "/quit")
	if cmd == nil {
		t.Fatalf("/quit sent nothing:\n%s", text(m, m.cur()))
	}
	if _, ok := cmd().(forkEndedMsg); !ok || s.state != "ended" || m.viewing != nil {
		t.Errorf("state %q, viewing %v:\n%s", s.state, m.viewing, text(m, m.cur()))
	}
}

// TestAJoinedForkLeavesTheList: a fork ended by /join (or /quit) is gone
// from the agents list at once; the others keep their numbers and lines.
func TestAJoinedForkLeavesTheList(t *testing.T) {
	m, _ := forkModel(t)
	m.subsOn = true
	m.applySubs([]subJSON{
		{SessionId: "fork1", Task: "fork: look elsewhere", State: "done"},
		{SessionId: "fork2", Task: "fork: and there", State: "done"},
	})
	m.joinDone(joinMsg{fork: "fork1"})
	if s := m.subByID("fork1"); s == nil || s.state != "joined" {
		t.Fatalf("fork1: %+v", s)
	}
	m.agentsOpen = true
	v := m.agentsListView()
	if strings.Contains(v, "agent 1") || !strings.Contains(v, "agent 2 · idle") {
		t.Errorf("list: %s", v)
	}
	if h := m.agentsListHeight(); h != 2 {
		t.Errorf("height %d, want main and agent 2", h)
	}
	m.agentsPick = 1
	m.agentsKey(tea.KeyMsg{Type: tea.KeyEnter})
	if m.viewing == nil || m.viewing.id != "fork2" {
		t.Errorf("enter on the second line opened %+v", m.viewing)
	}
	m.agentsCommand("1", false)
	if m.viewing.id != "fork2" || !strings.Contains(text(m, m.cur()), "agent 1 has ended (-resume fork1") {
		t.Errorf("/agents 1 on a joined fork:\n%s", text(m, m.cur()))
	}
	m.agentsCommand("2", false)
	if m.viewing.id != "fork2" {
		t.Errorf("/agents 2 opened %+v", m.viewing)
	}
}

// TestDoneJobsLeaveTheAgentsList: jobs the agent says are done are not listed,
// a line counts them, and /jobs all brings them back.
func TestDoneJobsLeaveTheAgentsList(t *testing.T) {
	m, _ := forkModel(t)
	m.setJobs([]jobDetail{
		{ID: 1, State: "exited", Command: "go test", Done: true},
		{ID: 2, State: "running", Command: "sleep 60"},
		{ID: 3, State: "exited", Command: "waiting for its turn"},
	})
	m.agentsOpen = true
	v := m.agentsListView()
	if strings.Contains(v, "go test") || !strings.Contains(v, "sleep 60") || !strings.Contains(v, "waiting for its turn") || !strings.Contains(v, "1 finished job") {
		t.Errorf("list: %s", v)
	}
	if h := m.agentsListHeight(); h != 4 {
		t.Errorf("height %d", h)
	}
	m.jobsCommand("all")
	if v := m.agentsListView(); !strings.Contains(v, "go test") || strings.Contains(v, "finished job") {
		t.Errorf("all: %s", v)
	}
}
