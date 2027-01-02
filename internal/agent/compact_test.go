package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// limitSession is a session whose context limit is 1000 tokens, with a cheap
// tier on its own fake model.
func limitSession(t *testing.T, f, cheap *fakellm.Model) *Session {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, ContextLimit: 1000, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
		"cheap":  {API: "anthropic", BaseURL: cheap.URL(), KeyEnv: "TEST_KEY", Model: "claude-haiku-5-5"},
	}}
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ctxUsage(n int) *fakellm.Usage { return &fakellm.Usage{In: n} }

// resultsOf is the user message of request i that answers calls, as text.
func lastMessage(f *fakellm.Model, i int) string {
	m := f.Messages(i)
	return m[len(m)-1]
}

// The status line has no context size, and an interactive session's model does
// not read the line at all: a message the person sends during a turn comes
// right after it. The warning has both numbers in either mode, and the driver
// gets the line in both.
func TestStatusLineByMode(t *testing.T) {
	for _, c := range []struct {
		mode string
		want bool // the model reads the line
	}{{ModeTask, true}, {ModeInteractive, false}} {
		f := fakellm.New(t,
			fakellm.Step{Commands: []string{"echo a"}, Usage: ctxUsage(100)},
			fakellm.Step{Commands: []string{"echo b"}, Usage: ctxUsage(700)}, // crosses 60%
			fakellm.Step{Text: "done", Usage: ctxUsage(700)},
		)
		s := limitSession(t, f, fakellm.New(t))
		s.Meta.Mode = c.mode
		var footers []string
		if _, err := s.Prompt(context.Background(), "go", nil, Events{Step: func(l string) { footers = append(footers, l) }}); err != nil {
			t.Fatal(err)
		}
		m := lastMessage(f, 1)
		if got := strings.Contains(m, footerMark+"1 | last call cached") && strings.Contains(m, "min elapsed"); got != c.want {
			t.Errorf("%s: status line shown = %v, want %v: %s", c.mode, got, c.want, m)
		}
		if strings.Contains(m, "of 1000 tokens") || (!c.want && strings.Contains(m, "[harness]")) {
			t.Errorf("%s: the results carry more than they should: %s", c.mode, m)
		}
		if len(footers) != 2 || !strings.HasPrefix(footers[0], footerMark+"1 | ") {
			t.Errorf("%s: the driver was given %q", c.mode, footers)
		}
		if m := lastMessage(f, 2); !strings.Contains(m, "at 70% of its limit (700 of 1000 tokens)") {
			t.Errorf("%s: no warning with the numbers: %s", c.mode, m)
		}
	}
}

func TestWarningFiresOncePerCrossing(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}, Usage: ctxUsage(700)}, // crosses 60%
		fakellm.Step{Commands: []string{"echo b"}, Usage: ctxUsage(750)}, // still above
		fakellm.Step{Commands: []string{"echo c"}, Usage: ctxUsage(100)}, // drops below
		fakellm.Step{Commands: []string{"echo d"}, Usage: ctxUsage(650)}, // crosses again
		fakellm.Step{Text: "done", Usage: ctxUsage(650)},
	)
	s := limitSession(t, f, fakellm.New(t))
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	const warn = "is at "
	for i, want := range []bool{true, false, false, true} {
		got := strings.Contains(lastMessage(f, i+1), warn)
		if got != want {
			t.Errorf("results after call %d: warning shown = %v, want %v: %s", i+1, got, want, lastMessage(f, i+1))
		}
	}
	if m := lastMessage(f, 1); !strings.Contains(m, "70% of its limit") || !strings.Contains(m, "transcript.json") || !strings.Contains(m, "(700 of 1000 tokens)") {
		t.Errorf("warning text: %s", m)
	}
	events, _ := ReadEvents(s.Dir)
	n := 0
	for _, e := range events {
		if e.Type == "context_warning" {
			n++
			if e.Limit != 1000 || e.ContextBefore == 0 {
				t.Errorf("warning event = %+v", e)
			}
		}
		if e.Type == "compact" {
			t.Errorf("nothing should compact below 85%%: %+v", e)
		}
	}
	if n != 2 {
		t.Errorf("%d warning events, want 2", n)
	}
}

// toolPairsWhole checks that each tool call in the messages has its result.
func toolPairsWhole(t *testing.T, msgs []string) {
	t.Helper()
	all := strings.Join(msgs, "\n")
	for i := 1; i <= 20; i++ {
		id := `"id":"call_` + itoa(i) + `_0"`
		res := `"tool_use_id":"call_` + itoa(i) + `_0"`
		if strings.Contains(all, id) != strings.Contains(all, res) {
			t.Errorf("call_%d_0: call and result are not both present", i)
		}
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

func TestCompactionKeepsLastTurnsAndPairs(t *testing.T) {
	coldSummaries(t)
	var script []fakellm.Step
	for i := 1; i <= 8; i++ {
		cmd := "echo step" + itoa(i)
		if i <= 3 {
			// The turns to be summarized are the large ones, so the last six fit.
			cmd += "; head -c 1500 /dev/zero | tr '\\0' x"
		}
		script = append(script, fakellm.Step{Thinking: "plan", Commands: []string{cmd}, Usage: ctxUsage(100)})
	}
	script = append(script,
		fakellm.Step{Thinking: "plan", Commands: []string{"echo step9"}, Usage: ctxUsage(900)},                               // 90%: compact before the next request
		fakellm.Step{Text: "Asked: run steps. Done: ran echo step1..3 in /tmp/x.", Usage: &fakellm.Usage{In: 1000, Out: 50}}, // the note, by the main model
		fakellm.Step{Text: "done", Usage: ctxUsage(200)})
	f := fakellm.New(t, script...)
	cheap := fakellm.New(t)
	s := limitSession(t, f, cheap)
	var thought strings.Builder
	if _, err := s.Prompt(context.Background(), "run the steps", nil, Events{Thought: func(d string) { thought.WriteString(d) }}); err != nil {
		t.Fatal(err)
	}
	// Request 9 is the note, request 10 the one after it: the note, then the
	// last 6 turns (assistant message and result each) whole.
	msgs := f.Messages(10)
	if len(msgs) != 13 {
		t.Fatalf("%d messages after compaction, want 13: %v", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0], `"role":"user"`) || !strings.Contains(msgs[0], "Asked: run steps. Done: ran echo step1..3 in /tmp/x.") || !strings.Contains(msgs[0], "[harness] The conversation before this point was compacted") {
		t.Errorf("first message is not the summary: %s", msgs[0])
	}
	if !strings.Contains(msgs[1], `"role":"assistant"`) || !strings.Contains(msgs[1], "echo step4") {
		t.Errorf("the kept turns should start at turn 4: %s", msgs[1])
	}
	if strings.Contains(strings.Join(msgs, ""), `"thinking"`) {
		t.Errorf("reasoning blocks were not stripped")
	}
	toolPairsWhole(t, msgs)
	if strings.Contains(strings.Join(msgs, ""), "echo step3") {
		t.Errorf("turn 3 should have been summarized away")
	}
	// The note request carried the removed conversation, not the kept one,
	// and offered no tools; the cheap tier was not asked.
	if cheap.Requests() != 0 {
		t.Fatalf("%d cheap requests", cheap.Requests())
	}
	in := strings.Join(f.Messages(9), "")
	if !strings.Contains(in, "run the steps") || !strings.Contains(in, "echo step3") || strings.Contains(in, "echo step4") {
		t.Errorf("summary input: %s", in)
	}
	events, _ := ReadEvents(s.Dir)
	found := false
	for _, e := range events {
		if e.Type != "compact" {
			continue
		}
		found = true
		if e.ContextBefore != 900 || e.MessagesRemoved != 7 || e.SummaryBytes == 0 || e.Cost <= 0 || e.Fallback || e.ContextAfter <= 0 || e.ContextAfter >= 900 {
			t.Errorf("compact event = %+v", e)
		}
	}
	if !found {
		t.Errorf("no compact event in %v", events)
	}
	ledger, _ := os.ReadFile(filepath.Join(s.Dir, "ledger.jsonl"))
	if !strings.Contains(string(ledger), `"kind":"compact"`) || LedgerCost(s.Dir) <= 0 {
		t.Errorf("ledger = %s", ledger)
	}
	if !strings.Contains(thought.String(), "7 earlier messages were replaced by notes") {
		t.Errorf("thought = %q", thought.String())
	}
	// The saved transcript is the compacted one.
	again, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(again.Messages()); got != 14 {
		t.Errorf("saved transcript has %d messages, want 14", got)
	}
	// The title is the first prompt's text, kept in meta.json: the compacted
	// transcript no longer holds it, and listing does not open the transcript.
	if again.Meta.Title != "run the steps" {
		t.Errorf("Meta.Title = %q", again.Meta.Title)
	}
	if err := os.Remove(filepath.Join(s.Dir, "transcript.json")); err != nil {
		t.Fatal(err)
	}
	sum, err := Peek(s.Dir)
	if err != nil || sum.Title != "run the steps" {
		t.Errorf("Peek = %+v, %v", sum, err)
	}
}

func TestCompactionFallbackShortensOldResults(t *testing.T) {
	big := "head -c 20000 /dev/zero | tr '\\0' x"
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{big}, Usage: ctxUsage(100)},
		fakellm.Step{Commands: []string{big}, Usage: ctxUsage(900)}, // 90%
		fakellm.Step{Text: "done", Usage: ctxUsage(300)},
	)
	// The cheap model fails.
	cheap := fakellm.New(t, fakellm.Step{Status: 500, Body: `{"error":"down"}`})
	s := limitSession(t, f, cheap)
	// Few turns: nothing to summarize, so the fallback runs even without a call.
	var thought strings.Builder
	if _, err := s.Prompt(context.Background(), "go", nil, Events{Thought: func(d string) { thought.WriteString(d) }}); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(f.Messages(2), "")
	if !strings.Contains(all, "were cut by the framework") {
		t.Errorf("old results were not shortened")
	}
	if len(f.Messages(2)) != 5 {
		t.Errorf("fallback must keep every message: %d", len(f.Messages(2)))
	}
	toolPairsWhole(t, f.Messages(2))
	if !strings.Contains(thought.String(), "command results were cut") {
		t.Errorf("thought = %q", thought.String())
	}
	events, _ := ReadEvents(s.Dir)
	for _, e := range events {
		if e.Type == "compact" && (!e.Fallback || e.BytesSaved == 0 || e.ContextAfter >= 900) {
			t.Errorf("compact event = %+v", e)
		}
	}
}

func TestCompactionSummaryFailureFallsBack(t *testing.T) {
	coldSummaries(t)
	big := "head -c 20000 /dev/zero | tr '\\0' x"
	var script []fakellm.Step
	for i := 0; i < 7; i++ {
		script = append(script, fakellm.Step{Commands: []string{big}, Usage: ctxUsage(100)})
	}
	script = append(script, fakellm.Step{Commands: []string{"echo last"}, Usage: ctxUsage(900)},
		fakellm.Step{Status: 500, Body: `{"error":"down"}`}, // the main model's note fails
		fakellm.Step{Text: "done"})
	f := fakellm.New(t, script...)
	cheap := fakellm.New(t, fakellm.Step{Status: 500, Body: `{"error":"down"}`}) // and so does the cheap tier's
	s := limitSession(t, f, cheap)
	var thought strings.Builder
	if _, err := s.Prompt(context.Background(), "go", nil, Events{Thought: func(d string) { thought.WriteString(d) }}); err != nil {
		t.Fatal(err)
	}
	msgs := f.Messages(9)
	if len(msgs) != 17 {
		t.Errorf("fallback must keep all 17 messages, got %d", len(msgs))
	}
	if !strings.Contains(strings.Join(msgs, ""), "were cut by the framework") || !strings.Contains(thought.String(), "the notes failed") {
		t.Errorf("thought = %q", thought.String())
	}
	if !strings.Contains(strings.Join(msgs[:3], ""), "cut by the framework") {
		t.Errorf("the oldest result should be cut first")
	}
}

func TestCompactionCheapTierWritesNoteWhenMainFails(t *testing.T) {
	coldSummaries(t)
	var script []fakellm.Step
	for i := 1; i <= 8; i++ {
		cmd := "echo step" + itoa(i)
		if i <= 3 {
			// The turns to be summarized are the large ones, so the last six fit.
			cmd += "; head -c 1500 /dev/zero | tr '\\0' x"
		}
		script = append(script, fakellm.Step{Commands: []string{cmd}, Usage: ctxUsage(100)})
	}
	script = append(script,
		fakellm.Step{Commands: []string{"echo step9"}, Usage: ctxUsage(900)},
		fakellm.Step{Status: 500, Body: `{"error":"down"}`}, // the main model's note fails
		fakellm.Step{Text: "done", Usage: ctxUsage(200)})
	f := fakellm.New(t, script...)
	cheap := fakellm.New(t, fakellm.Step{Text: "Asked: run steps.", Usage: &fakellm.Usage{In: 1000, Out: 50}})
	s := limitSession(t, f, cheap)
	var thought strings.Builder
	if _, err := s.Prompt(context.Background(), "run the steps", nil, Events{Thought: func(d string) { thought.WriteString(d) }}); err != nil {
		t.Fatal(err)
	}
	if cheap.Requests() != 1 {
		t.Fatalf("%d cheap requests, want 1", cheap.Requests())
	}
	msgs := f.Messages(10)
	if len(msgs) != 13 || !strings.Contains(msgs[0], "Asked: run steps.") {
		t.Errorf("messages after compaction: %d, first %s", len(msgs), msgs[0])
	}
	toolPairsWhole(t, msgs)
	if !strings.Contains(thought.String(), "written by the cheap model") {
		t.Errorf("thought = %q", thought.String())
	}
	events, _ := ReadEvents(s.Dir)
	for _, e := range events {
		if e.Type == "compact" && (e.Fallback || e.SummaryBytes == 0) {
			t.Errorf("compact event = %+v", e)
		}
	}
}

// A compaction must end below the warning level when it can. With large kept
// turns the note alone leaves the estimate between the warning and compaction
// levels; the kept results are cut too, so the next request does not compact
// again.
func TestCompactionEndsBelowWarningLevel(t *testing.T) {
	// Seven small turns, then one whose result alone is above the warning
	// level: one turn is kept and its result cut.
	big := "head -c 20000 /dev/zero | tr '\\0' x"
	var script []fakellm.Step
	for i := 0; i < 7; i++ {
		script = append(script, fakellm.Step{Commands: []string{"echo hi"}, Usage: ctxUsage(100)})
	}
	script = append(script,
		fakellm.Step{Commands: []string{big}, Usage: ctxUsage(900)}, // 90%: compact
		fakellm.Step{Text: "Asked: go. Done: ran steps."},           // the note
		fakellm.Step{Commands: []string{big}, Usage: ctxUsage(500)}, // below the warning level
		fakellm.Step{Text: "done", Usage: ctxUsage(500)})
	f := fakellm.New(t, script...)
	s := limitSession(t, f, fakellm.New(t))
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if n := f.Requests(); n != 11 {
		t.Fatalf("%d requests, want 11 (eight steps, one note, two more)", n)
	}
	if !strings.Contains(strings.Join(f.Messages(9), ""), "were cut by the framework") {
		t.Errorf("the kept turns' results were not shortened")
	}
	toolPairsWhole(t, f.Messages(9))
	events, _ := ReadEvents(s.Dir)
	n := 0
	for _, e := range events {
		if e.Type != "compact" {
			continue
		}
		n++
		if e.Fallback || e.BytesSaved == 0 || e.TurnsKept != 1 || e.ContextAfter >= 600 {
			t.Errorf("compact event = %+v: want a note, one turn kept, bytes saved and an estimate below 60%%", e)
		}
	}
	if n != 1 {
		t.Errorf("%d compactions, want 1", n)
	}
}

func TestCompactCut(t *testing.T) {
	user := `{"role":"user","content":"x"}`
	asst := `{"role":"assistant","content":"y"}`
	var msgs []string
	for i := 0; i < 6; i++ {
		msgs = append(msgs, asst, user)
	}
	raw := func(m []string) []json.RawMessage {
		var out []json.RawMessage
		for _, s := range m {
			out = append(out, json.RawMessage(s))
		}
		return out
	}
	six := raw(append([]string{user}, msgs...))
	seven := raw(append([]string{user}, append([]string{asst, user}, msgs...)...))
	turn := len(asst) + len(user)
	if cut, kept := compactCut(six, 1<<20); cut != 0 || kept != 0 {
		t.Errorf("6 turns: cut %d kept %d, want 0 and 0", cut, kept)
	}
	if cut, kept := compactCut(seven, 1<<20); cut != 3 || kept != 6 {
		t.Errorf("7 small turns: cut %d kept %d, want 3 and 6", cut, kept)
	}
	// Room for three turns keeps three.
	if cut, kept := compactCut(seven, 3*turn+1); cut != 9 || kept != 3 {
		t.Errorf("room for three: cut %d kept %d, want 9 and 3", cut, kept)
	}
	// With no room, one turn is still kept.
	if cut, kept := compactCut(seven, 0); cut != 13 || kept != 1 {
		t.Errorf("no room: cut %d kept %d, want 13 and 1", cut, kept)
	}
}

// A live trial on 2026-12-05 compacted before every request: six kept turns
// of results too short to cut were above the warning level by themselves.
func TestCompactionKeepsFewerTurnsWhenSixDoNotFit(t *testing.T) {
	cmd := "seq 1000 1450" // about 2.2 kB, under twice compactKeepBytes
	var script []fakellm.Step
	for i := 1; i <= 7; i++ {
		script = append(script, fakellm.Step{Commands: []string{cmd}, Usage: ctxUsage(100 * i)})
	}
	script = append(script,
		fakellm.Step{Commands: []string{cmd}, Usage: ctxUsage(900)}, // 90%: compact
		fakellm.Step{Text: "Asked: go. Done: ran steps."},           // the note
		fakellm.Step{Commands: []string{cmd}, Usage: ctxUsage(500)},
		fakellm.Step{Commands: []string{cmd}, Usage: ctxUsage(650)},
		fakellm.Step{Text: "done", Usage: ctxUsage(800)})
	f := fakellm.New(t, script...)
	s := limitSession(t, f, fakellm.New(t))
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if n := f.Requests(); n != 12 {
		t.Fatalf("%d requests, want 12 (eleven steps and one note)", n)
	}
	toolPairsWhole(t, f.Messages(9))
	events, _ := ReadEvents(s.Dir)
	n := 0
	for _, e := range events {
		if e.Type != "compact" {
			continue
		}
		n++
		if e.Fallback || e.TurnsKept < 1 || e.TurnsKept >= compactKeepTurns || e.ContextAfter >= 600 || e.BytesSaved != 0 {
			t.Errorf("compact event = %+v: want a note, fewer than %d turns kept, nothing cut and an estimate below 60%%", e, compactKeepTurns)
		}
	}
	if n != 1 {
		t.Errorf("%d compactions, want 1", n)
	}
}

func TestTierLimitWins(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo a"}}, fakellm.Step{Text: "done"})
	s := newSession(t, f)
	s.cfg.ContextLimit = 5000
	tier := s.cfg.Tiers["strong"]
	tier.ContextLimit = 800
	s.cfg.Tiers["strong"] = tier
	s.client, _ = s.cfg.Client("strong")
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if got := s.Context().Limit; got != 800 {
		t.Errorf("context limit = %d, the tier's own 800 should win", got)
	}
}

func driverScript(turns int) []fakellm.Step {
	var script []fakellm.Step
	for i := 1; i <= turns; i++ {
		script = append(script, fakellm.Step{Thinking: "plan", Commands: []string{"echo step" + itoa(i)}, Usage: ctxUsage(100 * i)})
	}
	return script
}

func TestContextInfo(t *testing.T) {
	f := fakellm.New(t, append(driverScript(1), fakellm.Step{Text: "done", Usage: ctxUsage(300)})...)
	s := limitSession(t, f, fakellm.New(t))
	info := s.Context()
	if info.Used != 0 || info.Limit != 1000 || info.WarnAt != 600 || info.CompactAt != 850 || info.Compactions != 0 || len(info.Parts) != 5 {
		t.Errorf("new session: %+v", info)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	info = s.Context()
	if info.Used != 300 || info.Messages == 0 || info.Window == 0 {
		t.Errorf("after turns: %+v", info)
	}
	var sum int64
	for _, n := range []string{"system", "user", "assistant", "toolOutput", "reasoning"} {
		p, ok := info.Parts[n]
		if !ok {
			t.Errorf("part %s missing", n)
		}
		sum += p.Tokens
	}
	if sum != info.Used {
		t.Errorf("parts sum to %d, want %d: %+v", sum, info.Used, info.Parts)
	}
	if info.Parts["system"].Bytes != len(s.Meta.System) || info.Parts["user"].Bytes == 0 || info.Parts["toolOutput"].Bytes == 0 {
		t.Errorf("parts: %+v", info.Parts)
	}
}

func TestCompactByDriver(t *testing.T) {
	coldSummaries(t)
	script := driverScript(10)
	script = append(script,
		fakellm.Step{Text: "done", Usage: ctxUsage(1100)},
		fakellm.Step{Text: "NOTES-OF-TEN", Usage: &fakellm.Usage{In: 500, Out: 20}})
	f := fakellm.New(t, script...)
	s := limitSession(t, f, fakellm.New(t))
	// Ten turns in one prompt; the step after the last is the note.
	s.cfg.ContextLimit = 100000
	if err := prompt(s); err != nil {
		t.Fatal(err)
	}
	before := len(s.messages)
	r := s.Compact(context.Background(), "the path /tmp/x")
	saved, err := os.ReadFile(filepath.Join(s.Dir, "edits", leftPad(s.Meta.Turn)+"-compact1.json"))
	var whole []json.RawMessage
	if err != nil || json.Unmarshal(saved, &whole) != nil || len(whole) != before || !strings.Contains(string(saved), "echo step5") {
		t.Errorf("the conversation before compaction was not kept whole: %v, %d of %d messages", err, len(whole), before)
	}
	if r.Err != nil || r.Skipped != "" || r.By != "main" || r.Cost <= 0 || r.After >= r.Before {
		t.Fatalf("result = %+v", r)
	}
	if len(s.messages) >= before {
		t.Errorf("transcript not shorter: %d of %d", len(s.messages), before)
	}
	req := f.System(f.Requests() - 1)
	if !strings.Contains(req, "Keep in particular: the path /tmp/x") {
		t.Errorf("summarizing request lacks the note: %s", req)
	}
	msgs := make([]string, len(s.messages))
	for i, m := range s.messages {
		msgs[i] = string(m)
	}
	if !strings.Contains(msgs[0], "NOTES-OF-TEN") || !strings.Contains(msgs[1], "echo step6") || strings.Contains(strings.Join(msgs, ""), "echo step5") || !strings.Contains(strings.Join(msgs, ""), "echo step10") {
		t.Errorf("kept turns wrong: %v", msgs)
	}
	toolPairsWhole(t, msgs)
	// The notes say where the old conversation is, and that file exists.
	wantPath := "$" + SessionEnv + "/edits/" + leftPad(s.Meta.Turn) + "-compact1.json"
	if !strings.Contains(msgs[0], wantPath) || !strings.Contains(msgs[0], "$"+SessionEnv+"/out") {
		t.Errorf("first message does not name %s and out/: %s", wantPath, msgs[0])
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "edits", leftPad(s.Meta.Turn)+"-compact1.json")); err != nil {
		t.Errorf("named snapshot missing: %v", err)
	}
	if s.Context().Compactions != 1 {
		t.Errorf("compactions = %d", s.Context().Compactions)
	}
	events, _ := ReadEvents(s.Dir)
	found := false
	for _, e := range events {
		if e.Type == "compact" && e.ByDriver && e.SummaryBy == "main" {
			found = true
		}
	}
	if !found {
		t.Errorf("no by_driver compact event: %v", events)
	}
}

func TestCompactNoteWithoutSnapshot(t *testing.T) {
	coldSummaries(t)
	script := append(driverScript(10),
		fakellm.Step{Text: "done", Usage: ctxUsage(1100)},
		fakellm.Step{Text: "NOTES-OF-TEN", Usage: &fakellm.Usage{In: 500, Out: 20}})
	s := limitSession(t, fakellm.New(t, script...), fakellm.New(t))
	s.cfg.ContextLimit = 100000
	if err := prompt(s); err != nil {
		t.Fatal(err)
	}
	// A file where the directory should be makes the save fail.
	if err := os.WriteFile(filepath.Join(s.Dir, "edits"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := s.Compact(context.Background(), ""); r.Err != nil || r.Skipped != "" {
		t.Fatalf("result = %+v", r)
	}
	first := string(s.messages[0])
	if !strings.Contains(first, "NOTES-OF-TEN") || strings.Contains(first, "compact1.json") || !strings.Contains(first, "$"+SessionEnv+"/out") {
		t.Errorf("first message = %s", first)
	}
}

func TestCompactSkippedWithFewTurns(t *testing.T) {
	f := fakellm.New(t, append(driverScript(2), fakellm.Step{Text: "done", Usage: ctxUsage(300)})...)
	s := limitSession(t, f, fakellm.New(t))
	s.cfg.ContextLimit = 100000
	if err := prompt(s); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	r := s.Compact(context.Background(), "")
	if r.Skipped != "nothing to compact" || r.Err != nil || r.Before != r.After || f.Requests() != reqs {
		t.Errorf("result = %+v", r)
	}
}

func prompt(s *Session) error {
	_, err := s.Prompt(context.Background(), "go", nil, Events{})
	return err
}

// tierMoveSession is a session with ten turns behind it and a context of
// `used` tokens, on the strong tier; the strong model's script continues
// with extra.
func tierMoveSession(t *testing.T, used int, extra []fakellm.Step, cheap *fakellm.Model) (*Session, *fakellm.Model) {
	t.Helper()
	script := append(driverScript(10), fakellm.Step{Text: "done", Usage: ctxUsage(used)})
	f := fakellm.New(t, append(script, extra...)...)
	s := limitSession(t, f, cheap)
	s.cfg.ContextLimit = 100000
	if err := prompt(s); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func TestSetTierTrimsWithHandoverNote(t *testing.T) {
	coldSummaries(t)
	cheap := fakellm.New(t, fakellm.Step{Text: "ok"})
	s, f := tierMoveSession(t, 25000, []fakellm.Step{{Text: "NOTES-FOR-HANDOVER", Usage: &fakellm.Usage{In: 500, Out: 20}}}, cheap)
	before := len(s.messages)
	reqs := f.Requests()
	r, err := s.SetTier(context.Background(), "cheap", true)
	if err != nil || r.Err != nil || r.By != "main" || r.After >= r.Before || r.Cost <= 0 {
		t.Fatalf("result = %+v, %v", r, err)
	}
	if f.Requests() != reqs+1 || !strings.Contains(f.System(reqs), "Another model takes over this conversation next. Write what it needs to continue without asking again") {
		t.Errorf("summarizing request: %d requests, system %q", f.Requests(), f.System(reqs))
	}
	if len(s.messages) >= before || s.Meta.Tier != "cheap" {
		t.Errorf("messages %d of %d, tier %s", len(s.messages), before, s.Meta.Tier)
	}
	if err := prompt(s); err != nil {
		t.Fatal(err)
	}
	if m := cheap.Messages(0); !strings.Contains(m[0], "NOTES-FOR-HANDOVER") {
		t.Errorf("first message to the cheap model: %s", m[0])
	}
	events, _ := ReadEvents(s.Dir)
	found := false
	for _, e := range events {
		if e.Type == "compact" && e.ByDriver && e.Reason == "model_change" {
			found = true
		}
	}
	if !found {
		t.Errorf("no model_change compact event")
	}
}

func TestSetTierMovesASessionSavedWithoutSetup(t *testing.T) {
	s, _ := tierMoveSession(t, 15000, nil, fakellm.New(t))
	s.Meta.Setup = nil // a session written before the setup was kept
	if _, err := s.SetTier(context.Background(), "cheap", true); err != nil || s.Meta.Tier != "cheap" {
		t.Fatalf("tier %s, err %v", s.Meta.Tier, err)
	}
	if s.Meta.Setup == nil || !strings.Contains(s.Meta.System, "Tool: bash") {
		t.Errorf("setup %v, system prompt not rebuilt", s.Meta.Setup)
	}
}

func TestSetTierDoesNotTrimUnderLevelOrWhenOptedOut(t *testing.T) {
	for name, c := range map[string]struct {
		used int
		trim bool
		want string
	}{"under": {15000, true, "under"}, "opted out": {25000, false, "turned off"}} {
		t.Run(name, func(t *testing.T) {
			s, f := tierMoveSession(t, c.used, nil, fakellm.New(t))
			before, reqs := len(s.messages), f.Requests()
			r, err := s.SetTier(context.Background(), "cheap", c.trim)
			if err != nil || !strings.Contains(r.Skipped, c.want) || f.Requests() != reqs || len(s.messages) != before || s.Meta.Tier != "cheap" {
				t.Errorf("result = %+v, %v; requests %d of %d", r, err, f.Requests(), reqs)
			}
		})
	}
}

func TestSetTierMovesWhenBothNotesFail(t *testing.T) {
	s, _ := tierMoveSession(t, 25000, nil, fakellm.New(t))
	before := len(s.messages)
	r, err := s.SetTier(context.Background(), "cheap", true)
	if err != nil || r.Err == nil || s.Meta.Tier != "cheap" || len(s.messages) != before {
		t.Errorf("result = %+v, %v; messages %d of %d", r, err, len(s.messages), before)
	}
}

func leftPad(n int) string {
	s := strconv.Itoa(n)
	for len(s) < 4 {
		s = "0" + s
	}
	return s
}

// coldSummaries makes the test's compactions send the stand-alone summary
// request, as they do when the prompt cache is cold.
func coldSummaries(t *testing.T) {
	t.Helper()
	warmSummary = false
	t.Cleanup(func() { warmSummary = true })
}

// brokenSession has ten turns behind it, and the result of the first call is
// gone, so the API (the fake one) refuses every request that carries it.
func brokenSession(t *testing.T, after ...fakellm.Step) (*Session, *fakellm.Model) {
	t.Helper()
	coldSummaries(t)
	script := append(driverScript(10), fakellm.Step{Text: "done", Usage: ctxUsage(1100)})
	f := fakellm.New(t, append(script, after...)...).RefuseBrokenHistory()
	s := limitSession(t, f, fakellm.New(t))
	s.cfg.ContextLimit = 100000
	if err := prompt(s); err != nil {
		t.Fatal(err)
	}
	s.messages[2] = json.RawMessage(`{"role":"user","content":"an edit replaced the results"}`)
	return s, f
}

// Each way of going on that the hint names leads to a prompt the API accepts.
func TestInvalidHistoryHintWaysOnWork(t *testing.T) {
	refused := func(t *testing.T, s *Session) {
		t.Helper()
		_, err := s.Prompt(context.Background(), "again", nil, Events{})
		if err == nil || !strings.Contains(err.Error(), llm.InvalidHistoryHint) {
			t.Fatalf("the broken conversation was not refused with the hint: %v", err)
		}
	}
	t.Run("compact", func(t *testing.T) {
		s, _ := brokenSession(t,
			fakellm.Step{Text: "NOTES"},
			fakellm.Step{Text: "accepted"})
		refused(t, s)
		if r := s.Compact(context.Background(), ""); r.Err != nil || r.Skipped != "" {
			t.Fatalf("compact: %+v", r)
		}
		res, err := s.Prompt(context.Background(), "again", nil, Events{})
		if err != nil || res.Text != "accepted" {
			t.Fatalf("after /compact: %q, %v", res.Text, err)
		}
	})
	t.Run("clear", func(t *testing.T) {
		s, _ := brokenSession(t, fakellm.Step{Text: "accepted"})
		refused(t, s)
		fresh, err := New(s.cfg, Options{Cwd: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		res, err := fresh.Prompt(context.Background(), "again", nil, Events{})
		if err != nil || res.Text != "accepted" {
			t.Fatalf("after /clear: %q, %v", res.Text, err)
		}
	})
}
