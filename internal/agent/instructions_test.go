package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// instructionRepo makes a repository with a person's config dir, and returns
// the repository root, the working directory two levels down, and the config
// directory.
func instructionRepo(t *testing.T) (root, cwd, conf string) {
	t.Helper()
	root = t.TempDir()
	conf = t.TempDir()
	t.Setenv("STUDIO_AGENT_CONFIG", filepath.Join(conf, "config.json"))
	t.Setenv(NoInstructionsEnv, "") // registers the restore
	os.Unsetenv(NoInstructionsEnv)
	put(t, filepath.Join(root, ".git", "HEAD"), "")
	cwd = filepath.Join(root, "a", "b")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, cwd, conf
}

func TestInstructionOrderAndFallback(t *testing.T) {
	root, cwd, conf := instructionRepo(t)
	put(t, filepath.Join(conf, "AGENTS.md"), "MINE")
	put(t, filepath.Join(root, "AGENTS.md"), "ROOT")
	put(t, filepath.Join(root, "CLAUDE.md"), "ROOT-CLAUDE")
	put(t, filepath.Join(root, "a", "CLAUDE.md"), "A-CLAUDE")
	put(t, filepath.Join(cwd, "AGENTS.md"), "B")
	put(t, filepath.Join(filepath.Dir(root), "AGENTS.md"), "OUTSIDE")

	text, files := instructionFiles(cwd)
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	want := []string{
		filepath.Join(conf, "AGENTS.md"), filepath.Join(root, "AGENTS.md"),
		filepath.Join(root, "a", "CLAUDE.md"), filepath.Join(cwd, "AGENTS.md"),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("files = %v, want %v", got, want)
	}
	last := -1
	for _, s := range []string{"MINE", "ROOT", "A-CLAUDE", "B"} {
		i := strings.Index(text, s)
		if i <= last {
			t.Fatalf("%q out of order in:\n%s", s, text)
		}
		last = i
	}
	if strings.Contains(text, "ROOT-CLAUDE") || strings.Contains(text, "OUTSIDE") {
		t.Errorf("read a file it should not have:\n%s", text)
	}
	if !strings.Contains(text, "Instructions from "+filepath.Join(cwd, "AGENTS.md")+":") {
		t.Errorf("no path line:\n%s", text)
	}
	if files[0].Bytes != 4 {
		t.Errorf("size = %d, want 4", files[0].Bytes)
	}
}

func TestInstructionsSkipSymlinksAndNonRegular(t *testing.T) {
	root, cwd, conf := instructionRepo(t)
	secret := filepath.Join(t.TempDir(), "id_rsa")
	put(t, secret, "SECRET")
	if err := os.Symlink(secret, filepath.Join(root, "AGENTS.md")); err != nil {
		t.Skip("no symlinks:", err)
	}
	// A directory named AGENTS.md is not a regular file either.
	if err := os.MkdirAll(filepath.Join(conf, "AGENTS.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "CLAUDE.md"), "ROOT-CLAUDE")
	text, files := instructionFiles(cwd)
	if strings.Contains(text, "SECRET") {
		t.Fatalf("symlink target leaked:\n%s", text)
	}
	if len(files) != 1 || !strings.Contains(text, "ROOT-CLAUDE") {
		t.Fatalf("files = %v, text:\n%s", files, text)
	}
}

func TestInstructionsOutsideRepoUseCwdOnly(t *testing.T) {
	_, _, _ = instructionRepo(t)
	top := t.TempDir()
	// Whatever repository or instruction file lies above the temporary
	// directory is not part of the test.
	t.Cleanup(func(old string) func() { return func() { instructionCeiling = old } }(instructionCeiling))
	instructionCeiling = top
	put(t, filepath.Join(top, "AGENTS.md"), "PARENT")
	dir := filepath.Join(top, "sub")
	put(t, filepath.Join(dir, "CLAUDE.md"), "HERE")
	text, files := instructionFiles(dir)
	if len(files) != 1 || strings.Contains(text, "PARENT") {
		t.Fatalf("files = %v, text:\n%s", files, text)
	}
}

func TestInstructionCap(t *testing.T) {
	root, cwd, conf := instructionRepo(t)
	big := strings.Repeat("\x01", 31000)
	put(t, filepath.Join(conf, "AGENTS.md"), "MINE")
	put(t, filepath.Join(root, "AGENTS.md"), big)
	put(t, filepath.Join(cwd, "AGENTS.md"), big[:10000])
	text, files := instructionFiles(cwd)
	if !files[0].Omitted || !files[1].Omitted || files[2].Omitted {
		t.Fatalf("files = %+v", files)
	}
	if strings.Contains(text, "MINE") || strings.Count(text, "\x01") != 10000 {
		t.Errorf("wrong files kept:\n%.300s", text)
	}
	if !strings.Contains(text, "not included") || !strings.Contains(text, filepath.Join(root, "AGENTS.md")+", ") && !strings.Contains(text, filepath.Join(conf, "AGENTS.md")) {
		t.Errorf("no line listing the omitted files:\n%.300s", text)
	}
	if strings.Contains(text[strings.Index(text, "not included"):], "\x01\x01\x01") {
		t.Errorf("omitted text leaked")
	}
}

func TestInstructionNearestOverCapIsTruncated(t *testing.T) {
	root, cwd, _ := instructionRepo(t)
	put(t, filepath.Join(root, "AGENTS.md"), "ROOT")
	put(t, filepath.Join(cwd, "AGENTS.md"), strings.Repeat("\x01", 50000))
	text, files := instructionFiles(cwd)
	if files[1].Omitted || files[1].Bytes != 50000 || !files[0].Omitted {
		t.Fatalf("files = %+v", files)
	}
	if n := strings.Count(text, "\x01"); n < maxInstructionBytes-100 || n > maxInstructionBytes {
		t.Errorf("kept %d bytes of the nearest file, cap %d", n, maxInstructionBytes)
	}
	if !strings.Contains(text, "Truncated") {
		t.Errorf("no truncation note")
	}
}

func TestInstructionsOff(t *testing.T) {
	_, cwd, conf := instructionRepo(t)
	put(t, filepath.Join(conf, "AGENTS.md"), "MINE")
	put(t, filepath.Join(cwd, "AGENTS.md"), "B")
	t.Setenv(NoInstructionsEnv, "")
	if text, files := instructionFiles(cwd); text != "" || files != nil {
		t.Fatalf("read files with the switch set: %q %v", text, files)
	}
}

func TestSessionRecordsInstructions(t *testing.T) {
	_, cwd, _ := instructionRepo(t)
	put(t, filepath.Join(cwd, "AGENTS.md"), "BE KIND")
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	cfg := &config.Config{Main: "strong", Instructions: "DRIVER", Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: "http://x", KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	s, err := New(cfg, Options{Cwd: cwd, Instructions: "APPENDED"})
	if err != nil {
		t.Fatal(err)
	}
	sys := s.Meta.System
	a, b, c := strings.Index(sys, "BE KIND"), strings.Index(sys, "DRIVER"), strings.Index(sys, "APPENDED")
	if a < 0 || a > b || b > c {
		t.Fatalf("order wrong (%d %d %d):\n%s", a, b, c, sys)
	}
	if strings.Index(sys, "Also on PATH") > a {
		t.Errorf("instructions come before the tool lines")
	}
	if len(s.Meta.Instructions) != 1 || s.Meta.Instructions[0].Bytes != 7 {
		t.Errorf("meta = %+v", s.Meta.Instructions)
	}
	evs, err := ReadEvents(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		found = found || e.Type == "instructions"
	}
	if !found {
		t.Errorf("no instructions event: %+v", evs)
	}
}
