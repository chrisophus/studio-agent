package acpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func TestSteerOnBusySession(t *testing.T) {
	cmd := "touch started; while [ ! -f go ]; do sleep 0.05; done"
	f := fakellm.New(t, fakellm.Step{Commands: []string{cmd}}, fakellm.Step{Text: "done"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	cwd := t.TempDir()
	sess := newSession(t, conn, cwd, nil)
	id := sess.SessionId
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
	send := func(text string, m map[string]any) error {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}, Meta: meta(m)})
		return err
	}
	if err := send("plain", nil); err == nil || !strings.Contains(err.Error(), "already working") {
		t.Errorf("unflagged prompt on a busy session: %v", err)
	}
	if err := send("", map[string]any{"steer": true}); err == nil {
		t.Error("empty steer was accepted")
	}
	if err := send("change course", map[string]any{"steer": true}); err != nil {
		t.Fatalf("steer: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	msgs := f.Messages(1)
	if last := msgs[len(msgs)-1]; !strings.Contains(last, "change course") {
		t.Errorf("second request did not end with the steer: %v", msgs)
	}
}

// A steer queued behind a long command, when the prompt is cancelled before the
// model reads it, is not dropped: the agent starts a turn for it.
func TestCancelledPromptRunsItsQueuedSteer(t *testing.T) {
	cmd := "touch started; sleep 30"
	f := fakellm.New(t, fakellm.Step{Commands: []string{cmd}}, fakellm.Step{Text: "answered the steer"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	cwd := t.TempDir()
	id := newSession(t, conn, cwd, nil).SessionId
	t.Cleanup(func() { closeAndWait(t, conn, id, false) })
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
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("queued one")}, Meta: meta(map[string]any{"steer": true})}); err != nil {
		t.Fatalf("steer: %v", err)
	}
	_ = conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id})
	<-finished
	for deadline := time.Now().Add(15 * time.Second); f.Requests() < 2; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the queued steer was never run")
		}
	}
	if last := strings.Join(f.Messages(1), "\n"); !strings.Contains(last, "queued one") {
		t.Errorf("the turn did not carry the steer:\n%s", last)
	}
}
