package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func newSession(t *testing.T, f *fakellm.Model) *Session {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLoopRunsCommandsAndEnds(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Thinking: "plan", Text: "Looking.", Commands: []string{"echo hello > f.txt; echo wrote", "exit 3"}},
		fakellm.Step{Text: "Done: f.txt"},
	)
	s := newSession(t, f)
	var streamed strings.Builder
	var tools []string
	res, err := s.Prompt(context.Background(), "make f.txt", nil, Events{
		Text:      func(d string) { streamed.WriteString(d) },
		ToolStart: func(_, c string, _ int) { tools = append(tools, c) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != llm.StopEnd || res.Text != "Done: f.txt" {
		t.Fatalf("result = %+v", res)
	}
	if got := streamed.String(); got != "Looking.Done: f.txt" {
		t.Errorf("streamed %q", got)
	}
	if len(tools) != 2 {
		t.Errorf("tools started: %v", tools)
	}
	if b, _ := os.ReadFile(filepath.Join(s.Meta.Cwd, "f.txt")); string(b) != "hello\n" {
		t.Errorf("f.txt = %q", b)
	}
	// The second request carries both results and the status line in one
	// user message, after the assistant message with its reasoning intact.
	msgs := f.Messages(1)
	if len(msgs) != 3 {
		t.Fatalf("second request had %d messages: %v", len(msgs), msgs)
	}
	if !strings.Contains(msgs[1], `"thinking":"plan"`) || !strings.Contains(msgs[1], `"signature":"sig"`) {
		t.Errorf("assistant message lost its reasoning: %s", msgs[1])
	}
	for _, want := range []string{`wrote\n[exit code: 0]`, `[exit code: 3]`, `[harness] turn 1 | last call cached 100, written 5 | total in 115 (cached 100) out 20 | $`} {
		if !strings.Contains(msgs[2], want) {
			t.Errorf("results message lacks %q: %s", want, msgs[2])
		}
	}
	if s.Meta.Turn != 2 || s.Meta.Usage.Out != 40 {
		t.Errorf("meta = %+v", s.Meta)
	}
	// The session reloads from disk with the same conversation.
	again, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Messages()) != 4 {
		t.Errorf("reloaded %d messages, want 4", len(again.Messages()))
	}
}

func TestModelEditsItsTranscript(t *testing.T) {
	// Turn 1 produces a long output. In turn 2 the model shortens that
	// output in transcript.json. Turn 3 must be sent the shortened history,
	// with reasoning written after the edited message removed.
	edit := `python3 - <<'EOF'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[2]["content"][0]["content"] = "(long output removed)"
json.dump(m, open(p, "w"))
EOF`
	f := fakellm.New(t,
		fakellm.Step{Thinking: "first", Commands: []string{"seq 1 500"}},
		fakellm.Step{Thinking: "second", Commands: []string{edit}},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
		t.Fatal(err)
	}
	msgs := f.Messages(2)
	if len(msgs) != 5 {
		t.Fatalf("third request had %d messages", len(msgs))
	}
	if !strings.Contains(msgs[2], "(long output removed)") || strings.Contains(msgs[2], "499") {
		t.Errorf("the edit was not sent: %.200s", msgs[2])
	}
	if !strings.Contains(msgs[1], `"thinking":"first"`) {
		t.Errorf("reasoning before the edit should stay: %s", msgs[1])
	}
	if strings.Contains(msgs[3], `"thinking"`) {
		t.Errorf("reasoning after the edit should be removed: %s", msgs[3])
	}
	if !strings.Contains(msgs[3], `"tool_use"`) {
		t.Errorf("the tool call must stay: %s", msgs[3])
	}
}

func TestRefusedEditIsUndone(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{`echo '[{"role":"user","content":"rewritten"}]' > "$STUDIO_AGENT_SESSION/transcript.json"`}},
		fakellm.Step{Status: 400, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"bad history"}}`},
		fakellm.Step{Text: "fine"},
	)
	s := newSession(t, f)
	res, err := s.Prompt(context.Background(), "original task", nil, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "fine" {
		t.Fatalf("result = %+v", res)
	}
	if got := f.Messages(1); !strings.Contains(got[0], "rewritten") {
		t.Errorf("the edit should have been tried first: %v", got)
	}
	last := f.Messages(2)
	if !strings.Contains(last[0], "original task") {
		t.Errorf("the original history should be back: %s", last[0])
	}
	if !strings.Contains(last[len(last)-1], "the edit was undone") || !strings.Contains(last[len(last)-1], "bad history") {
		t.Errorf("the model should be told why: %s", last[len(last)-1])
	}
}

func TestBrokenEditIsIgnored(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{`echo 'not json' > "$STUDIO_AGENT_SESSION/transcript.json"`}},
		fakellm.Step{Text: "fine"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "task", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	msgs := f.Messages(1)
	if !strings.Contains(msgs[0], "task") || !strings.Contains(msgs[2], "was not used") {
		t.Errorf("want the old history and a note: %v", msgs)
	}
}

func TestTimeoutKillsTheCommandAndItsChildren(t *testing.T) {
	dir := t.TempDir()
	start := time.Now()
	out, exit, run := runBash(context.Background(), "(sleep 30; echo late > late.txt) & sleep 30", dir, "", nil, 1, os.Environ(), filepath.Join(dir, "o.log"), nil, nil, nil)
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
	if exit != -1 || !strings.Contains(out, "timed out after 1s") || !run.TimedOut || run.Cancelled {
		t.Errorf("out = %q exit = %d run = %+v", out, exit, run)
	}
}

// cancelOnceMade calls cancel when the session's commands have made all the
// files in its directory, so when they run. After a fixed wait instead, a slow
// machine may not have called the model yet, and the next prompt then runs the
// commands that should have been cancelled.
func cancelOnceMade(ctx context.Context, cancel func(), s *Session, files ...string) {
	for ; ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
		if !slices.ContainsFunc(files, func(f string) bool {
			_, err := os.Stat(filepath.Join(s.Meta.Cwd, f))
			return err != nil
		}) {
			cancel()
		}
	}
}

func TestCancelStopsARunningCommand(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"touch started; sleep 30", "echo never"}}, fakellm.Step{Text: "next"})
	s := newSession(t, f)
	// One at a time, so the second call is still waiting when the cancel comes.
	s.cfg.MaxParallel = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cancelOnceMade(ctx, cancel, s, "started")
	start := time.Now()
	res, err := s.Prompt(ctx, "go", nil, Events{})
	if err != nil || res.Stop != "cancelled" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
	// The conversation is still valid: every call has a result, so the next
	// prompt can go on.
	res, err = s.Prompt(context.Background(), "and now?", nil, Events{})
	if err != nil || res.Text != "next" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	msgs := f.Messages(1)
	if !strings.Contains(msgs[2], "the command was killed") || !strings.Contains(msgs[2], "cancelled before this command ran") {
		t.Errorf("results after cancel: %s", msgs[2])
	}
}

// sleeps are three calls in one reply that each take a second.
var sleeps = []string{"sleep 1; echo first", "sleep 1; echo second", "sleep 1; echo third"}

func TestCallsOfOneReplyRunAtTheSameTime(t *testing.T) {
	// Each call records that it started, then waits until all three have
	// started (up to 10 s), so the test passes only if they overlap.
	dir := t.TempDir()
	var barrier []string
	for _, name := range []string{"first", "second", "third"} {
		barrier = append(barrier, fmt.Sprintf(
			"touch %[1]s/%[2]s; i=0; while [ $(ls %[1]s | wc -l) -lt 3 ]; do i=$((i+1)); [ $i -gt 200 ] && { echo never overlapped; exit 1; }; sleep 0.05; done; echo %[2]s",
			dir, name))
	}
	f := fakellm.New(t, fakellm.Step{Commands: barrier}, fakellm.Step{Text: "done"})
	s := newSession(t, f)
	var mu sync.Mutex
	var events []string
	_, err := s.Prompt(context.Background(), "go", nil, Events{
		ToolStart: func(id, _ string, _ int) { mu.Lock(); events = append(events, "start "+id); mu.Unlock() },
		ToolEnd:   func(id, _ string, _ int, _ time.Duration) { mu.Lock(); events = append(events, "end "+id); mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 6 {
		t.Fatalf("events = %v", events)
	}
	for i, e := range events {
		if strings.HasPrefix(e, "start ") != (i < 3) {
			t.Errorf("every start should come before any end: %v", events)
			break
		}
	}
	// The results come back in the order of the calls, in one message.
	msgs := f.Messages(1)
	if len(msgs) != 3 {
		t.Fatalf("second request had %d messages", len(msgs))
	}
	first, second, third := strings.Index(msgs[2], "first"), strings.Index(msgs[2], "second"), strings.Index(msgs[2], "third")
	if first < 0 || !(first < second && second < third) {
		t.Errorf("results out of order: %s", msgs[2])
	}
	if !strings.Contains(f.System(0), "Tool: bash; calls made in one reply run at the same time.") {
		t.Errorf("the system prompt should say calls run at the same time: %.300s", f.System(0))
	}
	if !strings.Contains(f.System(0), " edit <file> [-all] [-sep <marker>]: replace one exact block of text") {
		t.Errorf("the system prompt should list the edit command: %s", f.System(0))
	}
	for _, id := range []string{"call_1_0", "call_1_1", "call_1_2"} {
		if !strings.Contains(msgs[2], id) {
			t.Errorf("no result for %s: %s", id, msgs[2])
		}
	}
}

func TestMaxParallelOneRunsCallsInTurn(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: sleeps}, fakellm.Step{Text: "done"})
	s := newSession(t, f)
	s.cfg.MaxParallel = 1
	start := time.Now()
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 3*time.Second {
		t.Errorf("one at a time, three one-second calls took only %s", took)
	}
}

func TestCancelKillsEveryRunningCall(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"touch a; sleep 30", "touch b; sleep 30", "touch c; sleep 30"}},
		fakellm.Step{Text: "next"},
	)
	s := newSession(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go cancelOnceMade(ctx, cancel, s, "a", "b", "c")
	start := time.Now()
	res, err := s.Prompt(ctx, "go", nil, Events{})
	if err != nil || res.Stop != "cancelled" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("took %s", took)
	}
	res, err = s.Prompt(context.Background(), "and now?", nil, Events{})
	if err != nil || res.Text != "next" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	msgs := f.Messages(1)
	if n := strings.Count(msgs[2], "the command was killed"); n != 3 {
		t.Errorf("%d of 3 commands were killed: %s", n, msgs[2])
	}
}

func TestLongOutputIsCutWithAPointerToTheFile(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "out", "o.log")
	out, _, run := runBash(context.Background(), "head -c 300000 /dev/zero | tr '\\0' 'a'; echo END", dir, "", nil, 20, os.Environ(), log, nil, nil, nil)
	if len(out) > outputCap+500 {
		t.Errorf("output is %d bytes", len(out))
	}
	if !run.Cut || run.OutputBytes != 300004 {
		t.Errorf("run = %+v", run)
	}
	// The file is named through the session's variable, and a command that
	// follows it finds the whole output.
	ref := "$" + SessionEnv + "/out/o.log"
	if !strings.Contains(out, "the whole output is in "+ref+" ") || strings.Contains(out, dir) || !strings.Contains(out, "END\n[exit code: 0]") {
		t.Errorf("want a pointer to the file and the tail: %.200s … %s", out, out[len(out)-100:])
	}
	size, exit, _ := runBash(context.Background(), `wc -c < "`+ref+`"`, dir, "", nil, 20, append(os.Environ(), SessionEnv+"="+dir), filepath.Join(dir, "out", "size.log"), nil, nil, nil)
	if exit != 0 || !strings.Contains(size, "300004") {
		t.Errorf("following the pointer: exit %d, %q", exit, size)
	}
}

func TestForkContinuesFromTheSamePoint(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "one"},
		fakellm.Step{Text: "on the original"},
		fakellm.Step{Text: "on the fork"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	fork, err := Fork(s.cfg, s.Dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if fork.Meta.ID == s.Meta.ID || fork.Meta.System != s.Meta.System || fork.Meta.Turn != 1 {
		t.Fatalf("fork meta = %+v", fork.Meta)
	}
	if _, err := s.Prompt(context.Background(), "a turn to drop", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, err := fork.Prompt(context.Background(), "the turn to keep", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	// The fork never saw the dropped turn, and both sessions sent the same
	// system prompt, so the fork's earlier reasoning stays valid.
	msgs := f.Messages(2)
	if len(msgs) != 3 || strings.Contains(strings.Join(msgs, ""), "a turn to drop") || !strings.Contains(msgs[2], "the turn to keep") {
		t.Errorf("fork sent %v", msgs)
	}
	if f.System(0) != f.System(2) || strings.Contains(f.System(0), s.Dir) {
		t.Errorf("the system prompt should be the same for every session")
	}
}

// A refusal comes as HTTP 200 and may hold a complete command before it. None
// of it is run, and none of it is in the next request.
func TestRefusedReplyIsNotRunOrKept(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "First I will", Commands: []string{"echo ran > refused.txt"}, Stop: "refusal"},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	res, err := s.Prompt(context.Background(), "go", nil, Events{})
	if err != nil || res.Stop != llm.StopRefusal || res.Text != "" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(s.Meta.Cwd, "refused.txt")); err == nil {
		t.Error("a command of the refused reply ran")
	}
	if _, err := s.Prompt(context.Background(), "something else", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if msgs := f.Messages(1); len(msgs) != 2 || strings.Contains(strings.Join(msgs, ""), "First I will") {
		t.Errorf("the refused reply was sent back: %v", msgs)
	}
}

// A reply with no text and no command is not an answer: the prompt does not
// end as done, and the next request does not carry the empty turn.
func TestEmptyReplyIsNotDone(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo a"}},
		fakellm.Step{Thinking: "nothing to say"},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	res, err := s.Prompt(context.Background(), "go", nil, Events{})
	if err != nil || res.Stop != StopEmpty || res.Text != "" {
		t.Fatalf("result = %+v, %v", res, err)
	}
	found := false
	for _, e := range readEvents(t, s) {
		found = found || e.Type == "empty_reply"
	}
	if !found {
		t.Error("no empty_reply event")
	}
	if _, err := s.Prompt(context.Background(), "go on", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if msgs := strings.Join(f.Messages(2), "\n"); strings.Contains(msgs, "nothing to say") || strings.Contains(msgs, "(no reply)") {
		t.Errorf("the empty reply was sent back: %s", msgs)
	}
}

// The turn footer is cut from replayed text, wherever the wire format put it.
func TestWithoutFooter(t *testing.T) {
	for in, want := range map[string]string{
		"[harness] turn 3 | context 1 tokens":                       "",
		"out\n[exit code: 0]\n\n[harness] turn 3 | context 1":       "out\n[exit code: 0]",
		"note\n[harness] turn 3 | context":                          "note",
		"out\n[exit code: 0]":                                       "out\n[exit code: 0]",
		"[harness] turn 2 is mentioned\nbut the footer is not last": "[harness] turn 2 is mentioned\nbut the footer is not last",
	} {
		if got := withoutFooter(in); got != want {
			t.Errorf("withoutFooter(%q) = %q, want %q", in, got, want)
		}
	}
}

// standIn makes the agent believe its binary sits alone in a new directory,
// which it returns.
func standIn(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "studio-agent")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := executable
	executable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { executable = old })
	return dir
}

// testTool is a tool no host has installed. Tests add it to knownTools so
// that what they see does not depend on the host: commands run in a login
// shell, whose profile may put the host's own redline or gh first on PATH.
const testTool = "zz-studio-agent-test-tool"

func addTestTool(t *testing.T) {
	t.Helper()
	old := knownTools
	knownTools = append(knownTools[:len(knownTools):len(knownTools)], struct{ name, what string }{testTool, "a test tool"})
	t.Cleanup(func() { knownTools = old })
}

func TestToolsBesideTheBinaryAreListedAndRun(t *testing.T) {
	bin := standIn(t)
	addTestTool(t)
	path := os.Getenv("PATH")
	if err := os.WriteFile(filepath.Join(bin, testTool), []byte("#!/bin/sh\necho test tool ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{testTool}},
		fakellm.Step{Text: "Done."},
	)
	s := newSession(t, f)
	if !strings.Contains(s.Meta.System, "\n- "+testTool+": ") {
		t.Errorf("system prompt does not list %s:\n%s", testTool, s.Meta.System)
	}
	if _, err := s.Prompt(context.Background(), "run the test tool", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if msgs := f.Messages(1); !strings.Contains(msgs[len(msgs)-1], `test tool ran\n[exit code: 0]`) {
		t.Errorf("the command could not run %s: %s", testTool, msgs[len(msgs)-1])
	}
	if got := os.Getenv("PATH"); got != path {
		t.Errorf("the agent's own PATH changed to %q", got)
	}
}

func TestNoToolsInstalledListsNone(t *testing.T) {
	standIn(t)
	addTestTool(t)
	s := newSession(t, fakellm.New(t))
	if strings.Contains(s.Meta.System, "\n- "+testTool+": ") {
		t.Errorf("system prompt lists %s:\n%s", testTool, s.Meta.System)
	}
}

// hostProfile gives commands a login profile, through HOME, that puts a
// directory holding the host's own studio-agent and redline first on PATH.
func hostProfile(t *testing.T) {
	t.Helper()
	home, host := t.TempDir(), t.TempDir()
	for _, name := range []string{"studio-agent", "redline"} {
		if err := os.WriteFile(filepath.Join(host, name), []byte("#!/bin/sh\necho host "+name+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	profile := "export PATH=" + host + ":$PATH\n"
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
}

func TestAgentDirectoryStaysFirstAfterTheProfile(t *testing.T) {
	bin := standIn(t)
	hostProfile(t)
	for _, name := range []string{"studio-agent", "redline"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho our "+name+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := "studio-agent; redline"
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{command}},
		fakellm.Step{Text: "Done."},
	)
	s := newSession(t, f)
	var started []string
	if _, err := s.Prompt(context.Background(), "run them", nil, Events{
		ToolStart: func(_, c string, _ int) { started = append(started, c) },
	}); err != nil {
		t.Fatal(err)
	}
	msgs := f.Messages(1)
	if got := msgs[len(msgs)-1]; !strings.Contains(got, `our studio-agent\nour redline\n[exit code: 0]`) {
		t.Errorf("the host's copies ran instead of the ones beside the agent: %s", got)
	}
	if len(started) != 1 || started[0] != command {
		t.Errorf("the driver was shown %q, want the model's own command", started)
	}
	var recorded []string
	for _, e := range readEvents(t, s) {
		if e.Type == "command" {
			recorded = append(recorded, e.Command)
		}
	}
	if len(recorded) != 1 || recorded[0] != command {
		t.Errorf("the event log records %q, want the model's own command", recorded)
	}
}

func TestCommandTextReachesBashUnchanged(t *testing.T) {
	standIn(t)
	hostProfile(t)
	command := "x='single \"q\" $HOME'; echo \"$x\"\n" +
		"cat <<'EOF'\nheredoc $HOME `x` \\n\nEOF\n" +
		"echo \"zero=$0 args=$# first=[$1]\"\n" +
		"echo 'it''s' \"a\\\"b\" 'back\\slash'"
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{command, "echo before; exit 7"}},
		fakellm.Step{Text: "Done."},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "run it", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	msgs := f.Messages(1)
	got := msgs[len(msgs)-1]
	want := `single \"q\" $HOME\nheredoc $HOME ` + "`x`" + ` \\n\nzero=bash args=0 first=[]\nits a\"b back\\slash\n[exit code: 0]`
	if !strings.Contains(got, want) {
		t.Errorf("the command did not run as written:\ngot  %s\nwant %s", got, want)
	}
	if !strings.Contains(got, `before\n[exit code: 7]`) {
		t.Errorf("the failing command's exit code is not reported: %s", got)
	}
}

func TestAutoWithoutDecisionModelRunsStrongAndSaysWhy(t *testing.T) {
	f := fakellm.New(t)
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: config.Auto, DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if s.Meta.Tier != config.Strong {
		t.Errorf("tier = %q", s.Meta.Tier)
	}
	for _, e := range readEvents(t, s) {
		if e.Type == "tier" {
			return
		}
	}
	t.Error("no tier event")
}

func TestSteerJoinsAfterToolResults(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo hi"}},
		fakellm.Step{Text: "done"},
	)
	s := newSession(t, f)
	res, err := s.Prompt(context.Background(), "go", nil, Events{
		ToolStart: func(string, string, int) { s.Steer("actually, stop", nil) },
	})
	if err != nil || res.Text != "done" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	msgs := f.Messages(1)
	if len(msgs) != 4 || !strings.Contains(msgs[2], "exit code: 0") || !strings.Contains(msgs[3], "actually, stop") {
		t.Fatalf("second request: %v", msgs)
	}
	evs, _ := ReadEvents(s.Dir)
	found := false
	for _, e := range evs {
		found = found || e.Type == "steer"
	}
	if !found {
		t.Error("no steer event")
	}
}

func TestSteerAsTurnEndsReachesModel(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "first"}, fakellm.Step{Text: "second"})
	s := newSession(t, f)
	sent := false
	res, err := s.Prompt(context.Background(), "go", nil, Events{
		Text: func(string) {
			if !sent {
				sent = true
				s.Steer("late", nil)
			}
		},
	})
	if err != nil || res.Text != "second" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	msgs := f.Messages(1)
	if !strings.Contains(msgs[len(msgs)-1], "late") {
		t.Fatalf("second request: %v", msgs)
	}
}

// A steer the cancelled prompt never read is kept, saved with the session, and
// read by the next turn, also in a process that loaded the session afresh.
func TestKeptSteerSurvivesCancelAndReload(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"sleep 5"}}, fakellm.Step{Text: "answered"})
	s := newSession(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := s.Prompt(ctx, "go", nil, Events{
		ToolStart: func(string, string, int) {
			s.Steer("also do this", nil)
			cancel()
		},
	})
	if err != nil || res.Stop != "cancelled" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if !s.HasQueued() {
		t.Fatal("the steer was dropped when the prompt was cancelled")
	}
	loaded, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.HasQueued() {
		t.Fatal("the kept steer is not in the saved session")
	}
	if _, err := loaded.Prompt(context.Background(), "next", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if loaded.HasQueued() {
		t.Error("the steer is still queued after a turn")
	}
	msgs := f.Messages(1)
	if !strings.Contains(strings.Join(msgs, "\n"), "also do this") {
		t.Fatalf("the model never saw the kept steer: %v", msgs)
	}
	again, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.HasQueued() {
		t.Error("a steer the model read came back on reload")
	}
}

// A steer loaded from the saved session has no id: another client's steers
// may be numbered the same, and taking back that id takes back the new one.
// The prompt that reads it hands its text to Events.Restored, once.
func TestLoadedSteerHasNoIDAndIsReportedWhenRead(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"sleep 5"}}, fakellm.Step{Text: "answered"})
	s := newSession(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := s.Prompt(ctx, "go", nil, Events{
		ToolStart: func(string, string, int) {
			s.SteerID("tui-1", "old steer", nil)
			cancel()
		},
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	// A prompt is running: a steer is taken now.
	loaded.steering = true
	if !loaded.SteerID("tui-1", "new steer", nil) {
		t.Fatal("the new steer was refused")
	}
	if !loaded.Unsteer("tui-1") {
		t.Fatal("the new steer could not be taken back")
	}
	if n := loaded.steerPending(); n != 1 || loaded.steers[0].text != "old steer" {
		t.Fatalf("the saved steer should stay: %+v", loaded.steers)
	}
	loaded.steering = false
	var restored []string
	if _, err := loaded.Prompt(context.Background(), "next", nil, Events{
		Restored: func(text string, _ []llm.Image) { restored = append(restored, text) },
	}); err != nil {
		t.Fatal(err)
	}
	if len(restored) != 1 || restored[0] != "old steer" {
		t.Fatalf("restored = %q, want the saved steer once", restored)
	}
}

func TestForkSurvivesDeletingTheOriginal(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"out/0001-0.log", "edits/0001.json", "jobs/1.log"} {
		p := filepath.Join(s.Dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("saved "+rel), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Put references to both files into the transcript, as notes do.
	note, _ := json.Marshal(map[string]any{"role": "user", "content": "see " + filepath.Join(s.Dir, "out/0001-0.log") + " and " + filepath.Join(s.Dir, "edits/0001.json") + " and " + filepath.Join(s.Dir, "jobs/1.log")})
	thinking := `{"type":"thinking","thinking":"full output is in ` + filepath.Join(s.Dir, "out/0001-0.log") + `","signature":"sig"}`
	s.messages = append(s.messages,
		json.RawMessage(`{"role":"assistant","content":[`+thinking+`]}`),
		note,
		json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"after the note","signature":"sig"},{"type":"text","text":"noted"}]}`),
		json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":"in `+filepath.Join(s.Dir, "out/0001-0.log")+`"}]}`))
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	orig := s.Dir
	fork, err := Fork(s.cfg, orig, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(orig); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(fork.Dir, "transcript.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), thinking[:20]) || strings.Count(string(raw), orig) != 1 || !strings.Contains(string(raw), `"thinking":"full output is in `+orig) {
		t.Fatalf("only the thinking block should still name the original: %s", raw)
	}
	// The note was rewritten, so the reasoning after it no longer fits what
	// came before it; the reply it belonged to stays.
	if strings.Contains(string(raw), "after the note") || !strings.Contains(string(raw), "noted") {
		t.Errorf("reasoning after the first rewritten message should be gone: %s", raw)
	}
	raw = []byte(strings.Replace(string(raw), orig, "ORIG", 1))
	re := regexp.MustCompile(regexp.QuoteMeta(fork.Dir) + `/[\w./-]+`)
	paths := re.FindAllString(string(raw), -1)
	n := 0
	for _, p := range paths {
		if strings.HasSuffix(p, "transcript.json") {
			continue
		}
		n++
		if _, err := os.ReadFile(p); err != nil {
			t.Errorf("referenced file missing: %v", err)
		}
	}
	if n < 4 {
		t.Errorf("found %d referenced paths in %s", n, raw)
	}
}

// pyEdit is a Python rewrite of transcript.json: it shortens message 4, the
// output of the second command, and leaves the rest as it was.
const pyEdit = `python3 - <<'EOF2'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[4]["content"][0]["content"] = "(removed)"
json.dump(m, open(p, "w"))
EOF2`

func TestPythonEditKeepsEarlierReasoningWhateverTheEscapes(t *testing.T) {
	for _, first := range []string{"go", "fix <b> & <i>", "café"} {
		t.Run(first, func(t *testing.T) {
			f := fakellm.New(t,
				fakellm.Step{Thinking: "one", Commands: []string{"echo a"}},
				fakellm.Step{Thinking: "two", Commands: []string{"seq 1 300"}},
				fakellm.Step{Thinking: "three", Commands: []string{pyEdit}},
				fakellm.Step{Text: "ok"},
			)
			s := newSession(t, f)
			if _, err := s.Prompt(context.Background(), first, nil, Events{}); err != nil {
				t.Fatal(err)
			}
			msgs := f.Messages(3)
			if len(msgs) != 7 {
				t.Fatalf("fourth request had %d messages", len(msgs))
			}
			if !strings.Contains(msgs[4], "(removed)") {
				t.Errorf("the edit was not sent: %.200s", msgs[4])
			}
			for _, i := range []int{1, 3} {
				if !strings.Contains(msgs[i], `"thinking"`) {
					t.Errorf("reasoning in message %d should stay: %s", i, msgs[i])
				}
			}
			if strings.Contains(msgs[5], `"thinking"`) {
				t.Errorf("reasoning after the edit should be removed: %s", msgs[5])
			}
		})
	}
}

func TestPythonRewriteWithoutChangesIsNotAnEdit(t *testing.T) {
	rewrite := `python3 -c 'import json,os; p=os.environ["STUDIO_AGENT_SESSION"]+"/transcript.json"; json.dump(json.load(open(p)), open(p,"w"))'`
	f := fakellm.New(t,
		fakellm.Step{Thinking: "one", Commands: []string{"echo a"}},
		fakellm.Step{Thinking: "two", Commands: []string{rewrite}},
		fakellm.Step{Text: "ok"},
	)
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "fix <b> café", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	for _, m := range f.Messages(2) {
		if strings.Contains(m, "transcript") && strings.Contains(m, "edit") && strings.Contains(m, "[harness]") && strings.Contains(m, "removed") {
			t.Errorf("a rewrite without changes was treated as an edit: %s", m)
		}
	}
	if !strings.Contains(f.Messages(2)[3], `"thinking":"two"`) {
		t.Errorf("reasoning should stay: %s", f.Messages(2)[3])
	}
}

func TestSameJSON(t *testing.T) {
	same := [][2]string{
		{`{"a":"\u003cb\u003e \u0026 \u00e9"}`, `{ "a": "<b> & é" }`},
		{`{"a":1,"b":[1,2]}`, `{"b":[1,2],"a":1}`},
		{`1`, `1.0`},
	}
	for _, c := range same {
		if !sameJSON(json.RawMessage(c[0]), json.RawMessage(c[1])) {
			t.Errorf("%s and %s should be the same", c[0], c[1])
		}
	}
	differ := [][2]string{
		{`{"a":"<"}`, `{"a":">"}`},
		{`9007199254740993`, `9007199254740992`},
		{`[1,2]`, `[2,1]`},
		{`{"a":1}`, `{"a":1,"b":null}`},
	}
	for _, c := range differ {
		if sameJSON(json.RawMessage(c[0]), json.RawMessage(c[1])) {
			t.Errorf("%s and %s should differ", c[0], c[1])
		}
	}
}

// Messages kept with their reasoning are sent as they were, even when the
// edited file spells them differently (here: sorted keys).
func TestReadEditKeepsOriginalUnchangedMessages(t *testing.T) {
	before := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"go"}`),
		json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"sig"},{"type":"tool_use","id":"t1","name":"bash","input":{"timeout_s":5,"command":"ls"}}]}`),
		json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"long long long output"}]}`),
	}
	written := []byte("[" + string(before[0]) + "," + string(before[1]) + "," + string(before[2]) + "]")
	dir := t.TempDir()
	// Every message with sorted keys; the last one really changed.
	edited := `[{"content":"go","role":"user"},` +
		`{"content":[{"signature":"sig","thinking":"hm","type":"thinking"},{"id":"t1","input":{"command":"ls","timeout_s":5},"name":"bash","type":"tool_use"}],"role":"assistant"},` +
		`{"content":[{"content":"short","tool_use_id":"t1","type":"tool_result"}],"role":"user"}]`
	if err := os.WriteFile(filepath.Join(dir, "transcript.json"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Session{Dir: dir, written: written}
	got, stat, err := s.readEdit(before)
	if err != nil {
		t.Fatal(err)
	}
	if stat.firstChanged != 2 || len(got) != 3 {
		t.Fatalf("firstChanged = %d, messages = %d", stat.firstChanged, len(got))
	}
	for i := 0; i < stat.firstChanged; i++ {
		if !bytes.Equal(got[i], before[i]) {
			t.Errorf("message %d = %s, want the original %s", i, got[i], before[i])
		}
	}
}

// A shortened result counts by its decoded size, not by how the writer escaped it.
func TestDiffMessagesSizeIgnoresEscapes(t *testing.T) {
	result := func(s string) json.RawMessage {
		return json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + s + `"}]}`)
	}
	// Literal UTF-8 before; Python-style \u escapes after, longer in bytes but shorter in text.
	before := []json.RawMessage{result("éééééééé")}
	after := []json.RawMessage{result(`\u00e9\u00e9\u00e9`)}
	d := diffMessages(before, after)
	if d.shortened != 1 || d.results != 1 || len(d.resultIDs) != 1 {
		t.Errorf("diff = %+v", d)
	}
}

func TestDiffMessagesIgnoresEscapes(t *testing.T) {
	user := func(s string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"role": "user", "content": s})
		return b
	}
	result := func(s string) json.RawMessage {
		return json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"` + s + `"}]}`)
	}
	before := []json.RawMessage{user("fix <b> & café"), result("long long long output")}
	after := []json.RawMessage{
		json.RawMessage(`{"content": "fix \u003cb\u003e \u0026 caf\u00e9", "role": "user"}`),
		result("short"),
	}
	d := diffMessages(before, after)
	if d.shortened != 1 || d.results != 1 || d.user != 0 || d.removed != 0 || d.added != 0 {
		t.Errorf("diff = %+v", d)
	}
}

// editFirstMessage is the first user message of the tests that edit the
// transcript. Go writes < and & as \u003c and \u0026 and keeps é; Python's
// json.dump writes é as \u00e9 and < and & as they are. A change to how
// edits are compared is only exercised when this message goes through both.
const editFirstMessage = "fix <b> & café"

// The bash tool's description names the output cap in words; it must move with
// the cap.
func TestBashDescriptionStatesTheOutputCap(t *testing.T) {
	thousands := func(n int) string { return fmt.Sprintf("%d,%03d", n/1000, n%1000) }
	for _, want := range []string{"over " + thousands(outputCap) + " bytes", "first and last " + thousands(outputCap/2)} {
		if !strings.Contains(llm.BashDesc, want) {
			t.Errorf("the bash tool's description lacks %q: %s", want, llm.BashDesc)
		}
	}
}
