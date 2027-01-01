package agent

import (
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// toolList is the part of the system prompt that lists tools.
func toolList(prompt string) string {
	_, list, _ := strings.Cut(prompt, "Also on PATH in this environment:\n")
	list, _, _ = strings.Cut(list, "What these calls cost")
	return list
}

func TestToolLinesOnlyForToolsOnPath(t *testing.T) {
	bin := standIn(t)
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "redline"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "gorefactor"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	list := toolList(systemPrompt("", "t.json", "img", "studio-agent", nil, false, false, nil))
	if !strings.Contains(list, "- redline: ") {
		t.Errorf("no redline line:\n%s", list)
	}
	for _, name := range []string{"gorefactor", "tsrefactor", "gh"} {
		if strings.Contains(list, "- "+name+": ") {
			t.Errorf("%s is not on PATH but is listed:\n%s", name, list)
		}
	}
	if !strings.Contains(list, "- studio-agent edit <file>") {
		t.Errorf("no edit line:\n%s", list)
	}
}

func TestToolListStaysShort(t *testing.T) {
	bin := standIn(t)
	t.Setenv("PATH", bin)
	for _, t2 := range knownTools {
		if err := os.WriteFile(filepath.Join(bin, t2.name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	list := toolList(systemPrompt("", "t.json", "img", "studio-agent", []string{"cheap", "strong"}, true, true, nil))
	if n := len(strings.Fields(list)); n >= 175 {
		t.Errorf("the tool list is %d words, want under 175:\n%s", n, list)
	}
	for _, want := range []string{"- tsrefactor: ", "- redline: ", "studio-agent edit", "studio-agent sub", "studio-agent ask"} {
		if !strings.Contains(list, want) {
			t.Errorf("list lacks %q:\n%s", want, list)
		}
	}
}

// core is the prompt up to the tool list.
func core(prompt string) string {
	c, _, _ := strings.Cut(prompt, "\n\nAlso on PATH")
	return c
}

func TestPromptModes(t *testing.T) {
	task := systemPrompt("", "t.json", "img", "studio-agent", nil, false, false, nil)
	if explicit := systemPrompt(ModeTask, "t.json", "img", "studio-agent", nil, false, false, nil); explicit != task {
		t.Errorf("mode task differs from the default:\n%s\n---\n%s", explicit, task)
	}
	inter := systemPrompt(ModeInteractive, "t.json", "img", "studio-agent", nil, false, false, nil)
	for _, want := range []string{"You are a coding agent", "that reply ends the task"} {
		if !strings.Contains(task, want) {
			t.Errorf("task prompt lacks %q", want)
		}
		if strings.Contains(inter, want) {
			t.Errorf("interactive prompt has %q", want)
		}
	}
	for _, want := range []string{"You are an agent working with a person", "see your work and interrupt it",
		"Ask when the request is ambiguous or before something hard to undo; otherwise carry on",
		"hands the turn back to the person; it does not end anything"} {
		if !strings.Contains(inter, want) {
			t.Errorf("interactive prompt lacks %q", want)
		}
		if strings.Contains(task, want) {
			t.Errorf("task prompt has %q", want)
		}
	}
	if line := "appends one line with the turn number"; !strings.Contains(task, line) || strings.Contains(inter, line) {
		t.Error("only the task prompt should promise a line after each turn")
	}
	if !strings.Contains(inter, "Text that starts with [harness] is the framework's") {
		t.Error("the interactive prompt should say whose text the notes are")
	}
	for name, p := range map[string]string{"task": task, "interactive": inter} {
		if n := len(strings.Fields(core(p))); n < 150 || n > 250 {
			t.Errorf("%s core is %d words, want about 200", name, n)
		}
		if toolList(p) != toolList(task) {
			t.Errorf("%s tool list differs", name)
		}
	}
}

func TestSessionModeRecorded(t *testing.T) {
	cfg := guidedConfig(t, fakellm.New(t), nil, nil)
	for _, c := range []struct{ mode, want string }{{"", ModeTask}, {ModeTask, ModeTask}, {ModeInteractive, ModeInteractive}} {
		s, err := New(cfg, Options{Cwd: t.TempDir(), Mode: c.mode})
		if err != nil {
			t.Fatal(err)
		}
		if s.Meta.Mode != c.want {
			t.Errorf("mode %q recorded as %q, want %q", c.mode, s.Meta.Mode, c.want)
		}
		back, err := Load(cfg, s.Dir)
		if err != nil || back.Meta.Mode != c.want || back.Meta.System != s.Meta.System {
			t.Errorf("reloaded mode %q, err %v", back.Meta.Mode, err)
		}
		if got := strings.Contains(s.Meta.System, "You are an agent working with a person"); got != (c.want == ModeInteractive) {
			t.Errorf("mode %q: interactive text present = %v", c.want, got)
		}
	}
	if _, err := New(cfg, Options{Cwd: t.TempDir(), Mode: "chat"}); err == nil {
		t.Error("mode chat accepted")
	}
}

func TestPromptSaysHowToApproachWork(t *testing.T) {
	for _, mode := range []string{ModeTask, ModeInteractive} {
		p := systemPrompt(mode, "t.json", "img", "studio-agent", nil, false, false, nil)
		for _, want := range []string{"show it failing", "write a test for each rule it states", "check that it is right before building it", "look them up",
			"$STUDIO_AGENT_SESSION/plan.md", "run `studio-agent about`", "studio-agent job start"} {
			if !strings.Contains(p, want) {
				t.Errorf("%s prompt lacks %q", mode, want)
			}
		}
	}
}
