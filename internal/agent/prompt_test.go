package agent

import (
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
	if err := os.WriteFile(filepath.Join(bin, "gorefactor"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	list := toolList(systemPrompt("t.json", "img", "studio-agent", nil, false))
	if !strings.Contains(list, "\n- gorefactor: Go refactoring with type information: `move`") && !strings.HasPrefix(list, "- gorefactor: Go refactoring with type information: `move`") {
		t.Errorf("no gorefactor line:\n%s", list)
	}
	for _, name := range []string{"tsrefactor", "redline", "gh"} {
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
	list := toolList(systemPrompt("t.json", "img", "studio-agent", []string{"cheap", "strong"}, true))
	if n := len(strings.Fields(list)); n >= 120 {
		t.Errorf("the tool list is %d words, want under 120:\n%s", n, list)
	}
	for _, want := range []string{"- gorefactor: ", "- tsrefactor: ", "- redline: ", "studio-agent edit", "studio-agent sub", "studio-agent ask"} {
		if !strings.Contains(list, want) {
			t.Errorf("list lacks %q:\n%s", want, list)
		}
	}
}
