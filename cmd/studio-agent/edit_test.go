package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// runEdit writes content to a file, runs edit on it with stdin and the extra
// arguments, and returns the exit code, the output and the file afterwards.
func runEdit(t *testing.T, content, stdin string, args ...string) (code int, stdout, stderr, after string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code = cmdEdit(append([]string{path}, args...), strings.NewReader(stdin), &out, &errOut)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errOut.String(), string(b)
}

func TestEditOneMatch(t *testing.T) {
	code, out, errOut, after := runEdit(t, "a\nb\nc\nd\n", "b\nc\n=======\nB\nC\nC2\n")
	if code != 0 || after != "a\nB\nC\nC2\nd\n" {
		t.Fatalf("code %d, file %q, stderr %s", code, after, errOut)
	}
	if !strings.Contains(out, "f.txt: line 2, 2 lines removed, 3 added") || strings.Count(out, "\n") != 1 {
		t.Errorf("output: %q", out)
	}
}

func TestEditMatchesBytesNotLines(t *testing.T) {
	// The old text may start mid-line; no trimming happens.
	code, _, errOut, after := runEdit(t, "x := old()\n", "old()\n=======\nnew()\n")
	if code != 0 || after != "x := new()\n" {
		t.Fatalf("code %d, file %q, stderr %s", code, after, errOut)
	}
}

func TestEditNoMatch(t *testing.T) {
	content := "func f() {\n\treturn 1\n}\n"
	code, out, errOut, after := runEdit(t, content, "    return 1\n}\n=======\n\treturn 2\n}\n")
	if code != 2 || after != content || out != "" {
		t.Fatalf("code %d, file %q, stdout %q", code, after, out)
	}
	if !strings.Contains(errOut, "does not occur") || !strings.Contains(errOut, "is 2:\n\treturn 1") {
		t.Errorf("stderr lacks the nearest line: %s", errOut)
	}
}

func TestEditTwoMatches(t *testing.T) {
	content := "x\ny\nx\n"
	code, _, errOut, after := runEdit(t, content, "x\n=======\nz\n")
	if code != 3 || after != content {
		t.Fatalf("code %d, file %q", code, after)
	}
	if !strings.Contains(errOut, "2 times") || !strings.Contains(errOut, "lines 1, 3") {
		t.Errorf("stderr: %s", errOut)
	}

	code, out, errOut, after := runEdit(t, content, "x\n=======\nz\n", "-all")
	if code != 0 || after != "z\ny\nz\n" {
		t.Fatalf("-all: code %d, file %q, stderr %s", code, after, errOut)
	}
	if !strings.Contains(out, "line 1, 2 lines removed, 2 added (2 replacements)") {
		t.Errorf("-all output: %q", out)
	}
	// -all still needs one match.
	if code, _, _, _ := runEdit(t, content, "w\n=======\nz\n", "-all"); code != 2 {
		t.Errorf("-all with no match: code %d", code)
	}
}

func TestEditEmptyReplacementDeletes(t *testing.T) {
	code, out, errOut, after := runEdit(t, "a\nb\nc\n", "b\n=======\n")
	if code != 0 || after != "a\nc\n" {
		t.Fatalf("code %d, file %q, stderr %s", code, after, errOut)
	}
	if !strings.Contains(out, "line 2, 1 lines removed, 0 added") {
		t.Errorf("output: %q", out)
	}
}

func TestEditKeepsMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755); err != nil { // past the umask
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := cmdEdit([]string{path}, strings.NewReader("echo hi\n=======\necho bye\n"), &out, &errOut); code != 0 {
		t.Fatalf("code %d: %s", code, errOut.String())
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", fi.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}

func TestEditSeparatorErrors(t *testing.T) {
	content := "a\n"
	for name, stdin := range map[string]string{
		"missing": "a\nb\n",
		"doubled": "a\n=======\nb\n=======\nc\n",
		"no old":  "=======\nb\n",
	} {
		code, _, errOut, after := runEdit(t, content, stdin)
		if code != 1 || after != content {
			t.Errorf("%s: code %d, file %q", name, code, after)
		}
		if !strings.Contains(errOut, "separator") {
			t.Errorf("%s: stderr does not name the separator: %s", name, errOut)
		}
	}
}

func TestEditOtherSeparator(t *testing.T) {
	// With -sep, a ======= line is plain text in either part.
	code, _, errOut, after := runEdit(t, "<<<<<<<\n=======\n>>>>>>>\n", "=======\n@@\nmerged\n", "-sep", "@@")
	if code != 0 || after != "<<<<<<<\nmerged\n>>>>>>>\n" {
		t.Fatalf("code %d, file %q, stderr %s", code, after, errOut)
	}
}

func TestEditNeedsRegularFile(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := cmdEdit([]string{t.TempDir()}, strings.NewReader("a\n=======\nb\n"), &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "not a regular file") {
		t.Errorf("a directory: code %d, %s", code, errOut.String())
	}
	errOut.Reset()
	if code := cmdEdit([]string{filepath.Join(t.TempDir(), "absent")}, strings.NewReader("a\n=======\nb\n"), &out, &errOut); code != 1 {
		t.Errorf("a missing file: code %d, %s", code, errOut.String())
	}
}

func TestEditThroughTheLoop(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"studio-agent edit main.go <<'EOF'\n\treturn 1\n=======\n\treturn 2\nEOF"}},
		fakellm.Step{Text: "Edited."},
	)
	onPath(t)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}}}
	cwd := t.TempDir()
	path := filepath.Join(cwd, "main.go")
	if err := os.WriteFile(path, []byte("func f() int {\n\treturn 1\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := agent.New(cfg, agent.Options{Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Prompt(context.Background(), "change it", nil, agent.Events{})
	if err != nil || res.Text != "Edited." {
		t.Fatalf("result %+v, err %v", res, err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != "func f() int {\n\treturn 2\n}\n" {
		t.Errorf("file: %q", b)
	}
	if out := f.Messages(1); !strings.Contains(out[len(out)-1], "main.go: line 2, 1 lines removed, 1 added") {
		t.Errorf("the model saw: %s", out[len(out)-1])
	}
}
