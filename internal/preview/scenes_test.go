package main

import (
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// Each scene runs its commands in order and ends with a reply that has none: the
// step after n command results is the one whose commands the results answer.
func TestScenesEndInText(t *testing.T) {
	for name, scene := range map[string][]fakellm.Step{"long": longScene, "pending": pendingScene, "error": errorScene, "default": defaultScene} {
		results := 0
		for i, st := range scene {
			if got := pick(scene, results); got.Text != st.Text {
				t.Errorf("%s: after %d results got %q, want step %d", name, results, got.Text, i)
			}
			results += len(st.Commands)
			if i == len(scene)-1 && len(st.Commands) != 0 {
				t.Errorf("%s: the last step runs commands", name)
			}
		}
		if got := pick(scene, results+5); len(got.Commands) != 0 {
			t.Errorf("%s: results past the end must get text, got commands %v", name, got.Commands)
		}
	}
}

func TestReplyByPrompt(t *testing.T) {
	cases := []struct {
		prompt, text string
		status       int
	}{
		{promptLong, "read", 0},
		{promptPending, "old exports", 0},
		{promptError, "strict check", 0},
		{"anything else", "scripted reply", 0},
		{"please show an API ERROR", "", 400},
		{"is it Overloaded?", "", 529},
	}
	for _, c := range cases {
		st := reply(fakellm.Request{N: 1, Prompt: c.prompt})
		if st.Status != c.status || !strings.Contains(st.Text, c.text) {
			t.Errorf("%q: status %d text %q, want status %d containing %q", c.prompt, st.Status, st.Text, c.status, c.text)
		}
	}
}

// Every command a scene runs is read-only, a write inside the toy project, or the one
// removal the question is about: nothing reaches outside the project.
func TestSceneCommandsStayInTheToyProject(t *testing.T) {
	for _, scene := range [][]fakellm.Step{longScene, pendingScene, errorScene, defaultScene} {
		for _, st := range scene {
			for _, c := range st.Commands {
				for _, bad := range []string{"/", "..", "~", "sudo", "curl", "wget", "$HOME"} {
					if strings.Contains(c, bad) {
						t.Errorf("command %q contains %q", c, bad)
					}
				}
			}
		}
	}
}
