package acpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// A client lists the session's jobs with their output and stops one for the
// user; the stop starts no turn, and the model hears of it with the next prompt.
func TestClientSeesJobOutputAndStopsIt(t *testing.T) {
	realBinary(t)
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"studio-agent job start -- sh -c 'echo hello-from-job; exec sleep 60'"}},
		fakellm.Step{Text: "watching"},
		fakellm.Step{Text: "it keeps running"},
		fakellm.Step{Text: "noted"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	t.Cleanup(func() { closeAndWait(t, conn, id, false) })
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("start it")}}); err != nil {
		t.Fatal(err)
	}
	jobStarted(t, f)
	var r struct {
		Jobs    []string          `json:"jobs"`
		Details []agent.JobDetail `json:"details"`
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		raw, err := conn.CallExtension(context.Background(), JobsMethod, map[string]any{"sessionId": id, "details": true, "output": true})
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if len(r.Details) == 1 && strings.Contains(r.Details[0].Output, "hello-from-job") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no output in %+v", r)
		}
	}
	if len(r.Jobs) != 1 || r.Details[0].State != "running" {
		t.Fatalf("jobs: %+v", r)
	}
	requests := f.Requests()
	raw, err := conn.CallExtension(context.Background(), JobStopMethod, map[string]any{"sessionId": id, "id": r.Details[0].ID})
	if err != nil || !strings.Contains(string(raw), `"stopped":1`) {
		t.Fatalf("stop: %s %v", raw, err)
	}
	if _, err := conn.CallExtension(context.Background(), JobStopMethod, map[string]any{"sessionId": id, "id": 7}); err == nil {
		t.Error("stopping a job that does not exist succeeded")
	}
	time.Sleep(1500 * time.Millisecond) // a wake would have started by now
	if f.Requests() != requests {
		t.Fatalf("the stop started a turn: %d model requests, was %d", f.Requests(), requests)
	}
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("and now?")}}); err != nil {
		t.Fatal(err)
	}
	if last := strings.Join(f.Messages(f.Requests()-1), "\n"); !strings.Contains(last, "stopped by the user") {
		t.Errorf("the next prompt does not say the user stopped it:\n%s", last)
	}
}
