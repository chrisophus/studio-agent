package acpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// A steer the model has not seen can be taken back; once it has, the client
// hears so and taking it back fails.
func TestUnsteerTakesBackAQueuedSteer(t *testing.T) {
	cmd := "touch started; while [ ! -f go ]; do sleep 0.05; done"
	f := fakellm.New(t, fakellm.Step{Commands: []string{cmd}}, fakellm.Step{Text: "done"})
	conn, a, _ := confirmSetup(t, f, nil, choose(optReject))
	cwd := t.TempDir()
	id := newSession(t, conn, cwd, nil).SessionId
	finished := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		finished <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(cwd, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command never started")
		}
	}
	steer := func(text, sid string) {
		t.Helper()
		if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)},
			Meta: meta(map[string]any{"steer": true, "steerId": sid})}); err != nil {
			t.Fatal(err)
		}
	}
	unsteer := func(sid string) bool {
		t.Helper()
		raw, err := conn.CallExtension(context.Background(), UnsteerMethod, map[string]any{"sessionId": id, "steerId": sid})
		if err != nil {
			t.Fatal(err)
		}
		var r struct{ Removed bool }
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		return r.Removed
	}
	steer("never mind this", "s1")
	steer("keep this one", "s2")
	if !unsteer("s1") {
		t.Fatal("a queued steer was not taken back")
	}
	if unsteer("s1") {
		t.Error("a steer was taken back twice")
	}
	if err := os.WriteFile(filepath.Join(cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	all := strings.Join(f.Messages(1), "\n")
	if strings.Contains(all, "never mind this") || !strings.Contains(all, "keep this one") {
		t.Errorf("the model got the wrong steers: %s", all)
	}
	a.mu.Lock()
	steered := strings.Join(a.steered, ",")
	a.mu.Unlock()
	if steered != "s2" {
		t.Errorf("steered notices: %q, want s2", steered)
	}
	if unsteer("s2") {
		t.Error("a steer the model has seen was taken back")
	}
}
