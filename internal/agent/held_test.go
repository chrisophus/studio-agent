package agent

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestReadHolderOnlyTrustsSocketsInAgentsDir(t *testing.T) {
	// A short home: a socket's path has a limit (104 bytes on macOS), and
	// t.TempDir() there is longer.
	home, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("STUDIO_AGENT_HOME", home)
	if err := os.MkdirAll(AgentsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	dir := t.TempDir()
	try := func(sock string) bool {
		t.Helper()
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		if err := WriteHolder(dir, Holder{PID: pid, Socket: sock}); err != nil {
			t.Fatal(err)
		}
		_, ok := ReadHolder(dir)
		return ok
	}
	// Short path outside the agents directory, as a command could name.
	out, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(out)
	if try(filepath.Join(out, "x.sock")) {
		t.Error("a socket outside the agents directory was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, HolderFile)); err == nil {
		t.Error("the rejected holder file was kept")
	}
	if try(filepath.Join(AgentsDir(), fmt.Sprintf("%d.sock", pid+1))) {
		t.Error("a socket of another pid was accepted")
	}
	if !try(filepath.Join(AgentsDir(), fmt.Sprintf("%d.sock", pid))) {
		t.Error("the agent's own socket was rejected")
	}
}
