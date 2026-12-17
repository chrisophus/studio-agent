package acpserver

import (
	"os"
	"testing"
)

// TestMain points HOME at an empty directory so sessions never scan the
// developer's own ~/.claude/skills.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "studio-agent-test-home")
	if err != nil {
		panic(err)
	}
	withoutInstalledBinary()
	os.Setenv("HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
