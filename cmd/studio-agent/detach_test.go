package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startACP runs this test binary as `studio-agent acp` with stdin and stdout
// pipes the test holds open.
func startACP(t *testing.T) (*exec.Cmd, <-chan struct{}, *bufio.Reader, func(string)) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"tiers": {"strong": {"api": "anthropic", "base_url": "http://127.0.0.1:1", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "acp")
	cmd.Env = append(os.Environ(),
		"STUDIO_AGENT_TEST_AS_MAIN=1",
		"STUDIO_AGENT_HOME="+t.TempDir(),
		"STUDIO_AGENT_CONFIG="+cfgPath,
		"TEST_KEY=k",
	)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	send := func(line string) {
		if _, err := in.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	return cmd, done, bufio.NewReader(out), send
}

// exitsWithin reports whether the process ended within d.
func exitsWithin(done <-chan struct{}, d time.Duration) bool {
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// A hang up of the terminal ends an agent that was not asked to keep
// running, and does not end one that was.
func TestHangUpEndsOnlyAnAgentThatWasNotDetached(t *testing.T) {
	t.Run("not detached", func(t *testing.T) {
		cmd, done, out, send := startACP(t)
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		if _, err := out.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		if !exitsWithin(done, 10*time.Second) {
			t.Fatal("SIGHUP did not end an agent that was not detached")
		}
	})
	t.Run("detached", func(t *testing.T) {
		cmd, done, out, send := startACP(t)
		send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
		if _, err := out.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		send(`{"jsonrpc":"2.0","id":2,"method":"_studio-agent/detach","params":{}}`)
		if line, err := out.ReadString('\n'); err != nil || line == "" {
			t.Fatalf("no reply to detach: %q %v", line, err)
		}
		if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		if exitsWithin(done, 2*time.Second) {
			t.Fatal("SIGHUP ended a detached agent")
		}
	})
}
