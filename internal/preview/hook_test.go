package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The tests here run the real start hook (.sandbox/start.sh): it builds the page and the agent from
// this checkout, so they take a while and need Go and bash. -short leaves them out.

type slot struct {
	t          *testing.T
	dir        string
	web, model int
	cmd        *exec.Cmd
	log        *bytes.Buffer
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func goEnv(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("go", "env", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// startSlot runs the hook as the studio does, with the slot's variables and nothing else of
// the environment: no key, no token, an empty home directory.
func startSlot(t *testing.T, n int) *slot {
	t.Helper()
	if testing.Short() || runtime.GOOS != "linux" {
		t.Skip("runs the start hook: needs Linux and a few minutes")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	s := &slot{t: t, dir: shortDir(t), web: freePort(t), model: freePort(t), log: &bytes.Buffer{}}
	// Go's caches are the test's own (a warm build), not part of what the preview may read.
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "TERM=dumb",
		"GOCACHE=" + goEnv(t, "GOCACHE"), "GOMODCACHE=" + goEnv(t, "GOMODCACHE"),
		"SANDBOX_SLOT=" + fmt.Sprint(n), "SANDBOX_SLOT_DIR=" + s.dir, "SANDBOX_WORKTREE=" + root,
		fmt.Sprintf("SANDBOX_PORT_WEB=%d", s.web), fmt.Sprintf("SANDBOX_PORT_MODEL=%d", s.model),
		"SANDBOX_PUBLIC_URL=https://demo.example.test/",
	}
	s.cmd = exec.Command(filepath.Join(root, ".sandbox/start.sh"))
	s.cmd.Dir = root
	s.cmd.Env = env
	s.cmd.Stdout, s.cmd.Stderr = s.log, s.log
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = s.cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			s.stop()
		}
	})
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			t.Fatalf("the hook ended:\n%s", s.log)
		default:
		}
		if resp, err := http.Get(s.url("/")); err == nil {
			resp.Body.Close()
			if resp.StatusCode < 400 {
				return s
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("the page did not come up:\n%s", s.log)
	return nil
}

func (s *slot) url(p string) string { return fmt.Sprintf("http://127.0.0.1:%d%s", s.web, p) }

// stop ends the hook the way the studio does and waits for it.
func (s *slot) stop() {
	_ = syscall.Kill(s.cmd.Process.Pid, syscall.SIGTERM)
	for i := 0; i < 200; i++ {
		if err := syscall.Kill(s.cmd.Process.Pid, 0); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
}

// agentPIDs are the agents the slot's home names.
func (s *slot) agentPIDs() []int {
	var pids []int
	files, _ := filepath.Glob(filepath.Join(s.dir, "preview/agent-home/agents/*.log"))
	for _, f := range files {
		var pid int
		if _, err := fmt.Sscan(strings.TrimSuffix(filepath.Base(f), ".log"), &pid); err == nil {
			pids = append(pids, pid)
		}
	}
	return pids
}

// leftover lists the processes whose first argument is under the slot's preview/bin, found through
// /proc (not through the names of the logs).
func (s *slot) leftover() []string {
	var left []string
	dirs, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	prefix := filepath.Join(s.dir, "preview/bin") + "/"
	for _, f := range dirs {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if arg0, _, _ := strings.Cut(string(b), "\x00"); strings.HasPrefix(arg0, prefix) {
			left = append(left, filepath.Base(filepath.Dir(f))+" "+arg0)
		}
	}
	return left
}

// noneLeft fails when a process of the slot's preview/bin is still running a moment after the hook stopped.
func (s *slot) noneLeft() {
	s.t.Helper()
	var left []string
	for i := 0; i < 40; i++ {
		if left = s.leftover(); len(left) == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.t.Errorf("processes left after the hook was stopped: %v", left)
}

// streamOnly opens the page's stream and holds no session, then closes it.
func (s *slot) streamOnly() {
	t := s.t
	resp, err := http.Get(s.url("/api/info"))
	if err != nil {
		t.Fatal(err)
	}
	var info struct{ Token string }
	_ = json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	sresp, err := http.Get(s.url("/api/stream?token=" + info.Token))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = bufio.NewReader(sresp.Body).ReadString('\n')
	sresp.Body.Close()
}

// page is a browser's side of the web server: one stream to an agent, and what it says.
type page struct {
	t     *testing.T
	s     *slot
	token string
	conn  string
	lines chan string
	n     int
}

func (s *slot) open() *page {
	t := s.t
	resp, err := http.Get(s.url("/api/info"))
	if err != nil {
		t.Fatal(err)
	}
	var info struct{ Token string }
	_ = json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	if info.Token == "" {
		t.Fatal("no page token")
	}
	pg := &page{t: t, s: s, token: info.Token, lines: make(chan string, 1000)}
	req, _ := http.NewRequest("GET", s.url("/api/stream?token="+info.Token), nil)
	sresp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sresp.Body.Close() })
	rd := bufio.NewReader(sresp.Body)
	hello := make(chan string, 1)
	go func() {
		event := ""
		for {
			l, err := rd.ReadString('\n')
			if err != nil {
				close(pg.lines)
				return
			}
			l = strings.TrimRight(l, "\n")
			if e, ok := strings.CutPrefix(l, "event: "); ok {
				event = e
			} else if d, ok := strings.CutPrefix(l, "data: "); ok {
				if event == "hello" {
					hello <- d
				} else {
					pg.lines <- d
				}
				event = ""
			}
		}
	}()
	select {
	case d := <-hello:
		var h struct{ Conn string }
		_ = json.Unmarshal([]byte(d), &h)
		pg.conn = h.Conn
	case <-time.After(30 * time.Second):
		t.Fatal("no hello from the agent")
	}
	return pg
}

func (pg *page) post(path string, body any) []byte {
	pg.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", pg.s.url(fmt.Sprintf("%s?token=%s&conn=%s", path, pg.token, pg.conn)), bytes.NewReader(b))
	req.Header.Set("Origin", fmt.Sprintf("http://127.0.0.1:%d", pg.s.web))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		pg.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		pg.t.Fatalf("POST %s: %d %s", path, resp.StatusCode, out)
	}
	return out
}

// request sends a JSON-RPC request and returns its id.
func (pg *page) request(method string, params any) string {
	pg.n++
	id := fmt.Sprintf("t-%d", pg.n)
	pg.post("/api/send", map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return id
}

// answer reads the stream until the agent's answer to request id and gives its result.
func (pg *page) answer(id string) json.RawMessage {
	pg.t.Helper()
	timeout := time.After(60 * time.Second)
	for {
		select {
		case l, ok := <-pg.lines:
			if !ok {
				pg.t.Fatalf("the stream ended before the answer to %s", id)
			}
			var m struct {
				ID     string          `json:"id"`
				Method string          `json:"method"`
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal([]byte(l), &m) == nil && m.ID == id && m.Method == "" && m.Result != nil {
				return m.Result
			}
		case <-timeout:
			pg.t.Fatalf("no answer to %s within a minute", id)
		}
	}
}

// until reads the stream until a line contains want.
func (pg *page) until(want string) string {
	pg.t.Helper()
	timeout := time.After(60 * time.Second)
	for {
		select {
		case l, ok := <-pg.lines:
			if !ok {
				pg.t.Fatalf("the stream ended before %q", want)
			}
			if strings.Contains(l, want) {
				return l
			}
		case <-timeout:
			pg.t.Fatalf("no %q within a minute", want)
		}
	}
}

func (pg *page) sessionTitles() []string {
	pg.t.Helper()
	out := pg.post("/api/call", map[string]any{"method": "session/list", "params": map[string]any{}})
	var r struct {
		Result struct {
			Sessions []struct {
				Title string `json:"title"`
			} `json:"sessions"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		pg.t.Fatalf("%v: %s", err, out)
	}
	var titles []string
	for _, s := range r.Result.Sessions {
		titles = append(titles, s.Title)
	}
	return titles
}

func (pg *page) init() {
	pg.answer(pg.request("initialize", map[string]any{"protocolVersion": 1, "clientInfo": map[string]any{"name": "test", "version": "0"}}))
}

func TestPreviewServesExampleSessionsWithNoKeys(t *testing.T) {
	// No key, whatever the person running the test has: the preview must work without one,
	// and the test's own environment has none passed to the hook.
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY"} {
		t.Setenv(k, "")
	}
	s := startSlot(t, 1)
	pg := s.open()
	pg.init()

	// The example sessions: a long chat, a question waiting, an error, an empty one.
	titles := strings.Join(pg.sessionTitles(), "\n")
	for _, want := range []string{promptLong, promptPending, promptError} {
		if !strings.Contains(titles, want) {
			t.Errorf("no session %q in:\n%s", want, titles)
		}
	}
	var ids sessions
	b, err := os.ReadFile(filepath.Join(s.dir, "preview/state/sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(b, &ids)
	for _, name := range []string{"long", "pending", "error", "empty"} {
		if ids[name] == "" {
			t.Errorf("no %s session in sessions.json: %s", name, b)
		}
	}
	// The long chat has commands and their output; the empty one has no message.
	tr, err := os.ReadFile(filepath.Join(s.dir, "preview/agent-home/sessions", ids["long"], "transcript.json"))
	if err != nil || !strings.Contains(string(tr), "tool_result") || !strings.Contains(string(tr), "check 60") {
		t.Errorf("the long chat holds no command output: %v", err)
	}
	if tr, err := os.ReadFile(filepath.Join(s.dir, "preview/agent-home/sessions", ids["empty"], "transcript.json")); err != nil || strings.Join(strings.Fields(string(tr)), "") != "[]" && strings.TrimSpace(string(tr)) != "null" {
		t.Errorf("the empty session has a conversation: %q %v", tr, err)
	}
	// The question is held by a running agent.
	if pend, err := os.ReadFile(filepath.Join(s.dir, "preview/agent-home/sessions", ids["pending"], "agent.json")); err != nil {
		t.Errorf("no agent holds the pending question: %v", err)
	} else if len(pend) == 0 {
		t.Error("empty agent.json")
	}

	// A message sent in a new session gets a scripted reply, from a model that holds no key.
	res := pg.answer(pg.request("session/new", map[string]any{"cwd": filepath.Join(s.dir, "preview/toy"), "mcpServers": []any{}, "_meta": map[string]any{"confirm": "destructive", "mode": "interactive"}}))
	var made struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(res, &made)
	sid := made.SessionID
	if sid == "" {
		t.Fatalf("no session id in %s", res)
	}
	pg.request("session/prompt", map[string]any{"sessionId": sid, "prompt": []any{map[string]any{"type": "text", "text": "hello"}}})
	pg.until("scripted reply")

	// Nothing of the host's: the preview's files are under the slot. The only thing in the test's home is
	// the Go tool's own, from the build the hook runs as the studio's user (its telemetry setting).
	home := s.cmd.Env[1][len("HOME="):]
	_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(home, p)
		if err == nil && rel != "." && rel != ".config" && !strings.HasPrefix(rel, ".config/go") {
			t.Errorf("the preview wrote into the user's home: %s", rel)
		}
		return nil
	})

	s.stop()
	for _, pid := range s.agentPIDs() {
		if cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && strings.Contains(string(cmdline), "studio-agent") {
			t.Errorf("agent %d is left after the hook was stopped", pid)
		}
	}
	for _, port := range []int{s.web, s.model} {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			c.Close()
			t.Errorf("port %d is still served after the hook was stopped", port)
		}
	}
}

func TestTwoPreviewsShareNothing(t *testing.T) {
	a, b := startSlot(t, 1), startSlot(t, 2)
	if a.web == b.web || a.model == b.model || a.dir == b.dir {
		t.Fatal("two slots were given the same port or directory")
	}
	read := func(s *slot) sessions {
		var ids sessions
		raw, err := os.ReadFile(filepath.Join(s.dir, "preview/state/sessions.json"))
		if err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &ids)
		return ids
	}
	ia, ib := read(a), read(b)
	for name, id := range ia {
		if ib[name] == id {
			t.Errorf("both previews have session %s as %s", id, name)
		}
		if _, err := os.Stat(filepath.Join(b.dir, "preview/agent-home/sessions", id)); err == nil {
			t.Errorf("preview 2 holds preview 1's session %s", id)
		}
	}
	// A session made in one is not listed in the other.
	pa := a.open()
	pa.init()
	pa.answer(pa.request("session/new", map[string]any{"cwd": filepath.Join(a.dir, "preview/toy"), "mcpServers": []any{}}))
	before := len(b.open2().sessionTitles())
	if after := len(a.open2().sessionTitles()); after != before+1 {
		t.Errorf("preview 1 lists %d sessions, preview 2 %d: one new session should be the difference", after, before)
	}
	a.stop()
	a.noneLeft()
	if resp, err := http.Get(b.url("/")); err != nil || resp.StatusCode >= 400 {
		t.Errorf("preview 2 went down with preview 1: %v", err)
	}
	b.stop()
	b.noneLeft()
}

// open2 is open with the connection initialized.
func (s *slot) open2() *page {
	pg := s.open()
	pg.init()
	return pg
}

// shortDir is a slot directory with a short path: the agents bind unix sockets under it, and a
// socket path over about 100 bytes fails, as it would under a long TMPDIR.
func shortDir(t *testing.T) string {
	dir, err := os.MkdirTemp("/tmp", "pv")
	if err != nil {
		dir = t.TempDir()
	} else {
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	return dir
}

func TestStopLeavesNoAgentWithoutSession(t *testing.T) {
	s := startSlot(t, 1)
	s.streamOnly()
	time.Sleep(time.Second)
	s.stop()
	s.noneLeft()
}

func TestStopSparesAnUnrelatedProcess(t *testing.T) {
	s := startSlot(t, 1)
	other := exec.Command("sleep", "300")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = other.Wait(); close(ended) }()
	t.Cleanup(func() { _ = other.Process.Kill(); <-ended })
	if err := os.WriteFile(filepath.Join(s.dir, "preview/agent-home/agents", fmt.Sprintf("%d.log", other.Process.Pid)), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.stop()
	select {
	case <-ended:
		t.Error("an unrelated process was ended")
	case <-time.After(time.Second):
	}
}
