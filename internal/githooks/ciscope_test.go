package githooks

import (
	"path/filepath"
	"testing"
)

func TestCIScope(t *testing.T) {
	script, err := filepath.Abs("../../scripts/ci-scope.sh")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, list, want string
	}{
		{"only prompts", "internal/agent/prompts/system/base.md\ninternal/agent/prompts/recap.md\n", "reduced"},
		{"prompt and Go file", "internal/agent/prompts/recap.md\ninternal/agent/agent.go\n", "full"},
		{"prompt and README", "internal/agent/prompts/recap.md\nREADME.md\n", "full"},
		{"prompt deleted", "internal/agent/prompts/recap.md\n", "reduced"},
		{"prompt renamed within the directory", "internal/agent/prompts/recap.md\ninternal/agent/prompts/decide/recap.md\n", "reduced"},
		{"prompt renamed out of the directory", "internal/agent/prompts/recap.md\ndocs/recap.md\n", "full"},
		{"not a markdown file", "internal/agent/prompts/recap.txt\n", "full"},
		{"Go file in the directory", "internal/agent/prompts/x.go\ninternal/agent/prompts/recap.md\n", "full"},
		{"path that climbs out", "internal/agent/prompts/../agent.md\n", "full"},
		{"empty list", "", "full"},
		{"blank lines only", "\n\n", "full"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := runIn(t, t.TempDir(), c.list, "sh", script)
			if code != 0 || out != c.want+"\n" {
				t.Fatalf("exit %d, output %q; want %q", code, out, c.want)
			}
		})
	}
}

func TestCIScopeDiff(t *testing.T) {
	script, err := filepath.Abs("../../scripts/ci-scope.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if code, out := runIn(t, dir, "", "git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...); code != 0 {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	write := func(path string) {
		t.Helper()
		if code, out := runIn(t, dir, "", "sh", "-c", "mkdir -p $(dirname "+path+") && echo x >> "+path); code != 0 {
			t.Fatal(out)
		}
	}
	git("init", "-q")
	write("internal/agent/prompts/a.md")
	write("main.go")
	git("add", ".")
	git("commit", "-qm", "one")
	write("internal/agent/prompts/a.md")
	git("commit", "-qam", "two")
	check := func(rev, want string) {
		t.Helper()
		if code, out := runIn(t, dir, "", "sh", script, "--diff", rev); code != 0 || out != want+"\n" {
			t.Fatalf("--diff %q: exit %d, output %q; want %q", rev, code, out, want)
		}
	}
	check("HEAD~1", "reduced")
	write("main.go")
	git("commit", "-qam", "three")
	check("HEAD~2", "full")
	check("", "full")
	check("0000000000000000000000000000000000000000", "full")
	check("HEAD", "full") // no change at all
}
