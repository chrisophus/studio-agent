package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func TestForkSavedRefusesAConversationThatEndsMidCall(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo hi"}}, fakellm.Step{Text: "done"}, fakellm.Step{Text: "on the fork"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	fork, err := ForkSaved(s.cfg, s, true)
	if err != nil {
		t.Fatal(err)
	}
	if fork.Meta.ForkedFrom != s.Meta.ID || fork.Meta.ForkedAt != 4 || fork.Meta.ForkedMark == "" {
		t.Errorf("fork meta = %+v", fork.Meta)
	}
	if at, known := fork.forkPoint(); at != 4 || !known {
		t.Errorf("fork point = %d, %v", at, known)
	}
	// The same conversation cut after the reply that calls the command.
	whole := s.saved
	s.messages = s.messages[:2]
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := ForkSaved(s.cfg, s, true); !errors.Is(err, ErrMidCall) {
		t.Errorf("a fork from a conversation that ends with a call: %v", err)
	}
	s.saved = whole

	// The fork point is found again after the messages before it moved, and
	// is unknown once the marked message is gone.
	if _, err := fork.Prompt(context.Background(), "side", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	fork.messages = fork.messages[1:]
	if at, known := fork.forkPoint(); at != 3 || !known {
		t.Errorf("fork point after a cut = %d, %v", at, known)
	}
	fork.messages = fork.messages[3:]
	if _, known := fork.forkPoint(); known {
		t.Error("the fork point is known without its message")
	}
	if strings.Contains(string(fork.messages[0]), "first") {
		t.Errorf("unexpected messages: %s", fork.messages)
	}
}

// A side thread starts its own accounts and logs, so that nothing is counted
// twice across the two sessions, and is named apart from the original; a fork
// that replaces the original carries its totals on. Each marks in its event
// log where it began.
func TestSideThreadKeepsItsOwnAccounts(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "done"}, fakellm.Step{Text: "on the side"}, fakellm.Step{Text: "more"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	charge(s.Dir, "check", "m", llm.Usage{In: 10}, 0.5, nil, nil)
	before, eventsBefore := s.Cost(), countLines(t, filepath.Join(s.Dir, EventsFile))
	if s.Meta.Usage.Out == 0 || before < 0.5 {
		t.Fatalf("original: usage %+v, cost %v", s.Meta.Usage, before)
	}

	side, err := ForkSaved(s.cfg, s, true)
	if err != nil {
		t.Fatal(err)
	}
	if side.Cost() != 0 || side.Meta.Usage != (llm.Usage{}) || side.Meta.ActiveMS != 0 {
		t.Errorf("side thread starts with cost %v, usage %+v, active %d", side.Cost(), side.Meta.Usage, side.Meta.ActiveMS)
	}
	if side.Meta.Turn != s.Meta.Turn {
		t.Errorf("side thread turn = %d, want %d (it numbers the copied files)", side.Meta.Turn, s.Meta.Turn)
	}
	if side.Meta.Title != "fork: first" {
		t.Errorf("side thread title = %q", side.Meta.Title)
	}
	if _, err := os.Stat(filepath.Join(side.Dir, "ledger.jsonl")); !os.IsNotExist(err) {
		t.Errorf("side thread has a ledger: %v", err)
	}
	evs, err := ReadEvents(side.Dir)
	if err != nil || len(evs) != 1 || evs[0].Type != "fork" {
		t.Fatalf("side thread events = %+v, %v", evs, err)
	}
	if _, err := side.Prompt(context.Background(), "a side question", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, err := side.Prompt(context.Background(), "and another", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if side.Meta.Title != "fork: a side question" {
		t.Errorf("side thread title after its prompts = %q", side.Meta.Title)
	}
	if side.Cost() == 0 || side.Cost() >= before || s.Cost() != before {
		t.Errorf("costs: side %v, original %v (was %v)", side.Cost(), s.Cost(), before)
	}

	whole, err := Fork(s.cfg, s.Dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if whole.Cost() != before || whole.Meta.Title != s.Meta.Title {
		t.Errorf("replacing fork: cost %v want %v, title %q", whole.Cost(), before, whole.Meta.Title)
	}
	evs, _ = ReadEvents(whole.Dir)
	if len(evs) != eventsBefore+1 || evs[len(evs)-1].Type != "fork" {
		t.Errorf("replacing fork has %d events (original %d), last %+v", len(evs), eventsBefore, evs[len(evs)-1])
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// A side thread's note reads the conversation from the prompt cache while it
// is warm; once it may be cold, the note is asked from a plain-text copy, a
// smaller request without tools.
func TestSideSummaryUsesTheCacheWhileWarm(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "done"}, fakellm.Step{Text: "found it"},
		fakellm.Step{Text: "warm note"}, fakellm.Step{Text: "cold note"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	side, err := ForkSaved(s.cfg, s, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := side.Prompt(context.Background(), "a side question", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	note, cost, err := side.SideSummary(context.Background(), "")
	if err != nil || !strings.HasSuffix(note, "]\nwarm note") || cost <= 0 {
		t.Fatalf("warm: %q, %v, %v", note, cost, err)
	}
	if n := len(f.Messages(2)); n != len(f.Messages(1))+2 || f.Tools(2) == "" {
		t.Errorf("warm request: %d messages after %d, tools %q", n, len(f.Messages(1)), f.Tools(2))
	}

	side.Meta.LastCallAt = time.Time{}
	note, _, err = side.SideSummary(context.Background(), "")
	if err != nil || !strings.HasSuffix(note, "]\ncold note") {
		t.Fatalf("cold: %q, %v", note, err)
	}
	ask := strings.Join(f.Messages(3), "\n")
	if len(f.Messages(3)) != 1 || f.Tools(3) != "" || !strings.Contains(ask, "THE SIDE THREAD (write") || !strings.Contains(ask, "a side question") {
		t.Errorf("cold request (tools %q): %s", f.Tools(3), ask)
	}
}

// A fork idle for more than SideIdleLimit is not listed after a restart, but
// stays on disk, not ended; a recent one is listed.
func TestOpenSideThreadsSkipsIdleForks(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "answer"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	mk := func(age time.Duration) *Session {
		fork, err := ForkSaved(s.cfg, s, true)
		if err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		if err := os.Chtimes(filepath.Join(fork.Dir, "meta.json"), when, when); err != nil {
			t.Fatal(err)
		}
		return fork
	}
	old, recent := mk(48*time.Hour), mk(time.Hour)
	got := map[string]bool{}
	for _, th := range OpenSideThreads(s.Meta.ID) {
		got[th.Meta.ID] = true
	}
	if got[old.Meta.ID] {
		t.Error("a fork idle for two days is listed")
	}
	if !got[recent.Meta.ID] {
		t.Error("a fork active an hour ago is not listed")
	}
	sum, err := Peek(old.Dir)
	if err != nil || sum.Meta.SideEnded != "" {
		t.Errorf("the idle fork was changed: %v, ended %q", err, sum.Meta.SideEnded)
	}
}

// Which forks a restarted agent lists: a tracked fork is open until side_ended
// says otherwise, an untracked one (made before side_ended existed) also
// counts as joined when its ledger holds a join that was delivered usable.
func TestOpenSideThreadsUsesTheLedgerOnlyForUntrackedForks(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "answer"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	mk := func(tracked bool, ended string, ledger ...string) string {
		fork, err := ForkSaved(s.cfg, s, true)
		if err != nil {
			t.Fatal(err)
		}
		if !fork.Meta.SideTracked {
			t.Fatal("a side thread is not marked side_tracked")
		}
		fork.Meta.SideTracked, fork.Meta.SideEnded = tracked, ended
		if err := fork.save(); err != nil {
			t.Fatal(err)
		}
		if len(ledger) > 0 {
			body := strings.Join(ledger, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(fork.Dir, "ledger.jsonl"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return fork.Meta.ID
	}
	ok := `{"kind":"join","cached":true,"usable":true}`
	failed := `{"kind":"join","error":"boom"}`
	unusable := `{"kind":"join","usable":false}`
	want := map[string]bool{
		mk(false, "", ok):         false, // joined by an older build
		mk(false, "", failed):     true,
		mk(false, "", unusable):   true,
		mk(false, ""):             true,
		mk(true, "", ok):          true, // charged, not delivered
		mk(true, SideJoined, ok):  false,
		mk(true, SideClosed):      false,
		mk(true, ""):              true,
		mk(false, SideClosed, ok): false,
	}
	got := map[string]bool{}
	for _, th := range OpenSideThreads(s.Meta.ID) {
		got[th.Meta.ID] = true
	}
	for id, listed := range want {
		if got[id] != listed {
			t.Errorf("fork %s listed = %v, want %v", id, got[id], listed)
		}
	}
}

// pythonRewrite rewrites the transcript of dir the way Python's json.dump
// does (no HTML escaping, non-ASCII as \uXXXX), after shortening message 2.
// It is done in Go so the test runs without python3.
func pythonRewrite(t *testing.T, dir string) {
	t.Helper()
	p := filepath.Join(dir, "transcript.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m []map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m[2]["content"].([]any)[0].(map[string]any)["content"] = "(short)"
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, r := range strings.TrimSpace(buf.String()) {
		if r < 0x80 {
			out.WriteRune(r)
		} else if r >= 0x10000 {
			r -= 0x10000
			out.WriteString(fmt.Sprintf("\\u%04x\\u%04x", 0xd800+(r>>10), 0xdc00+(r&0x3ff)))
		} else {
			out.WriteString(fmt.Sprintf("\\u%04x", r))
		}
	}
	if err := os.WriteFile(p, []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestForkPointSurvivesAPythonEditBeforeIt(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo hi"}}, fakellm.Step{Text: "fix <b> & café"}, fakellm.Step{Text: "side"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	fork, err := ForkSaved(s.cfg, s, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fork.Prompt(context.Background(), "side", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	pythonRewrite(t, fork.Dir)
	again, err := Load(fork.cfg, fork.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(again.messages[2]), "(short)") {
		t.Fatalf("the edit was not read: %s", again.messages[2])
	}
	if at, known := again.forkPoint(); at != 4 || !known {
		t.Errorf("fork point after a Python edit = %d, %v", at, known)
	}
}

// A session saved before the mark was canonical has the hash of the raw bytes.
func TestForkPointAcceptsAMarkOfRawBytes(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "fix <b> & café"}, fakellm.Step{Text: "side"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(s.messages[len(s.messages)-1])
	s.Meta.ForkedAt, s.Meta.ForkedMark = len(s.messages), hex.EncodeToString(sum[:8])
	s.messages = append([]json.RawMessage{s.messages[0]}, s.messages...)
	if at, known := s.forkPoint(); at != 3 || !known {
		t.Errorf("fork point from a raw-bytes mark = %d, %v", at, known)
	}
}
