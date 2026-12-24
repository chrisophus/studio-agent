package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// stubMCP is a small MCP server over stdin and stdout: this test binary run
// with STUDIO_AGENT_TUI_TEST_MCP=1. It has two tools, echo and shout.
func stubMCP() {
	in := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(in.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{"name": "stub", "version": "1"}}
		case "tools/list":
			result = map[string]any{"tools": []any{
				map[string]any{"name": "echo", "description": "Say it back", "inputSchema": map[string]any{"type": "object"}},
				map[string]any{"name": "shout", "description": "Say it loud", "inputSchema": map[string]any{"type": "object"}},
			}}
		default:
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "no such method"}})
			continue
		}
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}
}

func stubServer(t *testing.T, name string) config.MCPServer {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return config.MCPServer{Name: name, Command: exe, Env: []config.NameValue{{Name: "STUDIO_AGENT_TUI_TEST_MCP", Value: "1"}}}
}

func TestMCPListsServersAndFailures(t *testing.T) {
	good, broken := stubServer(t, "files"), config.MCPServer{Name: "broken", Command: "/nonexistent/mcp-server"}
	r := newRigTuned(t, t.TempDir(), options{}, func(c *config.Config) { c.MCPServers = []config.MCPServer{good, broken} },
		fakellm.Step{Text: "hi"})
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("/mcp\r")
	r.waitFor("files · stdio · not started yet")
	r.waitFor("servers start with the session's first prompt")

	r.type_("hello\r")
	r.waitFor("MCP server broken did not start") // shown as it happens
	r.waitFor("Worked for")                      // the turn is over, so the servers have started
	r.type_("/mcp\r")
	r.waitFor("files · stdio · started · 2 tools")
	r.waitFor("broken · stdio · failed:")

	r.type_("/mcp files\r")
	r.waitFor("echo — Say it back")
	r.waitFor("shout — Say it loud")
	r.type_("/mcp nosuch\r")
	r.waitFor(`no MCP server "nosuch"`)
}

func TestMCPServerFromTheTUIReachesTheSession(t *testing.T) {
	// The config has one server; the TUI gives another and a replacement of the
	// config's by name. The agent merges them.
	cfgServer := stubServer(t, "shared")
	cfgServer.Command = "/nonexistent/from-config"
	given := []config.MCPServer{stubServer(t, "shared"), stubServer(t, "mine")}
	r := newRigTuned(t, t.TempDir(), options{mcp: given}, func(c *config.Config) { c.MCPServers = []config.MCPServer{cfgServer} },
		fakellm.Step{Text: "hi"})
	r.waitFor(filepath.Base(r.cwd)) // the footer names the directory once the session is up
	r.type_("hello\r")
	r.waitFor("Worked for") // the turn is over, so the servers have started
	r.type_("/mcp\r")
	r.waitFor("mine · stdio · started · 2 tools")
	r.waitFor("shared · stdio · started · 2 tools") // the TUI's wins over the config's
}

func TestMCPFlag(t *testing.T) {
	var f mcpFlag
	for _, v := range []string{
		`{"name":"a","command":"/bin/a","args":["-x"]}`,
		`[{"type":"http","name":"b","url":"https://h/mcp","headers":[{"name":"X","value":"y"}]},{"name":"a","command":"/bin/a2"}]`,
	} {
		if err := f.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.servers) != 2 || f.servers[0].Command != "/bin/a2" || f.servers[1].Name != "b" {
		t.Fatalf("servers: %+v", f.servers)
	}
	got := acpMCP(f.servers)
	if got[0].Stdio == nil || got[0].Stdio.Command != "/bin/a2" || got[0].Stdio.Args == nil || got[0].Stdio.Env == nil {
		t.Errorf("stdio: %+v", got[0])
	}
	if got[1].Http == nil || got[1].Http.Url != "https://h/mcp" || got[1].Http.Headers[0].Name != "X" {
		t.Errorf("http: %+v", got[1])
	}
	for _, bad := range []string{`nope`, `{"command":"x"}`, `{"name":"a"}`, `{"name":"a","type":"sse","url":"u"}`, `{"name":"a","type":"http"}`} {
		if err := f.Set(bad); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}

// What the TUI sends with a session it opens.
func TestSessionsCarryTheTUIsMCPServers(t *testing.T) {
	f := &cfgAgent{model: "strong", effort: "high"}
	m := newModel(f, options{cwd: "/work", mcp: []config.MCPServer{{Name: "mine", Command: "/bin/x"}}})
	m.Update(m.connect()())
	if len(f.news) != 1 || len(f.news[0].McpServers) != 1 || f.news[0].McpServers[0].Stdio == nil || f.news[0].McpServers[0].Stdio.Name != "mine" {
		t.Fatalf("new session: %+v", f.news)
	}
	if !strings.Contains(mcpText(mcpMsg{}), "no MCP servers") {
		t.Error("an empty list says nothing")
	}
}
