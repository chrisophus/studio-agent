package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/config"
)

// mcpMethod is the extension method that reports the session's MCP servers.
const mcpMethod = "_studio-agent/mcp"

// mcpFlag is the -mcp flag: it may be given more than once. Each value is JSON
// in the shape of the config file's mcp_servers: one server (an object) or a
// list of them.
type mcpFlag struct{ servers []config.MCPServer }

func (f *mcpFlag) String() string {
	if f == nil || len(f.servers) == 0 {
		return ""
	}
	b, _ := json.Marshal(f.servers)
	return string(b)
}

func (f *mcpFlag) Set(v string) error {
	servers, err := parseMCP(v)
	if err != nil {
		return err
	}
	f.servers = config.MergeMCP(f.servers, servers)
	return nil
}

// parseMCP reads one server or a list of servers, as the config file gives
// them, and checks what the agent would.
func parseMCP(v string) ([]config.MCPServer, error) {
	v = strings.TrimSpace(v)
	var servers []config.MCPServer
	var err error
	if strings.HasPrefix(v, "[") {
		err = json.Unmarshal([]byte(v), &servers)
	} else {
		var one config.MCPServer
		if err = json.Unmarshal([]byte(v), &one); err == nil {
			servers = []config.MCPServer{one}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("not an MCP server in the config file's shape (a JSON object or list): %w", err)
	}
	for _, s := range servers {
		if s.Name == "" || strings.ContainsAny(s.Name, " \t\r\n") {
			return nil, fmt.Errorf("an MCP server needs a name without spaces")
		}
		switch s.Transport() {
		case "stdio":
			if s.Command == "" {
				return nil, fmt.Errorf("MCP server %s: stdio needs a command", s.Name)
			}
		case "http":
			if s.URL == "" {
				return nil, fmt.Errorf("MCP server %s: http needs a url", s.Name)
			}
		default:
			return nil, fmt.Errorf("MCP server %s: type %q is not supported (stdio or http)", s.Name, s.Transport())
		}
	}
	return servers, nil
}

// acpMCP turns servers into what session/new carries; never nil.
func acpMCP(servers []config.MCPServer) []acp.McpServer {
	out := []acp.McpServer{}
	for _, s := range servers {
		if s.Transport() == "http" {
			h := []acp.HttpHeader{}
			for _, nv := range s.Headers {
				h = append(h, acp.HttpHeader{Name: nv.Name, Value: nv.Value})
			}
			out = append(out, acp.McpServer{Http: &acp.McpServerHttpInline{Name: s.Name, Type: "http", Url: s.URL, Headers: h}})
			continue
		}
		env := []acp.EnvVariable{}
		for _, nv := range s.Env {
			env = append(env, acp.EnvVariable{Name: nv.Name, Value: nv.Value})
		}
		args := s.Args
		if args == nil {
			args = []string{}
		}
		out = append(out, acp.McpServer{Stdio: &acp.McpServerStdio{Name: s.Name, Command: s.Command, Args: args, Env: env}})
	}
	return out
}

// mcpServers are the servers the TUI sends with a session it opens.
func (m *model) mcpServers() []acp.McpServer { return acpMCP(m.opts.mcp) }

type (
	mcpInfo struct {
		Name      string `json:"name"`
		Transport string `json:"transport"`
		State     string `json:"state"`
		Error     string `json:"error"`
		Tools     int    `json:"tools"`
		ToolList  []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"toolList"`
	}
	mcpMsg struct {
		server  string
		servers []mcpInfo
		err     error
	}
)

// mcpCommand asks the agent for the session's MCP servers: /mcp, or /mcp
// <server> for that server's tools.
func (m *model) mcpCommand(server string) tea.Cmd {
	sid := m.sid
	return func() tea.Msg {
		var r struct {
			Servers []mcpInfo `json:"servers"`
		}
		p := map[string]any{"sessionId": sid}
		if server != "" {
			p["server"] = server
		}
		raw, err := m.conn.CallExtension(context.Background(), mcpMethod, p)
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		return mcpMsg{server, r.Servers, err}
	}
}

// mcpText is the note /mcp shows.
func mcpText(msg mcpMsg) string {
	if len(msg.servers) == 0 {
		return "this session has no MCP servers (the config's mcp_servers, or -mcp, give them)"
	}
	var b strings.Builder
	pending := false
	for i, s := range msg.servers {
		if i > 0 {
			b.WriteString("\n")
		}
		switch s.State {
		case "started":
			fmt.Fprintf(&b, "%s · %s · started · %d %s", s.Name, s.Transport, s.Tools, plural(s.Tools, "tool", "tools"))
		case "failed":
			fmt.Fprintf(&b, "%s · %s · failed: %s", s.Name, s.Transport, s.Error)
		default:
			pending = true
			fmt.Fprintf(&b, "%s · %s · not started yet", s.Name, s.Transport)
		}
		if s.State == "started" && s.Error != "" {
			fmt.Fprintf(&b, " (%s)", s.Error)
		}
		for _, t := range s.ToolList {
			fmt.Fprintf(&b, "\n  %s", t.Name)
			if d := firstLine(t.Description); d != "" {
				fmt.Fprintf(&b, " — %s", d)
			}
		}
	}
	if pending {
		b.WriteString("\nservers start with the session's first prompt")
	}
	return b.String()
}
