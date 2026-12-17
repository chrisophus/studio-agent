package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMain keeps the developer's own files out of the tests: a personal
// AGENTS.md beside the real config file would add an event to every session
// (seen 2026-12-05).
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "studio-agent-test-config")
	if err != nil {
		panic(err)
	}
	os.Setenv("STUDIO_AGENT_CONFIG", filepath.Join(dir, "config.json"))
	home, err := os.MkdirTemp("", "studio-agent-test-home")
	if err != nil {
		panic(err)
	}
	withoutInstalledBinary()
	os.Setenv("HOME", home) // no skills from the developer's ~/.claude/skills
	code := m.Run()
	os.RemoveAll(dir)
	os.RemoveAll(home)
	os.Exit(code)
}
