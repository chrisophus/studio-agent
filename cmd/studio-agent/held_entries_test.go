package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/acpserver"
	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// quietClient is an ACP client that ignores the server's updates.
type quietClient struct{ acp.Client }

func (quietClient) SessionUpdate(context.Context, acp.SessionNotification) error { return nil }

// Every entry point that opens a session to write to it refuses one a live
// agent holds, and names the holder's pid and the command that attaches to it.
// A new entry point goes in this table; TestOnlyReadOnlyCallersUseLoad
// in internal/agent fails until it is listed there too.
func TestEveryWriteEntryPointRefusesAHeldSession(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"}, fakellm.Step{Text: "three"})
	home, err := os.MkdirTemp("", "sa") // short: a socket's path has a limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("STUDIO_AGENT_HOME", home)
	t.Setenv("TEST_KEY", "k")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfgJSON := `{"tiers": {"strong": {"api": "anthropic", "base_url": "` + f.URL() + `", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	captureStdout(t, func() {
		if err := cmdRun(context.Background(), []string{"-C", t.TempDir(), "-quiet", "go"}); err != nil {
			t.Fatal(err)
		}
	})
	dirs, err := filepath.Glob(filepath.Join(agent.Home(), "sessions", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("sessions: %v, %v", dirs, err)
	}
	dir := dirs[0]
	id := filepath.Base(dir)

	// The parent process is alive and is not this one.
	holder := os.Getppid()
	if err := os.MkdirAll(agent.AgentsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(agent.AgentsDir(), fmt.Sprintf("%d.sock", holder))
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	if err := agent.WriteHolder(dir, agent.Holder{PID: holder, Socket: sock}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	entries := []struct {
		name string
		open func() error
	}{
		{"run -resume", func() error {
			var err error
			captureStdout(t, func() { err = cmdRun(context.Background(), []string{"-resume", dir, "-quiet", "go on"}) })
			return err
		}},
		{"ACP session/load", func() error {
			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			t.Cleanup(func() { cancel(); inW.Close(); outW.Close(); <-done })
			go func() { _ = acpserver.Serve(ctx, cfg, inR, outW); close(done) }()
			conn := acp.NewClientSideConnection(quietClient{}, inW, outR)
			if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}); err != nil {
				t.Fatal(err)
			}
			_, err := conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(id), Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
			return err
		}},
	}
	for _, e := range entries {
		t.Run(e.name, func(t *testing.T) {
			err := e.open()
			if err == nil {
				t.Fatal("opened a session a live agent holds")
			}
			for _, want := range []string{fmt.Sprintf("pid %d", holder), "studio-agent attach " + id} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
		})
	}
}
