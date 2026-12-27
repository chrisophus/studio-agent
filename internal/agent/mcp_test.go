package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
)

// An HTTP server may answer with JSON or with an event stream, and keeps a
// session id; one that asks for sign-in is reported as needing it.
func TestHTTPServerAnswersWithJSONAndEventStreams(t *testing.T) {
	var sawSession, sawHeader bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req rpcMsg
		_ = json.Unmarshal(body, &req)
		if r.Header.Get("X-Token") == "t" {
			sawHeader = true
		}
		if r.Header.Get("Mcp-Session-Id") == "s1" {
			sawSession = true
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"protocolVersion":"2025-06-18"}}`))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n" +
				"data: {\"jsonrpc\":\"2.0\",\"id\":" + string(req.ID) + ",\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"streamed\"}]}}\n\n"))
		}
	}))
	defer srv.Close()
	m := config.MCPServer{Name: "web", Type: "http", URL: srv.URL, Headers: []config.NameValue{{Name: "X-Token", Value: "t"}}}
	c, err := connectMCP(context.Background(), m, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	h := &mcpHub{servers: []*mcpServer{{name: "web", c: c}}}
	out, err := h.call(context.Background(), HelperRequest{Server: "web", Tool: "x", Args: "{}"}, t.TempDir())
	if err != nil || out != "streamed\n" {
		t.Fatalf("out %q err %v", out, err)
	}
	if !sawSession || !sawHeader {
		t.Errorf("session id sent: %v, configured header sent: %v", sawSession, sawHeader)
	}
}

func TestHTTPServerThatWantsSignInIsReportedSo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="x"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := connectMCP(context.Background(), config.MCPServer{Name: "web", URL: srv.URL}, nil, "", nil)
	if err == nil || !strings.Contains(err.Error(), "needs sign-in") {
		t.Errorf("err = %v", err)
	}
	if _, err := connectMCP(context.Background(), config.MCPServer{Name: "x", Type: "sse", URL: srv.URL}, nil, "", nil); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Errorf("sse: %v", err)
	}
}

func TestPromptNamesMCPOnlyWithServers(t *testing.T) {
	with := systemPrompt("", "t.json", "img", "studio-agent", nil, false, false, []string{"files", "git"})
	if !strings.Contains(with, "studio-agent mcp list [server]") || !strings.Contains(with, "(files, git)") {
		t.Errorf("prompt:\n%s", with)
	}
	if without := systemPrompt("", "t.json", "img", "studio-agent", nil, false, false, nil); strings.Contains(without, "mcp") {
		t.Errorf("prompt names mcp with no servers:\n%s", without)
	}
}

func TestSaveImageRefusesSymlinkedOut(t *testing.T) {
	sess, target := t.TempDir(), t.TempDir()
	out := filepath.Join(sess, "out")
	if err := os.Symlink(target, out); err != nil {
		t.Skip(err)
	}
	_, err := saveImage(out, HelperRequest{Server: "s", Tool: "t"}, 0, "image/png", []byte("x"))
	if err == nil {
		t.Fatal("saveImage followed a symlinked out")
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("wrote through the symlink: %v", entries)
	}
}
