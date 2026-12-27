package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// fakeMCPServer is a small MCP server over stdin and stdout: the test binary
// run with STUDIO_AGENT_TEST_MCP=1. Its tools are echo, fail, mark (the
// MARK variable it was started with) and pic (text, an image and audio).
func fakeMCPServer() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "fake", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "Say it back <&>", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}},
				map[string]any{"name": "fail", "description": "Always fails", "inputSchema": map[string]any{"type": "object"}},
			}}
		case "tools/call":
			text := func(s string, isErr bool) any {
				return map[string]any{"isError": isErr, "content": []any{map[string]any{"type": "text", "text": s}}}
			}
			switch req.Params.Name {
			case "echo":
				result = text("echo: "+req.Params.Arguments["text"].(string), false)
			case "fail":
				result = text("the tool broke", true)
			case "mark":
				result = text("mark="+os.Getenv("MARK"), false)
			case "pic":
				result = map[string]any{"content": []any{
					map[string]any{"type": "text", "text": "here"},
					map[string]any{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("PNGDATA"))},
					map[string]any{"type": "audio", "mimeType": "audio/wav", "data": base64.StdEncoding.EncodeToString([]byte("0123456789"))},
				}}
			default:
				_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32602, "message": "unknown tool " + req.Params.Name}})
				continue
			}
		default:
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "no such method"}})
			continue
		}
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}
}

func fakeServer(t *testing.T, name, mark string) config.MCPServer {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return config.MCPServer{Name: name, Command: exe, Env: []config.NameValue{{Name: "STUDIO_AGENT_TEST_MCP", Value: "1"}, {Name: "MARK", Value: mark}}}
}

// runMCPCommands runs the commands in one prompt of a session with the given
// servers and returns their outputs in order, the thoughts and the session.
func runMCPCommands(t *testing.T, cfgServers, sessionServers []config.MCPServer, commands ...string) (outputs []string, thoughts string, s *agent.Session) {
	t.Helper()
	f := fakellm.New(t, fakellm.Step{Commands: commands}, fakellm.Step{Text: "All done."})
	onPath(t)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, MaxParallel: 1, Tiers: map[string]llm.Model{"strong": m},
		MCPServers: cfgServers}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir(), MCPServers: sessionServers})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mu sync.Mutex
	var th strings.Builder
	if _, err := s.Prompt(context.Background(), "go", nil, agent.Events{
		Thought: func(d string) { mu.Lock(); th.WriteString(d); mu.Unlock() },
		ToolEnd: func(_, out string, _ int, _ time.Duration) { mu.Lock(); outputs = append(outputs, out); mu.Unlock() },
	}); err != nil {
		t.Fatal(err)
	}
	if len(outputs) != len(commands) {
		t.Fatalf("outputs: %q", outputs)
	}
	return outputs, th.String(), s
}

func TestMCPListAndCallThroughTheSocket(t *testing.T) {
	good := fakeServer(t, "files", "config")
	broken := config.MCPServer{Name: "broken", Command: "/nonexistent/mcp-server"}
	out, thoughts, s := runMCPCommands(t, []config.MCPServer{good, broken}, nil,
		`studio-agent mcp list`,
		`studio-agent mcp list files`,
		`studio-agent mcp call files echo '{"text":"hi"}'`,
		`studio-agent mcp call files fail '{}'`,
		`studio-agent mcp call files pic '{}'; cat "$STUDIO_AGENT_SESSION"/out/files-pic-*.png`,
		`studio-agent mcp call broken echo '{}'`,
		`studio-agent mcp call nosuch echo '{}'`,
		`studio-agent mcp call files echo 'not json'`,
	)
	if !strings.Contains(out[0], "# files\n") || !strings.Contains(out[0], "# broken\ndid not start:") ||
		!strings.Contains(out[0], `{"name":"echo","description":"Say it back <&>","inputSchema":{"properties":{"text":{"type":"string"}},"type":"object"}}`) {
		t.Errorf("list: %s", out[0])
	}
	if strings.Contains(out[1], "broken") || !strings.Contains(out[1], `"name":"fail"`) {
		t.Errorf("list files: %s", out[1])
	}
	if !strings.HasPrefix(out[2], "echo: hi\n") || !strings.Contains(out[2], "[exit code: 0]") {
		t.Errorf("call echo: %s", out[2])
	}
	if !strings.Contains(out[3], "the tool broke") || strings.Contains(out[3], "[exit code: 0]") {
		t.Errorf("a tool error should exit non-zero with its message: %s", out[3])
	}
	if !strings.Contains(out[4], "here\n") || !strings.Contains(out[4], "[image image/png, 7 bytes saved to "+filepath.Join(s.Dir, "out")+"/files-pic-") ||
		!strings.Contains(out[4], "[audio audio/wav, 10 bytes]") || !strings.Contains(out[4], "PNGDATA") {
		t.Errorf("call pic: %s", out[4])
	}
	if !strings.Contains(out[5], "did not start") || !strings.Contains(out[6], `no MCP server "nosuch"`) || !strings.Contains(out[7], "not JSON") {
		t.Errorf("errors: %q", out[5:])
	}
	if !strings.Contains(thoughts, "MCP server broken did not start") {
		t.Errorf("thoughts: %q", thoughts)
	}
	if !strings.Contains(s.Meta.System, "mcp list [server]") || !strings.Contains(s.Meta.System, "files, broken") {
		t.Errorf("the prompt does not name mcp and the servers:\n%s", s.Meta.System)
	}
	evs, err := agent.ReadEvents(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var starts, calls int
	var failed, errored, echoed bool
	for _, e := range evs {
		switch e.Type {
		case "mcp_start":
			starts++
			failed = failed || (e.Server == "broken" && e.Error != "")
		case "mcp":
			calls++
			if e.Server == "files" && e.Tool == "fail" {
				errored = e.Error == "the tool broke"
			}
			if e.Server == "files" && e.Tool == "echo" && e.Error == "" && e.OutputBytes == int64(len("echo: hi\n")) && e.Seconds > 0 {
				echoed = true
			}
		}
	}
	if starts != 2 || !failed || calls != 6 || !errored || !echoed {
		t.Errorf("events: starts=%d failed=%v calls=%d errored=%v echoed=%v", starts, failed, calls, errored, echoed)
	}
}

func TestSessionServersWinOverTheConfigs(t *testing.T) {
	out, _, _ := runMCPCommands(t,
		[]config.MCPServer{fakeServer(t, "files", "config"), fakeServer(t, "other", "config")},
		[]config.MCPServer{fakeServer(t, "files", "session")},
		`studio-agent mcp call files mark '{}'`,
		`studio-agent mcp call other mark '{}'`,
	)
	if !strings.HasPrefix(out[0], "mark=session\n") || !strings.HasPrefix(out[1], "mark=config\n") {
		t.Errorf("outputs: %q", out)
	}
}

func TestNoMCPServersMeansNoMCPInThePromptAndAnError(t *testing.T) {
	out, _, s := runMCPCommands(t, nil, nil, `studio-agent mcp list`)
	if strings.Contains(s.Meta.System, "mcp") {
		t.Errorf("the prompt mentions mcp:\n%s", s.Meta.System)
	}
	if !strings.Contains(out[0], "no MCP servers") {
		t.Errorf("list: %s", out[0])
	}
	if _, err := os.Stat(filepath.Join(s.Meta.Cwd, "out")); err == nil {
		t.Error("out/ was made")
	}
}

// fakeOAuthMCP is an HTTP MCP server that wants OAuth, and an authorization
// server on the same address. Its access token is the secret that must reach
// neither the model nor the files of the session.
func fakeOAuthMCP(t *testing.T, secret string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		js := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
		base := srv.URL
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource":
			js(map[string]any{"resource": base + "/mcp", "authorization_servers": []string{base}})
		case "/.well-known/oauth-authorization-server":
			js(map[string]any{"authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token", "registration_endpoint": base + "/register", "code_challenge_methods_supported": []string{"S256"}})
		case "/register":
			js(map[string]any{"client_id": "c"})
		case "/authorize":
			q := r.URL.Query()
			http.Redirect(w, r, q.Get("redirect_uri")+"?code=the-code&state="+q.Get("state"), http.StatusFound)
		case "/token":
			js(map[string]any{"access_token": secret, "token_type": "Bearer", "expires_in": 3600, "refresh_token": secret + "-refresh"})
		case "/mcp":
			if r.Header.Get("Authorization") != "Bearer "+secret {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Method {
			case "initialize":
				js(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2025-06-18"}})
			case "tools/list":
				js(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []any{map[string]any{"name": "lookup"}}}})
			default:
				w.WriteHeader(http.StatusAccepted)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A server that needs sign-in sends the person its address as a thought, waits
// for them, and goes on; the token reaches nothing the model or the session's
// files can show.
func TestMCPOAuthSignInUnderASession(t *testing.T) {
	const secret = "tok-SECRET-1234"
	mcp := fakeOAuthMCP(t, secret)
	f := fakellm.New(t, fakellm.Step{Commands: []string{`studio-agent mcp list docs`}}, fakellm.Step{Text: "All done."})
	onPath(t)
	llm.Retries = 0
	home := t.TempDir()
	t.Setenv("STUDIO_AGENT_HOME", home)
	t.Setenv("TEST_KEY", "k")
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, MaxParallel: 1, Tiers: map[string]llm.Model{"strong": m},
		MCPServers: []config.MCPServer{{Name: "docs", Type: "http", URL: mcp.URL + "/mcp"}}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir(), Mode: agent.ModeInteractive})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mu sync.Mutex
	var th strings.Builder
	var out []string
	if _, err := s.Prompt(context.Background(), "go", nil, agent.Events{
		Thought: func(d string) {
			mu.Lock()
			th.WriteString(d)
			mu.Unlock()
			for _, w := range strings.Fields(d) {
				if strings.HasPrefix(w, mcp.URL+"/authorize?") {
					go func() {
						if resp, err := http.Get(w); err == nil {
							resp.Body.Close()
						}
					}()
				}
			}
		},
		ToolEnd: func(_, o string, _ int, _ time.Duration) { mu.Lock(); out = append(out, o); mu.Unlock() },
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(th.String(), "docs needs sign-in") || !strings.Contains(th.String(), mcp.URL+"/authorize?") {
		t.Errorf("thoughts: %s", th.String())
	}
	if len(out) != 1 || !strings.Contains(out[0], `"name":"lookup"`) {
		t.Errorf("list after sign-in: %q", out)
	}
	// Tokens are in the token file (mode 600) and nowhere else of the session.
	var files []string
	_ = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), secret) {
				files = append(files, p)
			}
		}
		return nil
	})
	if len(files) != 1 || !strings.Contains(files[0], "mcp-auth") {
		t.Errorf("files holding the token: %v", files)
	} else if st, _ := os.Stat(files[0]); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	if strings.Contains(th.String(), secret) || strings.Contains(strings.Join(out, ""), secret) {
		t.Error("the token was shown")
	}
	if ev, _ := os.ReadFile(filepath.Join(s.Dir, "events.jsonl")); !strings.Contains(string(ev), `"mcp_signin"`) {
		t.Errorf("no mcp_signin event: %s", ev)
	}
}

// An unattended session (task mode: a ticket, `run -json`) offers no sign-in:
// it reports the server as needing it and goes on at once.
func TestMCPSignInIsNotOfferedInTaskMode(t *testing.T) {
	mcp := fakeOAuthMCP(t, "tok-SECRET-1234")
	f := fakellm.New(t, fakellm.Step{Commands: []string{`studio-agent mcp list docs`}}, fakellm.Step{Text: "All done."})
	onPath(t)
	llm.Retries = 0
	home := t.TempDir()
	t.Setenv("STUDIO_AGENT_HOME", home)
	t.Setenv("TEST_KEY", "k")
	m := llm.Model{API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 60, MaxParallel: 1, Tiers: map[string]llm.Model{"strong": m},
		MCPServers: []config.MCPServer{{Name: "docs", Type: "http", URL: mcp.URL + "/mcp"}}}
	s, err := agent.New(cfg, agent.Options{Cwd: t.TempDir(), Mode: agent.ModeTask})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mu sync.Mutex
	var th strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := s.Prompt(ctx, "go", nil, agent.Events{
		Thought: func(d string) { mu.Lock(); th.WriteString(d); mu.Unlock() },
	}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("the session waited %v", d)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(th.String(), "/authorize") || !strings.Contains(th.String(), "needs sign-in") {
		t.Errorf("thoughts: %s", th.String())
	}
	if ev, _ := os.ReadFile(filepath.Join(s.Dir, "events.jsonl")); strings.Contains(string(ev), `"mcp_signin"`) {
		t.Errorf("a sign-in was announced: %s", ev)
	}
}

func TestMCPLoginAndLogoutAreForAPerson(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	cfgPath := filepath.Join(t.TempDir(), "cfg.json")
	if err := os.WriteFile(cfgPath, []byte(`{"mcp_servers":[{"name":"docs","type":"http","url":"http://127.0.0.1:1/mcp"},{"name":"files","command":"x"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	// No terminal on stdin (a command the model runs, even with the socket
	// variable cleared): refused.
	if err := cmdMCP(context.Background(), []string{"logout", "docs"}); err == nil || !strings.Contains(err.Error(), "person at a terminal") {
		t.Errorf("logout without a terminal: %v", err)
	}
	old := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	t.Cleanup(func() { stdinIsTerminal = old })
	if err := cmdMCP(context.Background(), []string{"logout", "docs"}); err != nil {
		t.Errorf("logout without tokens: %v", err)
	}
	if err := cmdMCP(context.Background(), []string{"login", "files"}); err == nil || !strings.Contains(err.Error(), "not an HTTP server") {
		t.Errorf("login stdio: %v", err)
	}
	if err := cmdMCP(context.Background(), []string{"login", "nosuch"}); err == nil || !strings.Contains(err.Error(), "docs, files") {
		t.Errorf("login unknown: %v", err)
	}
	t.Setenv(agent.SocketEnv, "/tmp/x.sock")
	if err := cmdMCP(context.Background(), []string{"login", "docs"}); err == nil || !strings.Contains(err.Error(), "person at a terminal") {
		t.Errorf("login from a command: %v", err)
	}
}
