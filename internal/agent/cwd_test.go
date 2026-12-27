package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func TestNewRefusesABadWorkingDirectory(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	cfg := &config.Config{Main: "strong", Tiers: map[string]llm.Model{"strong": {Model: "claude-opus-5-5"}}}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for cwd, want := range map[string]string{
		filepath.Join(t.TempDir(), "missing"): "does not exist",
		file:                                  "is not a directory",
	} {
		if _, err := New(cfg, Options{Cwd: cwd}); err == nil || !strings.Contains(err.Error(), cwd+" "+want) {
			t.Errorf("New in %s: %v, want %q", cwd, err, want)
		}
	}
}

// A directory can go away after the session started.
func TestBashNamesAMissingWorkingDirectory(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), "gone")
	out, exit, _ := runBash(t.Context(), "true", cwd, "", nil, 5, os.Environ(), filepath.Join(t.TempDir(), "log"), nil, nil, nil)
	if exit != -1 || !strings.Contains(out, "the working directory "+cwd+" does not exist") {
		t.Errorf("exit %d, output %q", exit, out)
	}
}
