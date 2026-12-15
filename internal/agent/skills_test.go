package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
)

func skill(t *testing.T, dir, folder, front string) {
	t.Helper()
	put(t, filepath.Join(dir, folder, "SKILL.md"), "---\n"+front+"\n---\nbody\n")
}

func TestSkillIndexText(t *testing.T) {
	d := t.TempDir()
	skill(t, d, "a", "name: alpha\ndescription: Does alpha things")
	skill(t, d, "b", "name: beta\ndescription: >\n  folded\n  text\ndisable-model-invocation: true")
	skill(t, d, "c", "description: no name")
	skill(t, d, "e", "name: long\ndescription: \""+strings.Repeat("x", 300)+"\"")
	if err := os.MkdirAll(filepath.Join(d, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	sk, total, _ := scanSkills([]string{d})
	if total != 3 || len(sk) != 3 || sk[0].Name != "alpha" || sk[1].Name != "beta" || !sk[1].Manual || sk[1].Description != "folded text" {
		t.Fatalf("skills = %+v", sk)
	}
	p := skillsPrompt(sk, total)
	if !strings.Contains(p, "- alpha: Does alpha things ("+filepath.Join(d, "a", "SKILL.md")+")") {
		t.Fatalf("prompt: %s", p)
	}
	if strings.Contains(p, "beta") || strings.Contains(p, strings.Repeat("x", 201)) || !strings.Contains(p, strings.Repeat("x", 200)) {
		t.Fatalf("manual or cut wrong: %s", p)
	}
}

func TestSkillOverrideOrderAndCap(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	skill(t, d1, "x", "name: same\ndescription: first")
	skill(t, d2, "y", "name: same\ndescription: second")
	sk, _, _ := scanSkills([]string{d1, d2})
	if len(sk) != 1 || sk[0].Description != "second" {
		t.Fatalf("%+v", sk)
	}
	for i := 0; i < 105; i++ {
		skill(t, d1, fmt.Sprint("s", i), fmt.Sprintf("name: n%03d\ndescription: d", i))
	}
	sk, total, _ := scanSkills([]string{d1})
	if len(sk) != 100 || total != 106 || !strings.Contains(skillsPrompt(sk, total), "106 skills; only the first 100") {
		t.Fatalf("len %d total %d", len(sk), total)
	}
}

func TestSkillDirsDefaultsAndConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got := skillDirs(&config.Config{}, "/w")
	want := []string{home + "/.claude/skills", "/w/.cursor/skills", "/w/.claude/skills"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%v", got)
	}
	got = skillDirs(&config.Config{SkillDirs: []string{"~/s", "/abs", "rel"}}, "/w")
	if strings.Join(got, ",") != home+"/s,/abs,/w/rel" {
		t.Fatalf("%v", got)
	}
}

func TestSessionKeepsSkillsInSystemPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("STUDIO_AGENT_HOME", filepath.Join(home, "state"))
	cwd := t.TempDir()
	skill(t, filepath.Join(home, ".claude", "skills"), "a", "name: alpha\ndescription: A")
	skill(t, filepath.Join(cwd, ".claude", "skills"), "m", "name: manual\ndescription: M\ndisable-model-invocation: true")
	s := sandboxSession(t, cwd)
	if !strings.Contains(s.Meta.System, "- alpha: A (") || strings.Contains(s.Meta.System, "manual") {
		t.Fatalf("system: %s", s.Meta.System)
	}
	if len(s.Skills()) != 2 || !s.Skills()[1].Manual {
		t.Fatalf("%+v", s.Skills())
	}
	if a := s.about(); !strings.Contains(a, "manual [manual only]") {
		t.Fatalf("about: %s", a)
	}
}

func TestSandboxBindsSkillDirsReadOnly(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	skill(t, filepath.Join(home, ".claude", "skills"), "a", "name: alpha\ndescription: A")
	s := sandboxSession(t, t.TempDir())
	p := filepath.Join(home, ".claude", "skills", "a", "SKILL.md")
	if out, exit := runIn(t, s, "cat "+p); exit != 0 || !strings.Contains(out, "alpha") {
		t.Fatalf("unreadable: %d %q", exit, out)
	}
	if _, exit := runIn(t, s, "echo x > "+p); exit == 0 {
		t.Fatal("skill dir writable")
	}
}

func TestSkillFolderLinkIsIndexedAndBoundInSandbox(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	target := filepath.Join(home, "elsewhere", "linked")
	skill(t, filepath.Dir(target), "linked", "name: linked\ndescription: L")
	dir := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	sk, _, _ := scanSkills([]string{dir})
	if len(sk) != 1 || sk[0].Name != "linked" {
		t.Fatalf("not indexed: %+v", sk)
	}
	s := sandboxSession(t, t.TempDir())
	if out, exit := runIn(t, s, "cat "+sk[0].Path); exit != 0 || !strings.Contains(out, "linked") {
		t.Fatalf("link unreadable: %d %q", exit, out)
	}
	real := filepath.Join(target, "SKILL.md")
	if out, exit := runIn(t, s, "cat "+real); exit != 0 || !strings.Contains(out, "linked") {
		t.Fatalf("target unreadable: %d %q", exit, out)
	}
	if _, exit := runIn(t, s, "echo x > "+real); exit == 0 {
		t.Fatal("target writable")
	}
}
