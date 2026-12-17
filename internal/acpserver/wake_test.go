package acpserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// A job that ends while the agent is idle starts a turn of its own, so the
// model hears about it without the user typing anything.
func TestFinishedJobWakesAnIdleSession(t *testing.T) {
	realBinary(t)
	gate := filepath.Join(t.TempDir(), "go") // the job ends when the test creates this, after the first turn
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"studio-agent job start -- sh -c 'while [ ! -e " + gate + " ]; do sleep 0.1; done; echo built'"}},
		fakellm.Step{Text: "watching"},
		fakellm.Step{Text: "it keeps running"}, // the answer to the harness reminder about a running job
		fakellm.Step{Text: "the job is done"})
	conn, a, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	t.Cleanup(func() { closeAndWait(t, conn, id, false) })
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("start it")}}); err != nil {
		t.Fatal(err)
	}
	jobStarted(t, f)
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); f.Requests() < 4; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no turn started when the job ended; %d model requests; first reply seen:\n%s", f.Requests(), strings.Join(f.Messages(f.Requests()-1), "\n"))
		}
	}
	last := strings.Join(f.Messages(3), "\n")
	if !strings.Contains(last, "Background jobs") || !strings.Contains(last, "exited with code 0") {
		t.Errorf("the woken turn does not carry the notice:\n%s", last)
	}
	seen := func() bool {
		a.recorder.mu.Lock()
		defer a.recorder.mu.Unlock()
		return strings.Contains(a.recorder.text.String(), "the job is done")
	}
	for deadline := time.Now().Add(5 * time.Second); !seen(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the client never saw the reply to the woken turn")
		}
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		a.recorder.mu.Lock()
		w := fmt.Sprint(a.recorder.woken)
		a.recorder.mu.Unlock()
		if w == "[true false]" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the client was told %s of the woken turn, want [true false]", w)
		}
	}
}

// The driver does not know a job started a turn, so a message the user types
// meanwhile steers it rather than failing with "already working".
func TestPromptDuringAWokenTurnSteers(t *testing.T) {
	realBinary(t)
	gate := filepath.Join(t.TempDir(), "go") // the job ends when the test creates this, after the first turn
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"studio-agent job start -- sh -c 'while [ ! -e " + gate + " ]; do sleep 0.1; done; echo built'"}},
		fakellm.Step{Text: "watching"},
		fakellm.Step{Text: "it keeps running"},
		fakellm.Step{Commands: []string{"sleep 4"}}, // the woken turn
		fakellm.Step{Text: "seen"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	t.Cleanup(func() { closeAndWait(t, conn, id, true) })
	prompt(t, conn, id, "start it")
	jobStarted(t, f)
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); f.Requests() < 4; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no turn started when the job ended")
		}
	}
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("and then?")}}); err != nil {
		t.Errorf("a prompt during the woken turn: %v", err)
	}
}

// jobStarted fails at once, with what the command printed, when the first
// turn did not start the job: no turn would follow.
func jobStarted(t *testing.T, f *fakellm.Model) {
	t.Helper()
	out := strings.Join(f.Messages(1), "\n")
	if !strings.Contains(out, "job 1") {
		t.Fatalf("the job did not start:\n%s", out)
	}
}

// closeAndWait ends the session and waits for it, woken turn included, so
// nothing writes to the session directory once the test's directories go.
// With cancel, the running turn is cancelled first.
func closeAndWait(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId, cancel bool) {
	t.Helper()
	if cancel {
		_ = conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id})
	}
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Errorf("closing the session: %v", err)
		return
	}
	dir := filepath.Join(agent.Home(), "sessions", string(id))
	snapshot := func() string {
		var b strings.Builder
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			fi, _ := e.Info()
			b.WriteString(e.Name() + " " + fi.ModTime().String() + "\n")
		}
		return b.String()
	}
	before := snapshot()
	time.Sleep(300 * time.Millisecond)
	if after := snapshot(); after != before {
		t.Errorf("the session directory changed after the close:\n%s\n--\n%s", before, after)
	}
}
