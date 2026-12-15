package acpserver

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// repo makes a git repository holding tracked.txt ("one\ntwo\n") and an
// ignore rule for *.log.
func repo(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "t"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %v %s", err, out)
		}
	}
	write(t, dir, ".gitignore", "*.log\n")
	write(t, dir, "tracked.txt", "one\ntwo\n")
	for _, args := range [][]string{{"add", "."}, {"commit", "-q", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runCommand has the agent run one command in dir and returns the final
// update of that tool call.
func runCommand(t *testing.T, dir, command string) *acp.SessionToolCallUpdate {
	t.Helper()
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{command}},
		fakellm.Step{Text: "done"},
	)
	conn, rec := connect(t, f)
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
	for _, u := range rec.updates {
		if u.ToolCallUpdate != nil {
			return u.ToolCallUpdate
		}
	}
	t.Fatal("no tool call update")
	return nil
}

// diffsOf returns the diff blocks and the text blocks after the first.
func diffsOf(u *acp.SessionToolCallUpdate) (diffs []*acp.ToolCallContentDiff, texts []string) {
	content, _ := u.Content.Value()
	for i, c := range content {
		switch {
		case c.Diff != nil:
			diffs = append(diffs, c.Diff)
		case c.Content != nil && i > 0 && c.Content.Content.Text != nil:
			texts = append(texts, c.Content.Content.Text.Text)
		}
	}
	return
}

func TestDiffOfEditedTrackedFile(t *testing.T) {
	dir := repo(t)
	d, _ := diffsOf(runCommand(t, dir, "printf 'one\\nthree\\n' > tracked.txt"))
	if len(d) != 1 {
		t.Fatalf("diff blocks = %d, want 1", len(d))
	}
	if d[0].Path != filepath.Join(dir, "tracked.txt") || d[0].NewText != "one\nthree\n" ||
		d[0].OldText == nil || *d[0].OldText != "one\ntwo\n" {
		t.Errorf("diff = %+v", d[0])
	}
}

func TestDiffOfEditToAFileAlreadyChanged(t *testing.T) {
	dir := repo(t)
	write(t, dir, "tracked.txt", "one\nTWO\n") // an earlier command's change
	d, _ := diffsOf(runCommand(t, dir, "echo three >> tracked.txt"))
	if len(d) != 1 || *d[0].OldText != "one\nTWO\n" || d[0].NewText != "one\nTWO\nthree\n" {
		t.Errorf("diff = %+v", d)
	}
}

func TestDiffOfNewFile(t *testing.T) {
	dir := repo(t)
	d, _ := diffsOf(runCommand(t, dir, "echo hello > new.txt"))
	if len(d) != 1 || d[0].Path != filepath.Join(dir, "new.txt") || d[0].NewText != "hello\n" ||
		(d[0].OldText != nil && *d[0].OldText != "") {
		t.Errorf("diff = %+v", d)
	}
}

func TestDiffOfDeletedFile(t *testing.T) {
	dir := repo(t)
	d, _ := diffsOf(runCommand(t, dir, "rm tracked.txt"))
	if len(d) != 1 || d[0].NewText != "" || d[0].OldText == nil || *d[0].OldText != "one\ntwo\n" {
		t.Errorf("diff = %+v", d)
	}
}

func TestNoDiffForIgnoredFileOrNoChange(t *testing.T) {
	dir := repo(t)
	for _, command := range []string{"echo x > debug.log", "cat tracked.txt"} {
		if d, texts := diffsOf(runCommand(t, dir, command)); len(d) != 0 || len(texts) != 0 {
			t.Errorf("%q: diffs %v texts %v", command, d, texts)
		}
	}
}

func TestBinaryFileIsListedNotShown(t *testing.T) {
	dir := repo(t)
	d, texts := diffsOf(runCommand(t, dir, `printf 'a\0b' > blob.bin`))
	if len(d) != 0 || len(texts) != 1 || !strings.Contains(texts[0], "blob.bin") || !strings.Contains(texts[0], "Binary") {
		t.Errorf("diffs %v texts %v", d, texts)
	}
}

func TestDiffFileLimit(t *testing.T) {
	dir := repo(t)
	d, texts := diffsOf(runCommand(t, dir, "for i in $(seq 1 25); do echo x > f$i.txt; done"))
	if len(d) != maxDiffFiles {
		t.Errorf("diff blocks = %d, want %d", len(d), maxDiffFiles)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "left out") || !strings.Contains(texts[0], "f9.txt") {
		t.Errorf("texts = %v", texts)
	}
}

func TestDiffSizeLimit(t *testing.T) {
	dir := repo(t)
	// Two files of 120 kB: the first fits, the second takes it past 200 kB.
	d, texts := diffsOf(runCommand(t, dir, "head -c 120000 /dev/zero | tr '\\0' a > a.txt; head -c 120000 /dev/zero | tr '\\0' b > b.txt"))
	if len(d) != 1 || len(texts) != 1 || !strings.Contains(texts[0], "b.txt") {
		t.Errorf("diffs %d texts %v", len(d), texts)
	}
}

func TestNoDiffOutsideARepository(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	u := runCommand(t, dir, "echo hi > a.txt")
	if content, _ := u.Content.Value(); len(content) != 1 {
		t.Errorf("content = %+v", content)
	}
}

func TestNoDiffWhenSwitchedOff(t *testing.T) {
	dir := repo(t)
	t.Setenv(noDiffEnv, "1")
	u := runCommand(t, dir, "echo hi > a.txt")
	if content, _ := u.Content.Value(); len(content) != 1 {
		t.Errorf("content = %+v", content)
	}
}

func TestNoDiffForModeOnlyChange(t *testing.T) {
	dir := repo(t)
	d, texts := diffsOf(runCommand(t, dir, "chmod +x tracked.txt"))
	if len(d) != 0 || len(texts) != 0 {
		t.Errorf("diffs = %+v, texts = %v", d, texts)
	}
}

func TestDiffOfEditThenCommit(t *testing.T) {
	dir := repo(t)
	d, _ := diffsOf(runCommand(t, dir, "printf 'one\\nthree\\n' > tracked.txt && git commit -qam edit"))
	if len(d) != 1 || d[0].NewText != "one\nthree\n" || d[0].OldText == nil || *d[0].OldText != "one\ntwo\n" {
		t.Errorf("diff = %+v", d)
	}
}

func TestDiffAfterStagedFileWithSpaceInName(t *testing.T) {
	dir := repo(t)
	d, _ := diffsOf(runCommand(t, dir, "echo hi > 'a b.txt' && git add 'a b.txt' && printf 'one\\nthree\\n' > tracked.txt"))
	if len(d) != 2 || d[0].Path != filepath.Join(dir, "a b.txt") || d[0].NewText != "hi\n" ||
		d[1].Path != filepath.Join(dir, "tracked.txt") || d[1].NewText != "one\nthree\n" {
		t.Errorf("diff = %+v", d)
	}
}
