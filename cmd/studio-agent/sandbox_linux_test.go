package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The program itself, as a person starts it: it hides its memory first (the
// default), which a test that only calls the packages does not, and the box
// must still start.
func TestSandboxOfTheRealProgram(t *testing.T) {
	if out, err := exec.Command("bwrap", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot make a sandbox here: %v: %s", err, out)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, hide := range []string{"1", "0"} {
		t.Run("hide_memory="+hide, func(t *testing.T) {
			home := t.TempDir()
			proj := filepath.Join(home, "proj")
			if err := os.Mkdir(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "private.txt"), []byte("private"), 0o644); err != nil {
				t.Fatal(err)
			}
			f := fakellm.New(t,
				fakellm.Step{Commands: []string{"id -u > uid.txt; cat " + filepath.Join(home, "private.txt") + " > seen.txt; true"}},
				fakellm.Step{Text: "All done."})
			cfg, _ := json.Marshal(map[string]any{"main": "strong", "tiers": map[string]any{
				"strong": map[string]any{"api": "anthropic", "base_url": f.URL(), "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}})
			cfgFile := filepath.Join(home, "config.json")
			if err := os.WriteFile(cfgFile, cfg, 0o644); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(exe, "run", "--sandbox", "-C", proj, "go")
			cmd.Env = append(os.Environ(), "STUDIO_AGENT_TEST_AS_MAIN=1", "HOME="+home, "TEST_KEY=k",
				"STUDIO_AGENT_CONFIG="+cfgFile, "STUDIO_AGENT_HOME="+filepath.Join(home, "state"), "STUDIO_AGENT_HIDE_MEMORY="+hide)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "All done.") {
				t.Fatalf("%v\n%s", err, out)
			}
			uid, _ := os.ReadFile(filepath.Join(proj, "uid.txt"))
			if want, _ := exec.Command("id", "-u").Output(); string(uid) != string(want) {
				t.Errorf("the command ran as %q, want %q\n%s", uid, want, out)
			}
			if seen, err := os.ReadFile(filepath.Join(proj, "seen.txt")); err != nil || len(seen) != 0 {
				t.Errorf("not in the box: %q, %v", seen, err)
			}
		})
	}
}
