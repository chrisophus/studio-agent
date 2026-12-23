package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
)

// startACP runs this test binary as `studio-agent acp` with stdin and stdout
// pipes the test holds open.
func startACP(t *testing.T) (*exec.Cmd, <-chan struct{}, *bufio.Reader, func(string)) {
	t.Helper()
	cmd, done, out, send, _ := startAgent(t, t.TempDir(), "acp")
	return cmd, done, out, send
}

// startAgent runs this test binary as `studio-agent <args>` with home as
// its home and stdin and stdout pipes; leave closes its stdin.
func startAgent(t *testing.T, home string, args ...string) (*exec.Cmd, <-chan struct{}, *bufio.Reader, func(string), func()) {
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
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(),
		"STUDIO_AGENT_TEST_AS_MAIN=1",
		"STUDIO_AGENT_HOME="+home,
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
	return cmd, done, bufio.NewReader(out), send, func() { in.Close() }
}

// reply reads the agent's output up to the reply to request id.
func reply(t *testing.T, out *bufio.Reader, id int) map[string]any {
	t.Helper()
	for {
		line, err := out.ReadString('\n')
		if err != nil {
			t.Fatalf("no reply to request %d: %v", id, err)
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["id"] == float64(id) && m["method"] == nil {
			return m
		}
	}
}

// attach reaches the agent kept running for a session: the load succeeds
// there (an agent of its own would refuse a session another one holds), and
// when the attached client leaves without asking to keep it, the kept agent
// exits.
func TestAttachReachesTheKeptAgent(t *testing.T) {
	home, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	work := t.TempDir()
	_, keptDone, out, send, leave := startAgent(t, home, "acp")
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	reply(t, out, 1)
	send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"` + work + `","mcpServers":[]}}`)
	r := reply(t, out, 2)
	res, _ := r["result"].(map[string]any)
	sid, _ := res["sessionId"].(string)
	if sid == "" {
		t.Fatalf("no session: %v", r)
	}
	send(`{"jsonrpc":"2.0","id":3,"method":"_studio-agent/detach","params":{}}`)
	if r := reply(t, out, 3); r["error"] != nil {
		t.Fatalf("detach: %v", r)
	}
	leave()
	if exitsWithin(keptDone, time.Second) {
		t.Fatal("the kept agent exited when its client left")
	}
	_, done, out2, send2, leave2 := startAgent(t, home, "attach", sid)
	send2(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	reply(t, out2, 1)
	send2(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"` + sid + `","cwd":"` + work + `","mcpServers":[]}}`)
	if r := reply(t, out2, 2); r["error"] != nil {
		t.Fatalf("load through attach: %v", r)
	}
	leave2()
	if !exitsWithin(done, 10*time.Second) {
		t.Error("attach did not exit when its client left")
	}
	if !exitsWithin(keptDone, 10*time.Second) {
		t.Error("the kept agent did not exit when the attached client left without keeping it")
	}
}

// attach to a session no agent holds is acp: the session loads there.
func TestAttachWithNoKeptAgentIsACP(t *testing.T) {
	home := t.TempDir()
	work := t.TempDir()
	_, _, out, send, leave := startAgent(t, home, "acp")
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	reply(t, out, 1)
	send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"` + work + `","mcpServers":[]}}`)
	res, _ := reply(t, out, 2)["result"].(map[string]any)
	sid, _ := res["sessionId"].(string)
	leave()
	_, _, out2, send2, _ := startAgent(t, home, "attach", sid)
	send2(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	reply(t, out2, 1)
	send2(`{"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"` + sid + `","cwd":"` + work + `","mcpServers":[]}}`)
	if r := reply(t, out2, 2); r["error"] != nil {
		t.Fatalf("load through attach: %v", r)
	}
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

// stop ends the agent kept running for a session, which removes its
// agent.json on the way out; with no agent there it says so.
func TestStopEndsTheKeptAgent(t *testing.T) {
	home, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("STUDIO_AGENT_HOME", home)
	work := t.TempDir()
	_, keptDone, out, send, leave := startAgent(t, home, "acp")
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	reply(t, out, 1)
	send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"` + work + `","mcpServers":[]}}`)
	res, _ := reply(t, out, 2)["result"].(map[string]any)
	sid, _ := res["sessionId"].(string)
	if sid == "" {
		t.Fatal("no session")
	}
	send(`{"jsonrpc":"2.0","id":3,"method":"_studio-agent/detach","params":{}}`)
	if r := reply(t, out, 3); r["error"] != nil {
		t.Fatalf("detach: %v", r)
	}
	leave()
	if exitsWithin(keptDone, 500*time.Millisecond) {
		t.Fatal("the kept agent exited when its client left")
	}
	if err := cmdStop([]string{sid}); err != nil {
		t.Fatal(err)
	}
	if !exitsWithin(keptDone, 5*time.Second) {
		t.Fatal("the agent still runs after stop")
	}
	if _, err := os.Stat(filepath.Join(home, "sessions", sid, agent.HolderFile)); !os.IsNotExist(err) {
		t.Errorf("agent.json still there after stop: %v", err)
	}
	if err := cmdStop([]string{sid}); err == nil || !strings.Contains(err.Error(), "no agent is running") {
		t.Errorf("stop with no agent: %v", err)
	}
}

// shareLine reads share's output up to a line that has key, and returns it.
func shareLine(t *testing.T, out *bufio.Reader, key string, fits func(map[string]json.RawMessage) bool) map[string]json.RawMessage {
	t.Helper()
	for {
		line, err := out.ReadString('\n')
		if err != nil {
			t.Fatalf("no %q line: %v", key, err)
		}
		var m map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &m) == nil && m[key] != nil && (fits == nil || fits(m)) {
			return m
		}
	}
}

// share with no kept agent is the agent, kept from the start: it goes on
// when its client leaves, and a share of its session joins it and reads the
// log the first client made.
func TestShareIsJoinedByALaterShare(t *testing.T) {
	home, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	work := t.TempDir()
	_, keptDone, out, send, leave := startAgent(t, home, "share")
	send(`{"hub":"","after":-1}`)
	var hello struct{ Hub string }
	_ = json.Unmarshal(shareLine(t, out, "hello", nil)["hello"], &hello)
	if hello.Hub == "" {
		t.Fatal("no hub in the hello")
	}
	answer := func(out *bufio.Reader, id string) map[string]any {
		var msg map[string]any
		shareLine(t, out, "seq", func(m map[string]json.RawMessage) bool {
			msg = nil
			return m["sent"] == nil && json.Unmarshal(m["msg"], &msg) == nil && msg["id"] == id && msg["method"] == nil
		})
		return msg
	}
	send(`{"send":{"jsonrpc":"2.0","id":"a-1","method":"initialize","params":{"protocolVersion":1}}}`)
	answer(out, "a-1")
	send(`{"send":{"jsonrpc":"2.0","id":"a-2","method":"session/new","params":{"cwd":"` + work + `","mcpServers":[]}}}`)
	res, _ := answer(out, "a-2")["result"].(map[string]any)
	sid, _ := res["sessionId"].(string)
	if sid == "" {
		t.Fatal("no session")
	}
	leave()
	if exitsWithin(keptDone, time.Second) {
		t.Fatal("the shared agent exited when its client left")
	}

	_, done, out2, send2, leave2 := startAgent(t, home, "share", sid)
	send2(`{"hub":"","after":-1}`)
	var hello2 struct {
		Hub  string
		Upto int64
	}
	_ = json.Unmarshal(shareLine(t, out2, "hello", nil)["hello"], &hello2)
	if hello2.Hub != hello.Hub || hello2.Upto < 3 {
		t.Fatalf("the second share got hub %q upto %d, want the first one's hub %q and its log", hello2.Hub, hello2.Upto, hello.Hub)
	}
	first := shareLine(t, out2, "seq", nil)
	if string(first["seq"]) != "0" || string(first["sent"]) != "true" || !strings.Contains(string(first["msg"]), "initialize") {
		t.Fatalf("the log starts with %v", first)
	}
	answer(out2, "a-2")
	leave2()
	if !exitsWithin(done, 10*time.Second) {
		t.Error("share did not exit when its client left")
	}
	if exitsWithin(keptDone, time.Second) {
		t.Error("the shared agent exited when a later client left")
	}
}

// share-acp is plain ACP on stdin and stdout and the agent itself, with a
// sharing socket: a share of its session joins the same process, and when
// the ACP client quits with the other one there, the agent goes on and says
// so; alone, it would end.
func TestShareACPIsSharedWithAShare(t *testing.T) {
	home, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("STUDIO_AGENT_HOME", home) // for ReadHolder below
	work := t.TempDir()
	cmd, tuiDone, out, send, leave := startAgent(t, home, "share-acp")
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`)
	reply(t, out, 1)
	send(`{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"` + work + `","mcpServers":[],"_meta":{"mode":"interactive"}}}`)
	res, _ := reply(t, out, 2)["result"].(map[string]any)
	sid, _ := res["sessionId"].(string)
	if sid == "" {
		t.Fatal("no session")
	}

	// A page opens the session: it joins this agent and reads its log.
	_, pageDone, out2, send2, leave2 := startAgent(t, home, "share", sid)
	send2(`{"hub":"","after":-1}`)
	var hello struct{ Upto int64 }
	_ = json.Unmarshal(shareLine(t, out2, "hello", nil)["hello"], &hello)
	if hello.Upto < 3 {
		t.Fatalf("the page joined with the log at %d, want the app's session in it", hello.Upto)
	}
	if h, ok := agent.ReadHolder(filepath.Join(home, "sessions", sid)); !ok || h.PID != cmd.Process.Pid {
		t.Fatalf("the session is held by %v, want the app's agent (pid %d): another agent was started", h, cmd.Process.Pid)
	}

	leave() // the app quits, the page is there
	left := shareLine(t, out, "method", func(m map[string]json.RawMessage) bool { return string(m["method"]) == `"_studio-agent/left"` })
	if !strings.Contains(string(left["params"]), `"stopped":false`) {
		t.Fatalf("the app was told %s", left["params"])
	}
	if exitsWithin(tuiDone, time.Second) {
		t.Fatal("the agent exited though a page was joined")
	}
	leave2()
	if !exitsWithin(pageDone, 10*time.Second) {
		t.Error("share did not exit when its client left")
	}
}
