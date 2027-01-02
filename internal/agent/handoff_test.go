package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// crossSession is a session with a GPT tier ("gpt", the Responses API) and an
// Opus tier ("opus", the Anthropic API), both local fakes, started on main.
func crossSession(t *testing.T, main string, gpt *responsesFake, opus *fakellm.Model) *Session {
	t.Helper()
	llm.Retries = 0
	srv := httptest.NewServer(gpt)
	t.Cleanup(srv.Close)
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: main, DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"gpt":  {API: "responses", BaseURL: srv.URL, KeyEnv: "TEST_KEY", Model: "gpt-6-luna", Stream: "off"},
		"opus": {API: "anthropic", BaseURL: opus.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func promptText1(t *testing.T, s *Session, text string) {
	t.Helper()
	if _, err := s.Prompt(context.Background(), text, nil, Events{}); err != nil {
		t.Fatal(err)
	}
}

// handoffUnchanged fails unless the session is as it was: tier, conversation, system
// prompt, and the copies in edits.
func handoffUnchanged(t *testing.T, s *Session, tier, system string, messages []json.RawMessage) {
	t.Helper()
	if s.Tier() != tier || s.Meta.System != system || string(mustJSON(t, s.messages)) != string(mustJSON(t, messages)) {
		t.Errorf("session changed: tier %s (want %s), %d messages (want %d)", s.Tier(), tier, len(s.messages), len(messages))
	}
	if m, _ := filepath.Glob(filepath.Join(s.Dir, "edits", "*handoff*")); len(m) > 0 {
		t.Errorf("a copy was left: %v", m)
	}
	again, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.Tier() != tier || len(again.Messages()) != len(messages) {
		t.Errorf("reloaded: tier %s, %d messages", again.Tier(), len(again.Messages()))
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHandoffGPTToOpus(t *testing.T) {
	gpt := &responsesFake{commands: []string{"echo one"}, reply: "GOAL-NOTE: edit a.go, next run tests"}
	opus := fakellm.New(t, fakellm.Step{Text: "on opus"})
	s := crossSession(t, "gpt", gpt, opus)
	promptText1(t, s, "do the work")
	dir, cwd, gptReqs := s.Dir, s.Meta.Cwd, len(gpt.inputs)
	old := append([]json.RawMessage(nil), s.messages...)

	res, err := s.SetTier(context.Background(), "opus", true)
	if err != nil || res.Err != nil {
		t.Fatalf("SetTier: %+v, %v", res, err)
	}
	if s.Dir != dir || s.Meta.Cwd != cwd || s.Tier() != "opus" || len(gpt.inputs) != gptReqs+1 {
		t.Errorf("dir %s cwd %s tier %s, %d gpt requests (want %d)", s.Dir, s.Meta.Cwd, s.Tier(), len(gpt.inputs), gptReqs+1)
	}
	if res.Handoff == "" || res.By != "main" || opus.Requests() != 0 {
		t.Errorf("result %+v; opus got %d requests before the next prompt", res, opus.Requests())
	}
	// The note request carried the conversation as text, not as the API's items.
	if k := gpt.kinds(gptReqs); k != "user" {
		t.Errorf("handoff request: %s", k)
	}

	// Reopened, the session is on opus with the note, and the old conversation
	// is in edits.
	again, err := LoadForWrite(s.cfg, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if again.Tier() != "opus" || len(again.Messages()) != 1 {
		t.Fatalf("reloaded: tier %s, %d messages", again.Tier(), len(again.Messages()))
	}
	saved, err := os.ReadFile(filepath.Join(dir, "edits", leftPad(again.Meta.Turn)+"-handoff1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(mustJSON(t, old)) != compactJSON(t, saved) {
		t.Errorf("the saved conversation differs from the old one: %s", saved)
	}
	promptText1(t, again, "continue")
	first := opus.Messages(0)
	if len(first) != 2 || !strings.Contains(first[0], "GOAL-NOTE: edit a.go") || !strings.Contains(first[0], "-handoff1.json") {
		t.Fatalf("messages sent to opus: %q", first)
	}
	for _, m := range first {
		for _, foreign := range []string{"encrypted_content", "function_call", "call_id", "ENC0", "fc_0", `"c0"`} {
			if strings.Contains(m, foreign) {
				t.Errorf("foreign %q sent to opus: %s", foreign, m)
			}
		}
	}
	if !strings.Contains(opus.System(0), "Tool: bash") {
		t.Errorf("opus system prompt: %.80s", opus.System(0))
	}
}

func TestHandoffOpusToGPT(t *testing.T) {
	gpt := &responsesFake{reply: "Done."}
	opus := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo one"}},
		fakellm.Step{Text: "first done"},
		fakellm.Step{Text: "OPUS-NOTE: next step is the tests"})
	s := crossSession(t, "opus", gpt, opus)
	promptText1(t, s, "do the work")
	dir := s.Dir
	if _, err := s.SetTier(context.Background(), "gpt", true); err != nil {
		t.Fatal(err)
	}
	if s.Dir != dir || s.Tier() != "gpt" || len(s.messages) != 1 {
		t.Fatalf("dir %s tier %s, %d messages", s.Dir, s.Tier(), len(s.messages))
	}
	gpt.reply = "on gpt"
	promptText1(t, s, "continue")
	if got := gpt.kinds(0); got != "user user" {
		t.Errorf("first gpt request: %s", got)
	}
	if !strings.Contains(mustStr(gpt.inputs[0][0]["content"]), "OPUS-NOTE") {
		t.Errorf("gpt was not given the note: %v", gpt.inputs[0][0])
	}
	raw, _ := json.Marshal(gpt.inputs[0])
	for _, foreign := range []string{"tool_use", "tool_result", "toolu_", "thinking", "signature"} {
		if strings.Contains(string(raw), foreign) {
			t.Errorf("foreign %q sent to gpt: %s", foreign, raw)
		}
	}
}

func mustStr(v any) string { b, _ := json.Marshal(v); return string(b) }

func compactJSON(t *testing.T, b []byte) string {
	t.Helper()
	var v []json.RawMessage
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return string(mustJSON(t, v))
}

func TestHandoffKeepIsRefusedAcrossFormats(t *testing.T) {
	gpt := &responsesFake{commands: []string{"echo one"}}
	opus := fakellm.New(t)
	s := crossSession(t, "gpt", gpt, opus)
	promptText1(t, s, "work")
	system, msgs, reqs := s.Meta.System, append([]json.RawMessage(nil), s.messages...), len(gpt.inputs)
	_, err := s.SetTier(context.Background(), "opus", false)
	if err == nil || !strings.Contains(err.Error(), "keep") || !strings.Contains(err.Error(), "handoff note") {
		t.Fatalf("err = %v", err)
	}
	if len(gpt.inputs) != reqs || opus.Requests() != 0 {
		t.Errorf("a model was asked: gpt %d of %d, opus %d", len(gpt.inputs), reqs, opus.Requests())
	}
	handoffUnchanged(t, s, "gpt", system, msgs)
}

func TestHandoffFailuresLeaveTheSessionAlone(t *testing.T) {
	cases := map[string]func(t *testing.T, s *Session, gpt *responsesFake) (context.Context, string){
		"note fails": func(t *testing.T, s *Session, gpt *responsesFake) (context.Context, string) {
			gpt.fail = true
			return context.Background(), "no handoff note"
		},
		"cancelled": func(t *testing.T, s *Session, gpt *responsesFake) (context.Context, string) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, "context canceled"
		},
		"target cannot be set up": func(t *testing.T, s *Session, gpt *responsesFake) (context.Context, string) {
			m := s.cfg.Tiers["opus"]
			m.API = "no-such-api"
			s.cfg.Tiers["opus"] = m
			return context.Background(), "unknown api"
		},
		"history cannot be copied": func(t *testing.T, s *Session, gpt *responsesFake) (context.Context, string) {
			// A file where the directory should be makes the copy fail.
			if err := os.WriteFile(filepath.Join(s.Dir, "edits"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return context.Background(), "could not be copied"
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			gpt := &responsesFake{commands: []string{"echo one"}, reply: "NOTE"}
			opus := fakellm.New(t)
			s := crossSession(t, "gpt", gpt, opus)
			promptText1(t, s, "work")
			system, msgs := s.Meta.System, append([]json.RawMessage(nil), s.messages...)
			ctx, want := setup(t, s, gpt)
			_, err := s.SetTier(ctx, "opus", true)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if name == "history cannot be copied" {
				if err := os.Remove(filepath.Join(s.Dir, "edits")); err != nil {
					t.Fatal(err)
				}
			}
			handoffUnchanged(t, s, "gpt", system, msgs)
			if opus.Requests() != 0 {
				t.Errorf("opus got %d requests", opus.Requests())
			}
			// The session still works on its own tier.
			gpt.fail = false
			promptText1(t, s, "again")
		})
	}
}

func TestHandoffWithNothingToCarry(t *testing.T) {
	gpt := &responsesFake{}
	opus := fakellm.New(t, fakellm.Step{Text: "hi"})
	s := crossSession(t, "gpt", gpt, opus)
	res, err := s.SetTier(context.Background(), "opus", false)
	if err != nil || s.Tier() != "opus" || res.Handoff != "" || len(gpt.inputs) != 0 {
		t.Fatalf("tier %s, %+v, %v", s.Tier(), res, err)
	}
	promptText1(t, s, "go")
}

// compactSnapshot saves the conversation as a compaction does, in the
// format of the tier the session is on.
func compactSnapshot(t *testing.T, s *Session) {
	t.Helper()
	if s.saveConversation(s.messages, fmt.Sprintf("-compact%d", s.Meta.Compactions+1)) == "" {
		t.Fatal("could not save the snapshot")
	}
}

// archiveHasCommand fails unless some archived snapshot holds the command as a
// command block with its output folded into it.
func archiveHasCommand(t *testing.T, s *Session, command string, snapshots int) {
	t.Helper()
	archive, err := s.CopyArchive()
	if err != nil || len(archive) != snapshots {
		t.Fatalf("archive: %d snapshots (want %d), %v", len(archive), snapshots, err)
	}
	for _, blocks := range archive {
		for _, b := range blocks {
			if b.Kind == "call" && b.Command == "$ "+command && b.Fold == "output" && strings.Contains(b.Text, "\n"+strings.TrimPrefix(command, "echo ")+"\n") {
				return
			}
		}
	}
	t.Errorf("no %q command with its output in %+v", command, archive)
}

// The copy archive reads each snapshot in the format of the tier that wrote
// it: a compaction's, and the handoff's, on either side of a switch and after
// switching back and reopening.
func TestCopyArchiveAcrossHandoffs(t *testing.T) {
	ctx := context.Background()
	t.Run("gpt first", func(t *testing.T) {
		gpt := &responsesFake{commands: []string{"echo PRESWITCH"}, reply: "NOTE"}
		opus := fakellm.New(t, fakellm.Step{Commands: []string{"echo ONOPUS"}}, fakellm.Step{Text: "ok"}, fakellm.Step{Text: "NOTE"}, fakellm.Step{Text: "NOTE"})
		s := crossSession(t, "gpt", gpt, opus)
		promptText1(t, s, "work")
		compactSnapshot(t, s)
		archiveHasCommand(t, s, "echo PRESWITCH", 1)
		if _, err := s.SetTier(ctx, "opus", true); err != nil {
			t.Fatal(err)
		}
		archiveHasCommand(t, s, "echo PRESWITCH", 2)
		promptText1(t, s, "more")
		if _, err := s.SetTier(ctx, "gpt", true); err != nil {
			t.Fatal(err)
		}
		archiveHasCommand(t, s, "echo PRESWITCH", 3)
		archiveHasCommand(t, s, "echo ONOPUS", 3)
		dir := s.Dir
		s.Close()
		again, err := LoadForWrite(s.cfg, dir)
		if err != nil {
			t.Fatal(err)
		}
		defer again.Close()
		archiveHasCommand(t, again, "echo PRESWITCH", 3)
		archiveHasCommand(t, again, "echo ONOPUS", 3)
	})
	t.Run("opus first", func(t *testing.T) {
		gpt := &responsesFake{reply: "NOTE"}
		opus := fakellm.New(t, fakellm.Step{Commands: []string{"echo PRESWITCH"}}, fakellm.Step{Text: "ok"}, fakellm.Step{Text: "NOTE"}, fakellm.Step{Text: "NOTE"})
		s := crossSession(t, "opus", gpt, opus)
		promptText1(t, s, "work")
		compactSnapshot(t, s)
		if _, err := s.SetTier(ctx, "gpt", true); err != nil {
			t.Fatal(err)
		}
		archiveHasCommand(t, s, "echo PRESWITCH", 2)
	})
	t.Run("snapshots from before the marks", func(t *testing.T) {
		gpt := &responsesFake{commands: []string{"echo PRESWITCH"}, reply: "NOTE"}
		opus := fakellm.New(t, fakellm.Step{Text: "ok"})
		s := crossSession(t, "gpt", gpt, opus)
		promptText1(t, s, "work")
		compactSnapshot(t, s)
		marks, _ := filepath.Glob(filepath.Join(s.Dir, "edits", "*.api"))
		if len(marks) != 1 {
			t.Fatalf("marks: %v", marks)
		}
		if err := os.Remove(marks[0]); err != nil {
			t.Fatal(err)
		}
		archiveHasCommand(t, s, "echo PRESWITCH", 1)
		if _, err := s.SetTier(ctx, "opus", true); err != nil {
			t.Fatal(err)
		}
		archiveHasCommand(t, s, "echo PRESWITCH", 2)
	})
}
