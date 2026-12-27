package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
)

// MCP servers are commands, not tools: the agent process starts them (outside
// --sandbox, with the environment their configuration gives) and holds the
// connections for the session; the model reaches them with `studio-agent mcp
// list` and `mcp call`, which go through the helper socket like `ask`.

// mcpServer is one server of a session: its connection, or why there is none.
type mcpServer struct {
	name string
	c    mcpClient
	err  error
}

// mcpHub holds a session's MCP connections.
type mcpHub struct {
	servers []*mcpServer
}

func (h *mcpHub) find(name string) *mcpServer {
	for _, s := range h.servers {
		if s.name == name {
			return s
		}
	}
	return nil
}

func (h *mcpHub) names() string {
	var n []string
	for _, s := range h.servers {
		n = append(n, s.name)
	}
	return strings.Join(n, ", ")
}

func (h *mcpHub) close() {
	var wg sync.WaitGroup
	for _, s := range h.servers {
		if s.c != nil {
			wg.Add(1)
			go func() { defer wg.Done(); s.c.close() }()
		}
	}
	wg.Wait()
}

// startMCP starts the servers at the same time. started is called for each
// one, from its own goroutine, with how long it took and why it failed. A
// server that needs sign-in waits for the person, who is sent to the URL
// signIn is given (when it is not nil).
func startMCP(ctx context.Context, servers []config.MCPServer, env []string, cwd string, signIn func(name, authURL string), started func(name string, took time.Duration, err error)) *mcpHub {
	h := &mcpHub{}
	for _, m := range servers {
		h.servers = append(h.servers, &mcpServer{name: m.Name})
	}
	var wg sync.WaitGroup
	for i, m := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t0 := time.Now()
			var announce func(string)
			if signIn != nil {
				announce = func(u string) { signIn(m.Name, u) }
			}
			c, err := connectMCP(ctx, m, env, cwd, announce)
			h.servers[i].c, h.servers[i].err = c, err
			started(m.Name, time.Since(t0), err)
		}()
	}
	wg.Wait()
	return h
}

// SetMCPServers sets the servers a client sent for this session. They are
// merged with the config's, theirs winning on a name clash. It takes effect
// from the next prompt, if the servers have not been started yet.
func (s *Session) SetMCPServers(servers []config.MCPServer) {
	s.mcpMu.Lock()
	s.mcpServers = config.MergeMCP(s.cfg.MCPServers, servers)
	s.mcpMu.Unlock()
}

// Close ends what the session holds open: its MCP connections and its
// browser. A session can be prompted again afterwards; its servers are
// started again, and its browser on the next `studio-agent browser`.
func (s *Session) Close() {
	s.closeJobs()
	s.closeHelpers()
	s.closeBrowser()
	s.mcpMu.Lock()
	h := s.mcp
	s.mcp = nil
	s.mcpMu.Unlock()
	if h != nil {
		h.close()
	}
}

// ensureMCP starts the session's MCP servers once. A server that fails is
// reported as a thought and in the events, and the session goes on without it.
func (s *Session) ensureMCP(ctx context.Context, ev Events) {
	s.mcpStartMu.Lock()
	defer s.mcpStartMu.Unlock()
	s.mcpMu.Lock()
	servers := append([]config.MCPServer(nil), s.mcpServers...)
	running := s.mcp != nil
	s.mcpMu.Unlock()
	if running || len(servers) == 0 {
		return
	}
	var tmu sync.Mutex
	var signIn func(name, authURL string)
	byName := map[string]config.MCPServer{}
	for _, m := range servers {
		byName[m.Name] = m
	}
	if ev.Thought != nil && s.Meta.Mode == ModeInteractive {
		// Only a person at the driver is offered sign-in: an unattended session
		// (a ticket, `run -json`) would wait for nobody, so it reports the
		// server as needing sign-in and goes on.
		//
		// The URL goes to the person as a thought, which every client shows.
		// It holds no token: a client id, a PKCE challenge and a state.
		signIn = func(name, authURL string) {
			tmu.Lock()
			ev.Thought(fmt.Sprintf("%s needs sign-in. Check that the host fits the server, then open this address in a browser on this machine to allow it (waiting up to %d minutes):\n%s\n", SignInWhere(byName[name], authURL), int(oauthSignInTimeout.Minutes()), authURL))
			tmu.Unlock()
			s.mcpEvent("mcp_signin", map[string]any{"server": name})
		}
	}
	h := startMCP(ctx, servers, s.mcpEnv(), s.Meta.Cwd, signIn, func(name string, took time.Duration, err error) {
		f := map[string]any{"server": name, "seconds": took.Seconds()}
		if err != nil {
			f["error"] = err.Error()
			if ev.Thought != nil {
				tmu.Lock()
				ev.Thought(fmt.Sprintf("MCP server %s did not start: %v\n", name, err))
				tmu.Unlock()
			}
		}
		s.mcpEvent("mcp_start", f)
	})
	if ctx.Err() != nil {
		// Cut short by a cancel: start again at the next prompt.
		h.close()
		return
	}
	s.mcpMu.Lock()
	s.mcp = h
	s.mcpMu.Unlock()
}

// MCP states of a server, as MCPServerInfo gives them.
const (
	MCPPending = "pending" // configured; started with the session's first prompt
	MCPStarted = "started"
	MCPFailed  = "failed"
)

// mcpStatusTimeout bounds the tools/list call made for each server by MCPStatus.
const mcpStatusTimeout = 5 * time.Second

// MCPToolInfo is a tool of an MCP server.
type MCPToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// MCPServerInfo is what a client is told of one of the session's MCP servers.
type MCPServerInfo struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	State     string `json:"state"`
	// Error is why a server did not start, or why its tools could not be listed.
	Error string `json:"error,omitempty"`
	// Tools is the number of tools of a started server.
	Tools int `json:"tools"`
	// ToolList is set when one server was asked for.
	ToolList []MCPToolInfo `json:"toolList,omitempty"`
}

// MCPStatus reports the session's MCP servers: the config's and the client's,
// whether they started, and how many tools each offers. With a name, only that
// server, with its tools. Servers start with the first prompt, so before it
// they are pending.
func (s *Session) MCPStatus(ctx context.Context, name string) ([]MCPServerInfo, error) {
	s.mcpMu.Lock()
	servers := append([]config.MCPServer(nil), s.mcpServers...)
	h := s.mcp
	s.mcpMu.Unlock()
	// Capacity up front: the goroutines below hold pointers into out.
	out := make([]MCPServerInfo, 0, len(servers))
	var wg sync.WaitGroup
	for _, m := range servers {
		if name != "" && m.Name != name {
			continue
		}
		out = append(out, MCPServerInfo{Name: m.Name, Transport: m.Transport(), State: MCPPending})
		info := &out[len(out)-1]
		if h == nil {
			continue
		}
		hs := h.find(m.Name)
		if hs == nil {
			continue
		}
		if hs.err != nil {
			info.State, info.Error = MCPFailed, hs.err.Error()
			continue
		}
		info.State = MCPStarted
		// Each server is asked at the same time, and only for so long: one
		// that has stopped answering must not hide the others.
		wg.Add(1)
		go func() {
			defer wg.Done()
			tctx, cancel := context.WithTimeout(ctx, mcpStatusTimeout)
			defer cancel()
			tools, err := hs.tools(tctx)
			info.Tools = len(tools)
			if err != nil {
				info.Error = "tools/list failed: " + err.Error()
			}
			if name != "" {
				for _, t := range tools {
					info.ToolList = append(info.ToolList, MCPToolInfo{Name: t.Name, Description: t.Description})
				}
			}
		}()
	}
	wg.Wait()
	if name != "" && len(out) == 0 {
		return nil, fmt.Errorf("no MCP server %q (there are: %s)", name, strings.Join(mcpNames(servers), ", "))
	}
	return out, nil
}

// mcpEnv is the environment of an MCP server: the agent's own without the
// model keys, which no server needs.
func (s *Session) mcpEnv() []string {
	keys := map[string]bool{}
	for _, k := range s.cfg.KeyEnvs() {
		keys[k] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !keys[name] {
			env = append(env, kv)
		}
	}
	return env
}

// mcpNames are the servers' names, for the system prompt.
func mcpNames(servers []config.MCPServer) []string {
	var n []string
	for _, m := range servers {
		n = append(n, m.Name)
	}
	return n
}

// runMCP answers `mcp list` and `mcp call`, and records a call in the events.
func (s *Session) runMCP(ctx context.Context, req HelperRequest) HelperResult {
	s.mcpMu.Lock()
	h := s.mcp
	s.mcpMu.Unlock()
	if h == nil {
		return HelperResult{Error: "this session has no MCP servers"}
	}
	switch req.Kind {
	case "mcp_list":
		out, err := h.list(ctx, req.Server)
		return result(out, err)
	case "mcp_call":
		t0 := time.Now()
		out, err := h.call(ctx, req, filepath.Join(s.Dir, "out"))
		f := map[string]any{"server": req.Server, "tool": req.Tool, "seconds": time.Since(t0).Seconds(), "output_bytes": len(out)}
		if err != nil {
			f["error"] = err.Error()
		}
		s.mcpEvent("mcp", f)
		return result(out, err)
	}
	return HelperResult{Error: "unknown helper " + req.Kind}
}

// mcpEvent logs from a worker goroutine (a server's start, a helper request):
// the event log's error flag is not safe to set from two of them.
func (s *Session) mcpEvent(typ string, f map[string]any) {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	s.event(typ, f)
}

func result(out string, err error) HelperResult {
	res := HelperResult{Stdout: out}
	if err != nil {
		res.Error = err.Error()
	}
	return res
}

func (h *mcpHub) server(name string) (*mcpServer, error) {
	s := h.find(name)
	switch {
	case s == nil:
		return nil, fmt.Errorf("no MCP server %q (there are: %s)", name, h.names())
	case s.err != nil:
		return nil, fmt.Errorf("MCP server %s did not start: %w", name, s.err)
	}
	return s, nil
}

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	// OutputSchema is the shape of the tool's structured result, when the
	// server gives one: it tells the model what a call returns.
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
}

// list prints each tool of the server (or of every server) as one line of
// compact JSON, under a line naming the server.
func (h *mcpHub) list(ctx context.Context, name string) (string, error) {
	targets := h.servers
	if name != "" {
		s, err := h.server(name)
		if err != nil {
			return "", err
		}
		targets = []*mcpServer{s}
	}
	var b strings.Builder
	for _, s := range targets {
		fmt.Fprintf(&b, "# %s\n", s.name)
		if s.err != nil {
			fmt.Fprintf(&b, "did not start: %v\n", s.err)
			continue
		}
		tools, err := s.tools(ctx)
		for _, t := range tools {
			var line bytes.Buffer
			enc := json.NewEncoder(&line)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(t)
			b.Write(line.Bytes())
		}
		if err != nil {
			if name != "" {
				return b.String(), err
			}
			fmt.Fprintf(&b, "tools/list failed: %v\n", err)
		}
	}
	return b.String(), nil
}

// tools asks a started server for all its tools, page by page. On an error it
// returns the tools of the pages read before it.
func (s *mcpServer) tools(ctx context.Context) ([]mcpTool, error) {
	var out []mcpTool
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := s.c.call(ctx, "tools/list", params)
		if err != nil {
			return out, err
		}
		var page struct {
			Tools      []mcpTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return out, fmt.Errorf("%s: unreadable tools/list answer: %w", s.name, err)
		}
		out = append(out, page.Tools...)
		if page.NextCursor == "" || page.NextCursor == cursor {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

type mcpContent struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Data     string          `json:"data"`
	MimeType string          `json:"mimeType"`
	URI      string          `json:"uri"`
	Name     string          `json:"name"`
	Resource *mcpResource    `json:"resource"`
	Raw      json.RawMessage `json:"-"`
}

type mcpResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType"`
	Text     string `json:"text"`
	Blob     string `json:"blob"`
}

// call runs one tool and renders its result as text. A tool's own error is
// returned as an error carrying what the tool said.
func (h *mcpHub) call(ctx context.Context, req HelperRequest, outDir string) (string, error) {
	s, err := h.server(req.Server)
	if err != nil {
		return "", err
	}
	var args any = map[string]any{}
	if strings.TrimSpace(req.Args) != "" {
		var m any
		if err := json.Unmarshal([]byte(req.Args), &m); err != nil {
			return "", fmt.Errorf("the arguments are not JSON: %w", err)
		}
		if _, ok := m.(map[string]any); !ok {
			return "", errors.New("the arguments must be a JSON object")
		}
		args = m
	}
	raw, err := s.c.call(ctx, "tools/call", map[string]any{"name": req.Tool, "arguments": args})
	if err != nil {
		return "", err
	}
	var r struct {
		Content           []mcpContent    `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", fmt.Errorf("unreadable tools/call answer: %w", err)
	}
	var parts []string
	for i, c := range r.Content {
		parts = append(parts, renderContent(c, req, outDir, i))
	}
	if len(parts) == 0 && len(r.StructuredContent) > 0 && string(r.StructuredContent) != "null" {
		parts = append(parts, string(r.StructuredContent))
	}
	out := strings.Join(parts, "\n")
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	if r.IsError {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = "the tool failed without a message"
		}
		return "", errors.New(msg)
	}
	return out, nil
}

// renderContent turns one content item into text: text as it is, an image
// saved in the session's out/ directory with its absolute path printed, anything
// else named with its size.
func renderContent(c mcpContent, req HelperRequest, outDir string, i int) string {
	switch c.Type {
	case "text":
		return strings.TrimRight(c.Text, "\n")
	case "image":
		data, err := base64.StdEncoding.DecodeString(c.Data)
		if err != nil {
			return fmt.Sprintf("[image %s: unreadable data]", c.MimeType)
		}
		rel, err := saveImage(outDir, req, i, c.MimeType, data)
		if err != nil {
			return fmt.Sprintf("[image %s, %d bytes: not saved: %v]", c.MimeType, len(data), err)
		}
		return fmt.Sprintf("[image %s, %d bytes saved to %s]", c.MimeType, len(data), rel)
	case "audio":
		return fmt.Sprintf("[audio %s, %d bytes]", c.MimeType, decodedSize(c.Data))
	case "resource_link":
		return fmt.Sprintf("[resource_link %s %s]", c.Name, c.URI)
	case "resource":
		if r := c.Resource; r != nil {
			if r.Text != "" {
				return strings.TrimRight(r.Text, "\n")
			}
			return fmt.Sprintf("[resource %s %s, %d bytes]", r.URI, r.MimeType, decodedSize(r.Blob))
		}
	}
	return fmt.Sprintf("[%s content, %d bytes]", c.Type, len(c.Data)+len(c.Text))
}

func decodedSize(b64 string) int {
	if b, err := base64.StdEncoding.DecodeString(b64); err == nil {
		return len(b)
	}
	return len(b64)
}

// saveImage writes an image to the session's out/ directory (outDir) and
// returns its absolute path.
func saveImage(outDir string, req HelperRequest, i int, mime string, data []byte) (string, error) {
	ext := "bin"
	if _, sub, ok := strings.Cut(strings.ToLower(mime), "/"); ok {
		sub, _, _ = strings.Cut(sub, ";")
		switch sub {
		case "jpeg":
			ext = "jpg"
		case "svg+xml":
			ext = "svg"
		case "":
		default:
			ext = sub
		}
	}
	name := fmt.Sprintf("%s-%s-%s-%d.%s", safeName(req.Server), safeName(req.Tool), time.Now().Format("150405.000"), i, ext)
	outDir, err := filepath.Abs(outDir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(outDir, name)
	// A boxed command could replace out with a symlink; the agent writes
	// outside the box, so refuse to follow it.
	if fi, err := os.Lstat(outDir); err == nil {
		if !fi.IsDir() {
			return "", fmt.Errorf("%s is a symlink or not a directory; not saving there", outDir)
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(outDir, 0o755); err != nil {
			return "", err
		}
	} else {
		return "", err
	}
	// O_EXCL does not follow a symlink planted at the file name either.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, s)
}
