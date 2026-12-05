package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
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
