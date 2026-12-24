package main

import (
	"os"
	"testing"
	"time"
)

// TestMain points HOME at an empty directory so sessions never scan the
// developer's own ~/.claude/skills.
func TestMain(m *testing.M) {
	if os.Getenv("STUDIO_AGENT_TUI_TEST_MCP") == "1" {
		stubMCP()
		return
	}
	home, err := os.MkdirTemp("", "studio-agent-test-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	// A command batch that holds the readout's tick is run in the tests
	// (runCmd); its wait is cut short.
	workEvery = 20 * time.Millisecond
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
