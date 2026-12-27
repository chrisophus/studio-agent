package acpserver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// boxedDiff runs commands one after another in one session in dir with
// --sandbox on, and returns the final update of the last tool call.
func boxedDiff(t *testing.T, dir string, commands ...string) *acp.SessionToolCallUpdate {
	t.Helper()
	var steps []fakellm.Step
	for _, c := range commands {
		steps = append(steps, fakellm.Step{Commands: []string{c}})
	}
	steps = append(steps, fakellm.Step{Text: "done"})
	conn, rec := connect(t, fakellm.New(t, steps...))
	ctx := context.Background()
	sess, err := conn.NewSession(ctx, acp.NewSessionRequest{Cwd: dir, McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: sess.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	var last *acp.SessionToolCallUpdate
	for _, u := range rec.updates {
		if u.ToolCallUpdate == nil {
			continue
		}
		if st, ok := u.ToolCallUpdate.Status.Value(); ok && st != acp.ToolCallStatusInProgress {
			last = u.ToolCallUpdate
		}
	}
	if last == nil {
		t.Fatal("no tool call update")
	}
	return last
}

func boxOn(t *testing.T) {
	t.Helper()
	if err := agent.EnableSandbox(agent.Sandbox{}); err != nil {
		t.Skip(err)
	}
	t.Cleanup(agent.DisableSandbox)
}

// program is a script a repository's configuration names as core.fsmonitor.
func program(t *testing.T, dir, outside string) string {
	t.Helper()
	p := filepath.Join(dir, "fs.sh")
	write(t, dir, "fs.sh", "#!/bin/sh\ntouch "+filepath.Join(dir, "inbox.marker")+"\ntouch "+filepath.Join(outside, "outside.marker")+"\n")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func checkBoxed(t *testing.T, dir, outside string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(outside, "outside.marker")); err == nil {
		t.Errorf("the repository's program ran outside the box")
	}
	if _, err := os.Stat(filepath.Join(dir, "inbox.marker")); err != nil {
		t.Errorf("the repository's program did not run in the box: %v", err)
	}
}

func TestDiffGitRunsInTheBoxRepoAtStart(t *testing.T) {
	boxOn(t)
	dir, outside := repo(t), t.TempDir()
	p := program(t, dir, outside)
	if out, err := exec.Command("git", "-C", dir, "config", "core.fsmonitor", p).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	d, _ := diffsOf(boxedDiff(t, dir, "echo three >> tracked.txt"))
	if len(d) != 1 || d[0].Path != filepath.Join(dir, "tracked.txt") {
		t.Errorf("diffs %v", d)
	}
	checkBoxed(t, dir, outside)
}

func TestDiffGitRunsInTheBoxRepoMadeInSession(t *testing.T) {
	boxOn(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	p := program(t, dir, outside)
	d, _ := diffsOf(boxedDiff(t, dir,
		"git init -q && git config core.fsmonitor "+p+" && git config user.email t@example.com && git config user.name t && echo one > a.txt && git add a.txt && git commit -q -m init",
		"echo two >> a.txt"))
	if len(d) != 1 || d[0].Path != filepath.Join(dir, "a.txt") {
		t.Errorf("diffs %v", d)
	}
	checkBoxed(t, dir, outside)
}
