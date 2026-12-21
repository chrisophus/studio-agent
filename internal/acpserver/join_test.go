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

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// waitCmd runs until the file "go" is in the working directory, and says it
// started with the file "started".
const waitCmd = "touch started; while [ ! -f go ]; do sleep 0.05; done"

func send(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId, text string) {
	t.Helper()
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}}); err != nil {
		t.Fatalf("prompt %q: %v", text, err)
	}
}

// startWaiting sends text as a prompt whose scripted reply runs waitCmd, and
// returns once that command runs; release lets it end and waits for the prompt.
func startWaiting(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId, cwd, text string) (release func()) {
	t.Helper()
	finished := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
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
	return func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(cwd, "go"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := <-finished; err != nil {
			t.Fatalf("the original's prompt: %v", err)
		}
	}
}

func fork(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId) acp.UnstableForkSessionResponse {
	t.Helper()
	resp, err := conn.UnstableForkSession(context.Background(), acp.UnstableForkSessionRequest{SessionId: id, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

type joinReply struct {
	Parent    string  `json:"parentSessionId"`
	Summary   string  `json:"summary"`
	Cost      float64 `json:"costUSD"`
	Delivered string  `json:"delivered"`
	Skipped   string  `json:"skipped"`
}

func join(t *testing.T, conn *acp.ClientSideConnection, params map[string]any) (joinReply, error) {
	t.Helper()
	var r joinReply
	raw, err := conn.CallExtension(context.Background(), JoinMethod, params)
	if err == nil {
		if err = json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
	}
	return r, err
}

func TestForkOfABusySessionStartsFromTheLastSavedStep(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo first-step-out"}},
		fakellm.Step{Commands: []string{waitCmd}},
		fakellm.Step{Text: "the fork answers"},
		fakellm.Step{Text: "the original is done"})
	conn, rec := connect(t, f)
	cwd := t.TempDir()
	id := newSession(t, conn, cwd, nil).SessionId
	release := startWaiting(t, conn, id, cwd, "the long task")

	fk := fork(t, conn, id)
	if string(fk.Meta["forkedWhileBusy"]) != "true" {
		t.Errorf("fork _meta = %s", fk.Meta)
	}
	send(t, conn, fk.SessionId, "a side question")
	// The fork has the step that was complete (its command and result), not
	// the reply whose command is still running.
	all := strings.Join(f.Messages(2), "\n")
	for _, want := range []string{"the long task", "first-step-out", "a side question"} {
		if !strings.Contains(all, want) {
			t.Errorf("the fork's request lacks %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "touch started") {
		t.Errorf("the fork has the command that was still running:\n%s", all)
	}
	data, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(fk.SessionId), "meta.json"))
	var m agent.Meta
	if err != nil || json.Unmarshal(data, &m) != nil || m.ForkedFrom != string(id) || m.ForkedAt != 3 {
		t.Errorf("fork meta: forked_from %q at %d (%v)", m.ForkedFrom, m.ForkedAt, err)
	}

	release()
	rec.mu.Lock()
	text := rec.text.String()
	rec.mu.Unlock()
	if !strings.Contains(text, "the original is done") {
		t.Errorf("the original never finished: %q", text)
	}
	if last := strings.Join(f.Messages(3), "\n"); strings.Contains(last, "a side question") || !strings.Contains(last, "touch started") {
		t.Errorf("the original's conversation was disturbed:\n%s", last)
	}
}

func TestJoinPutsTheNoteInAnIdleParentAndChargesTheFork(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "the parent answers"},
		fakellm.Step{Text: "the fork found the cause"},
		fakellm.Step{Text: "NOTE: the cause is in parse.go"},
		fakellm.Step{Text: "the parent goes on"})
	conn, _ := connect(t, f)
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	send(t, conn, id, "main work")
	fk := fork(t, conn, id)
	if _, ok := fk.Meta["forkedWhileBusy"]; ok {
		t.Errorf("an idle fork says forkedWhileBusy: %s", fk.Meta)
	}
	send(t, conn, fk.SessionId, "why does it fail?")

	r, err := join(t, conn, map[string]any{"sessionId": fk.SessionId, "parentSessionId": id, "note": "only the cause"})
	if err != nil {
		t.Fatal(err)
	}
	mark := "[from a side thread, session " + string(fk.SessionId) + "]"
	if !strings.HasPrefix(r.Summary, mark) || !strings.Contains(r.Summary, "NOTE: the cause is in parse.go") || r.Delivered != "conversation" || r.Parent != string(id) || r.Cost <= 0 {
		t.Errorf("join reply = %+v", r)
	}
	// One call, the fork's own request plus the ask, so the prompt cache
	// serves the conversation; the ask says where the side thread starts.
	if f.Requests() != 3 {
		t.Fatalf("%d requests after the join: it must make one call and start no turn", f.Requests())
	}
	turn, ask := f.Messages(1), f.Messages(2)
	if len(ask) != len(turn)+2 || f.Tools(2) != f.Tools(1) || f.System(2) != f.System(1) {
		t.Fatalf("the note request is not the fork's own request plus one message: %d messages after %d", len(ask), len(turn))
	}
	for i := range turn {
		if ask[i] != turn[i] {
			t.Errorf("message %d differs from the fork's request:\n%s\n%s", i, ask[i], turn[i])
		}
	}
	last := ask[len(ask)-1]
	if !strings.Contains(ask[len(ask)-2], "the fork found the cause") || !strings.Contains(last, "SIDE THREAD NOTE") ||
		!strings.Contains(last, `\"why does it fail?\"`) || !strings.Contains(last, "only the cause") {
		t.Errorf("the ask: %s", last)
	}
	ledger, _ := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(fk.SessionId), "ledger.jsonl"))
	if !strings.Contains(string(ledger), `"kind":"join"`) || agent.LedgerCost(filepath.Join(agent.Home(), "sessions", string(fk.SessionId))) != r.Cost {
		t.Errorf("the fork's ledger: %s", ledger)
	}
	if l, _ := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(id), "ledger.jsonl")); strings.Contains(string(l), "join") {
		t.Errorf("the parent was charged: %s", l)
	}

	// The parent's next prompt reads the note, before the new message.
	send(t, conn, id, "what next?")
	msgs := f.Messages(3)
	if n := len(msgs); n != 4 || !strings.Contains(msgs[n-2], mark) || !strings.Contains(msgs[n-2], "NOTE: the cause is in parse.go") || !strings.Contains(msgs[n-1], "what next?") {
		t.Errorf("the parent's next request: %v", msgs)
	}
	if strings.Contains(strings.Join(msgs, "\n"), "why does it fail?") {
		t.Errorf("the parent got the side thread itself: %v", msgs)
	}
	if _, err := os.Stat(filepath.Join(agent.Home(), "sessions", string(fk.SessionId), "transcript.json")); err != nil {
		t.Errorf("the fork is not kept: %v", err)
	}
}

func TestJoinIntoABusyParentArrivesAsASteer(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{waitCmd}},
		fakellm.Step{Text: "the fork looked"},
		fakellm.Step{Text: "NOTE: use the other flag"},
		fakellm.Step{Text: "the parent is done"})
	conn, _ := connect(t, f)
	cwd := t.TempDir()
	id := newSession(t, conn, cwd, nil).SessionId
	release := startWaiting(t, conn, id, cwd, "the long task")
	fk := fork(t, conn, id)
	send(t, conn, fk.SessionId, "which flag?")
	r, err := join(t, conn, map[string]any{"sessionId": fk.SessionId})
	if err != nil {
		t.Fatal(err)
	}
	if r.Delivered != "steer" || r.Parent != string(id) {
		t.Errorf("join reply = %+v", r)
	}
	release()
	msgs := f.Messages(3)
	if last := msgs[len(msgs)-1]; !strings.Contains(last, "[from a side thread, session "+string(fk.SessionId)+"]") || !strings.Contains(last, "NOTE: use the other flag") {
		t.Errorf("the parent's running prompt did not take the note as a steer: %v", msgs)
	}
}

func TestJoinRefusals(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"})
	conn, _ := connect(t, f)
	ctx := context.Background()
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	send(t, conn, id, "main work")

	if _, err := join(t, conn, map[string]any{"sessionId": id}); err == nil || !strings.Contains(err.Error(), "is not a side thread") {
		t.Errorf("join of a session that is not a fork: %v", err)
	}
	fk := fork(t, conn, id)
	other := newSession(t, conn, t.TempDir(), nil).SessionId
	if _, err := join(t, conn, map[string]any{"sessionId": fk.SessionId, "parentSessionId": other}); err == nil || !strings.Contains(err.Error(), "was forked from "+string(id)) {
		t.Errorf("join into a session the fork did not come from: %v", err)
	}
	// A fork that added nothing makes no call.
	r, err := join(t, conn, map[string]any{"sessionId": fk.SessionId, "parentSessionId": id})
	if err != nil || r.Skipped == "" || r.Summary != "" || f.Requests() != 1 {
		t.Errorf("join of an unused fork: %+v, %v, %d requests", r, err, f.Requests())
	}
	send(t, conn, fk.SessionId, "a side question")
	if _, err := conn.DeleteSession(ctx, acp.DeleteSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := join(t, conn, map[string]any{"sessionId": fk.SessionId, "parentSessionId": id}); err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Errorf("join when the parent is gone: %v", err)
	}
	if f.Requests() != 2 {
		t.Errorf("a refused join called the model: %d requests", f.Requests())
	}
}
