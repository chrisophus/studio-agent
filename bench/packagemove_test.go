package main

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// setupPackageMove builds the package-move task's repository and returns
// the task directory, the work and hidden directories and the check's
// environment.
func setupPackageMove(t *testing.T) (task, work, hidden string, env []string) {
	t.Helper()
	task, err := filepath.Abs(filepath.Join("tasks", "package-move"))
	if err != nil {
		t.Fatal(err)
	}
	work, hidden = t.TempDir(), t.TempDir()
	env = append(baseEnv(), "BENCH_HIDDEN="+hidden)
	if b, err := script(context.Background(), task, "setup.sh", work, env, work, hidden); err != nil {
		t.Fatalf("setup: %v\n%s", err, b)
	}
	return task, work, hidden, env
}

// Two setups give the same repository, commit and hidden files, and the
// repository is the size the task says: one package of about 120 files and
// 30k lines in which the 45 types are used at about 3,000 places.
func TestPackageMoveSetupIsDeterministic(t *testing.T) {
	t.Parallel()
	_, work1, hidden1, _ := setupPackageMove(t)
	_, work2, hidden2, _ := setupPackageMove(t)
	for _, pair := range [][2]string{{work1, work2}, {hidden1, hidden2}} {
		a, b := digest(t, pair[0]), digest(t, pair[1])
		if len(a) == 0 || len(a) != len(b) {
			t.Fatalf("%d files, then %d", len(a), len(b))
		}
		for f, h := range a {
			if b[f] != h {
				t.Errorf("%s differs between two setups", f)
			}
		}
	}
	if h1, h2 := gitHead(t, work1), gitHead(t, work2); h1 != h2 {
		t.Errorf("commits %s and %s", h1, h2)
	}

	listed, err := os.ReadFile(filepath.Join(hidden1, "types.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	records, configs := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(string(listed)), "\n") {
		dir, name, _ := strings.Cut(line, " ")
		names = append(names, name)
		if dir == "model" {
			records++
		} else {
			configs++
		}
	}
	if records != 25 || configs != 20 {
		t.Errorf("%d record types and %d configuration types, want 25 and 20", records, configs)
	}
	prompt, err := os.ReadFile(filepath.Join("tasks", "package-move", "task.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if !strings.Contains(string(prompt), "`"+n+"`") {
			t.Errorf("task.md does not name %s", n)
		}
	}

	use := regexp.MustCompile(`\b(?:New|Default)?(?:` + strings.Join(names, "|") + `)\b`)
	files, lines, uses, unexported := 0, 0, 0, 0
	unexp := regexp.MustCompile(`\.(?:seq|note|ratio|label|key|bump|limit|tune)\b`)
	for f := range digest(t, work1) {
		if !strings.HasSuffix(f, ".go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(work1, f))
		if err != nil {
			t.Fatal(err)
		}
		files++
		lines += strings.Count(string(b), "\n")
		uses += len(use.FindAll(b, -1))
		unexported += len(unexp.FindAll(b, -1))
	}
	if files < 110 || files > 130 {
		t.Errorf("%d Go files, want about 120", files)
	}
	if lines < 27000 || lines > 33000 {
		t.Errorf("%d lines, want about 30,000", lines)
	}
	if uses < 2700 || uses > 3600 {
		t.Errorf("%d uses of the types, want about 3,000", uses)
	}
	if unexported < 500 {
		t.Errorf("%d uses of unexported fields and methods across files, want many", unexported)
	}
	if got, _ := filepath.Glob(filepath.Join(work1, "core", "*.go")); len(got) != files-1 {
		t.Errorf("%d files in core of %d: all but the command's should be there", len(got), files)
	}
}

// Each wrong move fails the check, for its own reason.
func TestPackageMoveRejectsWrongMoves(t *testing.T) {
	solve, err := filepath.Abs("testdata/solve")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		leave string            // types the move leaves behind
		files map[string]string // files written after the move
		want  string            // in the check's output
	}{
		{name: "a type left behind", leave: "Vendor", want: "Vendor is not declared in model"},
		{name: "a configuration type left behind", leave: "Retry", want: "Retry is not declared in config"},
		{name: "a type alias left in the old package", files: map[string]string{
			"core/alias.go": "package core\n\nimport \"example.com/books/model\"\n\ntype Budget = model.Budget\n",
		}, want: "Budget is still declared as an alias in core/alias.go"},
		{name: "a copy left in the old package", files: map[string]string{
			"core/copy.go": "package core\n\ntype Quote struct{ ID int }\n",
		}, want: "Quote is still declared in core/copy.go"},
		{name: "model imports the old package", files: map[string]string{
			"model/bridge.go": "package model\n\nimport \"example.com/books/core\"\n\nvar _ = core.NewBook\n",
		}, want: "model/bridge.go imports the original package"},
		{name: "an original test dropped", files: map[string]string{
			"core/rec_order_test.go": "package core\n",
		}, want: "the original test TestNewOrder did not run and pass"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			task, work, _, env := setupPackageMove(t)
			ctx := context.Background()
			if c.leave != "" {
				env = append(env, "PKGMOVE_LEAVE="+c.leave)
			}
			if b, err := script(ctx, solve, "package-move.sh", work, env); err != nil {
				t.Fatalf("solve: %v\n%s", err, b)
			}
			for f, src := range c.files {
				if err := os.WriteFile(filepath.Join(work, filepath.FromSlash(f)), []byte(src), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			b, err := script(ctx, task, "check.sh", work, env)
			if err == nil {
				t.Fatalf("the check passes:\n%s", b)
			}
			if !strings.Contains(string(b), c.want) {
				t.Errorf("the check's output has no %q:\n%s", c.want, lastLines(string(b), 30))
			}
		})
	}
}
