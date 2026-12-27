package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
)

// A small MCP client: JSON-RPC 2.0 over a server's stdin and stdout, or over
// the streamable HTTP transport, with OAuth sign-in (mcp_oauth.go). It speaks
// only what the agent needs: initialize, tools/list and tools/call.

// mcpProtocolVersion is the protocol revision the client asks for. A server
// may answer with an older one it supports.
const mcpProtocolVersion = "2025-06-18"

// mcpStartTimeout is how long a server has to start and answer initialize.
const mcpStartTimeout = 30 * time.Second

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return e.Message }

type rpcMsg struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// mcpClient is one connection to an MCP server.
type mcpClient interface {
	call(ctx context.Context, method string, params any) (json.RawMessage, error)
	notify(ctx context.Context, method string, params any) error
	close()
}

// handshake runs initialize and tells the server the client is ready.
func handshake(ctx context.Context, c mcpClient) error {
	_, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "studio-agent", "version": "1"},
	})
	if err != nil {
		return err
	}
	return c.notify(ctx, "notifications/initialized", nil)
}

// connectMCP starts a server and completes the handshake. env is the
// environment a stdio server starts with and cwd where it starts. When an HTTP
// server needs sign-in and announce is not nil, the person is sent to the URL
// it is given and the connection is made once they have signed in.
func connectMCP(ctx context.Context, m config.MCPServer, env []string, cwd string, announce func(authURL string)) (mcpClient, error) {
	c, err := connectOnce(ctx, m, env, cwd)
	var se *signInError
	if err == nil || announce == nil || !errors.As(err, &se) {
		return c, err
	}
	// A header set by hand always wins, so a signed-in token would go unused.
	if hasAuthorizationHeader(m) {
		return c, err
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	if _, err := signIn(ctx, hc, m, se.Challenge, announce); err != nil {
		return nil, fmt.Errorf("sign-in failed: %w", err)
	}
	return connectOnce(ctx, m, env, cwd)
}

func connectOnce(ctx context.Context, m config.MCPServer, env []string, cwd string) (mcpClient, error) {
	ctx, cancel := context.WithTimeout(ctx, mcpStartTimeout)
	defer cancel()
	var c mcpClient
	switch m.Transport() {
	case "stdio":
		if m.Command == "" {
			return nil, errors.New("no command to start")
		}
		sc, err := startStdio(m, env, cwd)
		if err != nil {
			return nil, err
		}
		c = sc
	case "http":
		if m.URL == "" {
			return nil, errors.New("no url")
		}
		hc := &http.Client{}
		c = &httpClient{server: m, hc: hc, oauth: newOAuthSource(m, hc)}
	default:
		return nil, fmt.Errorf("transport %q is not supported (stdio and http are)", m.Transport())
	}
	if err := handshake(ctx, c); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// ---- stdio ----

type stdioClient struct {
	cmd *exec.Cmd
	in  io.WriteCloser

	wmu  sync.Mutex
	next atomic.Int64

	pmu     sync.Mutex
	pending map[int64]chan rpcMsg

	done   chan struct{}
	exited error
	stderr *tailBuffer
}

// tailBuffer keeps the last bytes written to it, for an error message.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

const tailMax = 2000

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > tailMax {
		t.buf = t.buf[len(t.buf)-tailMax:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(strings.ToValidUTF8(string(t.buf), ""))
}

func startStdio(m config.MCPServer, env []string, cwd string) (*stdioClient, error) {
	cmd := exec.Command(m.Command, m.Args...)
	cmd.Dir = cwd
	cmd.Env = append([]string(nil), env...)
	for _, e := range m.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c := &stdioClient{cmd: cmd, pending: map[int64]chan rpcMsg{}, done: make(chan struct{}), stderr: &tailBuffer{}}
	cmd.Stderr = c.stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	c.in = in
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go c.read(out)
	return c, nil
}

func (c *stdioClient) read(out io.Reader) {
	rd := bufio.NewReader(out)
	var err error
	for {
		var line []byte
		line, err = rd.ReadBytes('\n')
		if msg := bytes.TrimSpace(line); len(msg) > 0 {
			c.dispatch(msg)
		}
		if err != nil {
			break
		}
	}
	werr := c.cmd.Wait()
	reason := "the server exited"
	if werr != nil {
		reason = "the server exited: " + werr.Error()
	}
	if tail := c.stderr.String(); tail != "" {
		reason += ": " + tail
	}
	c.pmu.Lock()
	c.exited = errors.New(reason)
	close(c.done)
	c.pmu.Unlock()
}

func (c *stdioClient) dispatch(raw []byte) {
	var m rpcMsg
	if json.Unmarshal(raw, &m) != nil {
		return
	}
	if m.Method != "" {
		// A request from the server: answer what needs an answer, so it
		// does not wait on a client that has no roots or sampling.
		if len(m.ID) > 0 {
			reply := rpcMsg{JSONRPC: "2.0", ID: m.ID}
			if m.Method == "ping" {
				reply.Result = json.RawMessage(`{}`)
			} else {
				reply.Error = &rpcError{Code: -32601, Message: "method not supported by this client"}
			}
			_ = c.send(reply)
		}
		return
	}
	var id int64
	if json.Unmarshal(m.ID, &id) != nil {
		return
	}
	c.pmu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.pmu.Unlock()
	if ch != nil {
		ch <- m
	}
}

func (c *stdioClient) send(m rpcMsg) error {
	m.JSONRPC = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.in.Write(append(b, '\n'))
	return err
}

func (c *stdioClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.next.Add(1)
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	ch := make(chan rpcMsg, 1)
	c.pmu.Lock()
	if c.exited != nil {
		c.pmu.Unlock()
		return nil, c.exited
	}
	c.pending[id] = ch
	c.pmu.Unlock()
	idRaw, _ := json.Marshal(id)
	if err := c.send(rpcMsg{ID: idRaw, Method: method, Params: p}); err != nil {
		c.forget(id)
		select {
		case <-c.done:
			return nil, c.exited
		default:
		}
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	case <-c.done:
		return nil, c.exited
	case <-ctx.Done():
		c.forget(id)
		cancelled, _ := json.Marshal(map[string]any{"requestId": id, "reason": ctx.Err().Error()})
		_ = c.send(rpcMsg{Method: "notifications/cancelled", Params: cancelled})
		return nil, ctx.Err()
	}
}

func (c *stdioClient) forget(id int64) {
	c.pmu.Lock()
	delete(c.pending, id)
	c.pmu.Unlock()
}

func (c *stdioClient) notify(_ context.Context, method string, params any) error {
	var p json.RawMessage
	if params != nil {
		p, _ = json.Marshal(params)
	}
	return c.send(rpcMsg{Method: method, Params: p})
}

func (c *stdioClient) close() {
	_ = c.in.Close()
	select {
	case <-c.done:
		return
	case <-time.After(2 * time.Second):
	}
	if c.cmd.Process != nil {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	}
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
	}
}

// ---- HTTP ----

// errNeedsSignIn is what an HTTP server that wants OAuth is reported as, when
// the agent holds no token for it (or the one it holds was refused and could
// not be renewed). `studio-agent mcp login <server>` signs in by hand.
var errNeedsSignIn = errors.New("needs sign-in (run `studio-agent mcp login <server>`, or sign in when asked)")

type httpClient struct {
	server config.MCPServer
	hc     *http.Client
	oauth  *oauthSource // nil: no tokens are kept or sent
	next   atomic.Int64

	mu      sync.Mutex
	session string
	proto   string
}

// hasConfiguredAuth is whether the server's own headers set Authorization: a
// token the person configured is not replaced by an OAuth one.
func (c *httpClient) hasConfiguredAuth() bool { return hasAuthorizationHeader(c.server) }

func hasAuthorizationHeader(m config.MCPServer) bool {
	for _, h := range m.Headers {
		if strings.EqualFold(h.Name, "Authorization") {
			return true
		}
	}
	return false
}

func (c *httpClient) post(ctx context.Context, msg rpcMsg) (*http.Response, error) {
	msg.JSONRPC = "2.0"
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	token := ""
	if c.oauth != nil && !c.hasConfiguredAuth() {
		token = c.oauth.token(ctx)
	}
	resp, err := c.postWith(ctx, b, token)
	var se *signInError
	if errors.As(err, &se) && token != "" && c.oauth.refresh(ctx, token) {
		resp, err = c.postWith(ctx, b, c.oauth.token(ctx))
	}
	return resp, err
}

func (c *httpClient) postWith(ctx context.Context, b []byte, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.server.URL, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	for _, h := range c.server.Headers {
		req.Header.Set(h.Name, h.Value)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	c.mu.Lock()
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	if c.proto != "" {
		req.Header.Set("MCP-Protocol-Version", c.proto)
	}
	c.mu.Unlock()
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, &signInError{Challenge: resp.Header.Get("WWW-Authenticate")}
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		c.mu.Lock()
		c.session = sid
		c.mu.Unlock()
	}
	return resp, nil
}

func (c *httpClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.next.Add(1)
	p, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	idRaw, _ := json.Marshal(id)
	resp, err := c.post(ctx, rpcMsg{ID: idRaw, Method: method, Params: p})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var m rpcMsg
	var found bool
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		m, found, err = readSSE(resp.Body, idRaw)
	} else {
		var body []byte
		if body, err = io.ReadAll(resp.Body); err == nil {
			if err = json.Unmarshal(body, &m); err != nil {
				err = fmt.Errorf("the server's answer is not JSON-RPC: %w", err)
			}
			found = err == nil
		}
	}
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("the server ended its answer without replying")
	}
	if m.Error != nil {
		return nil, m.Error
	}
	if method == "initialize" {
		var r struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Result, &r)
		c.mu.Lock()
		c.proto = r.ProtocolVersion
		c.mu.Unlock()
	}
	return m.Result, nil
}

// readSSE reads server-sent events until the reply to id.
func readSSE(r io.Reader, id json.RawMessage) (rpcMsg, bool, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	var data []string
	flush := func() (rpcMsg, bool) {
		defer func() { data = nil }()
		var m rpcMsg
		if len(data) == 0 || json.Unmarshal([]byte(strings.Join(data, "\n")), &m) != nil {
			return m, false
		}
		return m, m.Method == "" && bytes.Equal(bytes.TrimSpace(m.ID), bytes.TrimSpace(id))
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if m, ok := flush(); ok {
				return m, true, nil
			}
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if m, ok := flush(); ok {
		return m, true, nil
	}
	return rpcMsg{}, false, sc.Err()
}

func (c *httpClient) notify(ctx context.Context, method string, params any) error {
	var p json.RawMessage
	if params != nil {
		p, _ = json.Marshal(params)
	}
	resp, err := c.post(ctx, rpcMsg{Method: method, Params: p})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func (c *httpClient) close() {
	c.mu.Lock()
	sid := c.session
	c.mu.Unlock()
	if sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.server.URL, nil)
	if err != nil {
		return
	}
	for _, h := range c.server.Headers {
		req.Header.Set(h.Name, h.Value)
	}
	if c.oauth != nil && !c.hasConfiguredAuth() {
		if tok := c.oauth.token(ctx); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	req.Header.Set("Mcp-Session-Id", sid)
	if resp, err := c.hc.Do(req); err == nil {
		resp.Body.Close()
	}
}
