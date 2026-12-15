package acpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func writeSkill(t *testing.T, home, folder, front string) string {
	t.Helper()
	p := filepath.Join(home, ".claude", "skills", folder, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("---\n"+front+"\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func commandsOf(rec *recorder) []acp.AvailableCommand {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var out []acp.AvailableCommand
	for _, u := range rec.updates {
		if u.AvailableCommandsUpdate != nil {
			out = u.AvailableCommandsUpdate.AvailableCommands
		}
	}
	return out
}

func TestSkillsAreSentAsCommandsAndExpanded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	alpha := writeSkill(t, home, "a", "name: alpha\ndescription: Does alpha")
	manual := writeSkill(t, home, "m", "name: manual\ndescription: Only by name\ndisable-model-invocation: true")
	f := fakellm.New(t, fakellm.Step{Text: "1"}, fakellm.Step{Text: "2"}, fakellm.Step{Text: "3"})
	conn, rec := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	var cmds []acp.AvailableCommand
	for i := 0; i < 500 && cmds == nil; i++ {
		if cmds = commandsOf(rec); cmds == nil {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if len(cmds) != 2 || cmds[0].Name != "alpha" || cmds[0].Description != "Does alpha" || cmds[1].Name != "manual" ||
		cmds[1].Input == nil || cmds[1].Input.Unstructured == nil || cmds[1].Input.Unstructured.Hint != "what to do with it" {
		t.Fatalf("commands = %+v", cmds)
	}
	for i, c := range []struct{ in, want string }{
		{"/alpha fix the bug", "Follow the skill alpha: read " + alpha + " first. fix the bug"},
		{"/manual", "Follow the skill manual: read " + manual + " first."},
		{"/nosuch thing", "/nosuch thing"},
	} {
		if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(c.in)}}); err != nil {
			t.Fatal(err)
		}
		msgs := f.Messages(i)
		if got := msgs[len(msgs)-1]; !strings.Contains(got, c.want) || (i == 2 && strings.Contains(got, "Follow the skill")) {
			t.Errorf("prompt %q sent as %q, want %q", c.in, got, c.want)
		}
	}
}

func TestExpandSkill(t *testing.T) {
	sk := []agent.Skill{{Name: "a", Path: "/p/SKILL.md"}}
	for in, want := range map[string]string{
		"/a":       "Follow the skill a: read /p/SKILL.md first.",
		"/a\nmore": "Follow the skill a: read /p/SKILL.md first. more",
		"/ab":      "/ab",
		"a /a":     "a /a",
	} {
		if got := expandSkill(in, sk); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

// The update comes after the session's own response, and again with the first
// prompt, so a client that missed it still gets it.
func TestCommandsComeAfterTheResponseAndWithTheFirstPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeSkill(t, home, "a", "name: alpha\ndescription: Does alpha")
	f := fakellm.New(t, fakellm.Step{Text: "1"}, fakellm.Step{Text: "2"})
	conn, rec := connect(t, f)
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		n := 0
		for _, u := range rec.updates {
			if u.AvailableCommandsUpdate != nil {
				n++
			}
		}
		return n
	}
	for i := 0; i < 500 && count() == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if count() != 1 {
		t.Fatalf("updates after new session = %d, want 1", count())
	}
	for i := 0; i < 2; i++ {
		if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("hi")}}); err != nil {
			t.Fatal(err)
		}
	}
	if count() != 2 {
		t.Errorf("updates after two prompts = %d, want 2 (one more, with the first prompt)", count())
	}
}
