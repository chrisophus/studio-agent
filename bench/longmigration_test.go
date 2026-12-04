package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// setupLongMigration builds the long-migration task's repository and
// returns the work and hidden directories with the check's environment.
func setupLongMigration(t *testing.T) (task, work, hidden string, env []string) {
	t.Helper()
	task, err := filepath.Abs(filepath.Join("tasks", "long-migration"))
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

// digest maps each file under dir, outside .git, to a hash of its contents
// and mode.
func digest(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if err == nil && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		files[rel] = fmt.Sprintf("%x %v", sha256.Sum256(b), info.Mode())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func gitHead(t *testing.T, dir string) string {
	t.Helper()
	b, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse: %v\n%s", err, b)
	}
	return strings.TrimSpace(string(b))
}

// Two setups give the same repository, commit and hidden files, and the
// repository is the size the task says.
func TestLongMigrationSetupIsDeterministic(t *testing.T) {
	t.Parallel()
	_, work1, hidden1, _ := setupLongMigration(t)
	_, work2, hidden2, _ := setupLongMigration(t)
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
	pkgs, _ := filepath.Glob(filepath.Join(work1, "stages", "*"))
	if len(pkgs) != 40 {
		t.Errorf("%d stage packages, want 40", len(pkgs))
	}
	calls := 0
	for f := range digest(t, work1) {
		if strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, "_test.go") {
			b, err := os.ReadFile(filepath.Join(work1, f))
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{"logx.Debugf(", "logx.Infof(", "logx.Warnf(", "logx.Errorf(",
				"trace(", "note(", "warn(", "debug(", "report("} {
				calls += strings.Count(string(b), s)
			}
		}
	}
	if calls < 280 || calls > 320 {
		t.Errorf("%d logx call sites, want about 300", calls)
	}
	checkChangeRequests(t, work1, hidden1, pkgs)
}

// changeKinds tell the kind of a change request by its title.
var changeKinds = map[string]*regexp.Regexp{}

func init() {
	for kind, re := range map[string]string{
		"round": `discounts in multiples of \d+ cents`, "field": `summaries carry \w+`,
		"wrap": `callers must tell `, "rename": `option \w+ is now \w+`, "default": `\w+ defaults to \d+`,
		"range": `\w+ must be between \d+ and \d+`, "empty": `an average of nothing`,
		"bucket": `the histogram starts at \d+`, "top": `Top breaks ties by `, "flag": `flag \w+ records in bulk`,
		"format": `prices in \S+, thousands grouped`, "suffix": `quantities in `, "fee": `a minimum fee of \d+ cents`,
		"tags": `count tags as the report reads them`,
	} {
		changeKinds[kind] = regexp.MustCompile(`^# \w+: ` + re)
	}
}

// Each stage package has its own change request, of one of at least 12
// kinds, no two alike, and a hidden test of it; and each package is 300 to
// 500 lines.
func checkChangeRequests(t *testing.T, work, hidden string, pkgs []string) {
	t.Helper()
	kinds := map[string]int{}
	bodies := map[string]string{}
	for _, dir := range pkgs {
		pkg := filepath.Base(dir)
		b, err := os.ReadFile(filepath.Join(dir, "CHANGE.md"))
		if err != nil {
			t.Error(err)
			continue
		}
		var kind []string
		for k, re := range changeKinds {
			if re.Match(b) {
				kind = append(kind, k)
			}
		}
		if len(kind) != 1 {
			t.Errorf("%s: the change request is of kinds %v:\n%s", pkg, kind, b)
		} else {
			kinds[kind[0]]++
		}
		body := strings.ReplaceAll(string(b), pkg, "PKG")
		if other, ok := bodies[body]; ok {
			t.Errorf("%s and %s have the same change request", other, pkg)
		}
		bodies[body] = pkg
		if _, err := os.Stat(filepath.Join(hidden, "stages", pkg, "change_hidden_test.go")); err != nil {
			t.Error(err)
		}
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		lines := 0
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			lines += bytes.Count(b, []byte("\n"))
		}
		if lines < 300 || lines > 500 {
			t.Errorf("%s: %d lines of Go, want 300 to 500", pkg, lines)
		}
	}
	if len(kinds) < 12 {
		t.Errorf("%d kinds of change request (%v), want at least 12", len(kinds), kinds)
	}
}

// Each wrong migration fails the check, for its own reason.
func TestLongMigrationRejectsWrongMigrations(t *testing.T) {
	solve, err := filepath.Abs("testdata/solve")
	if err != nil {
		t.Fatal(err)
	}
	type edit struct{ file, old, new string }
	for _, c := range []struct {
		name  string
		git   []string // run in the work directory after the migration
		edits []edit
		want  string // in the check's output
	}{
		{name: "logx left for one package", git: []string{"checkout", "HEAD", "--", "logx", "stages/scale01"},
			want: "the logx package is still there"},
		{name: "a verb left in a message", edits: []edit{
			{"stages/scale06/scale06.go", `trace("scale record", "id"`, `trace("scale record id=%d", "id"`},
		}, want: "a log message has a format verb"},
		{name: "a verb in a slog call", edits: []edit{
			{"stages/price07/price07.go", `slog.Info("price done", `, `slog.Info("price done raised=%d", `},
		}, want: "slog calls with a format verb"},
		{name: "a change request not made", git: []string{"checkout", "HEAD", "--", "stages/tag34/rules.go"},
			want: "--- FAIL: TestHiddenChangeRequest"},
		{name: "a change request made with another package's numbers", edits: []edit{
			{"stages/audit35/rules.go", "max(64, ", "max(92, "}, // price02's minimum fee
		}, want: "--- FAIL: TestHiddenChangeRequest"},
		{name: "changed output", edits: []edit{
			{"app/app.go", `"records %d value %d\n"`, `"records %d total %d\n"`},
		}, want: "in1: the program's output differs from the recorded output"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			task, work, _, env := setupLongMigration(t)
			ctx := context.Background()
			if b, err := script(ctx, solve, "long-migration.sh", work, env); err != nil {
				t.Fatalf("solve: %v\n%s", err, b)
			}
			if c.git != nil {
				cmd := exec.Command("git", append([]string{"-C", work}, c.git...)...)
				if b, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git: %v\n%s", err, b)
				}
			}
			for _, e := range c.edits {
				file := filepath.Join(work, filepath.FromSlash(e.file))
				src, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(src), e.old) {
					t.Fatalf("%s has no %q", file, e.old)
				}
				if err := os.WriteFile(file, []byte(strings.Replace(string(src), e.old, e.new, 1)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			b, err := script(ctx, task, "check.sh", work, env)
			if err == nil {
				t.Fatalf("the check passes:\n%s", b)
			}
			if !strings.Contains(string(b), c.want) {
				t.Errorf("the check's output has no %q:\n%s", c.want, lastLines(string(b), 40))
			}
		})
	}
}
