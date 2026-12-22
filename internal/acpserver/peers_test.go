package acpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/chrisophus/studio-agent/internal/config"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// forkAsSub forks parent as the terminal client's /agents does: a side thread
// that is listed with the session it came from.
func forkAsSub(t *testing.T, conn *acp.ClientSideConnection, parent acp.SessionId, cwd string) acp.SessionId {
	t.Helper()
	fork, err := conn.UnstableForkSession(context.Background(), acp.UnstableForkSessionRequest{SessionId: parent, Cwd: cwd, McpServers: []acp.McpServer{},
		Meta: acp.Meta{"asSub": json.RawMessage("true"), "task": json.RawMessage(`"look elsewhere"`)}})
	if err != nil {
		t.Fatal(err)
	}
	return fork.SessionId
}

// lastMessage is the last message the model was sent in request i.
func lastMessage(f *fakellm.Model, i int) string {
	msgs := f.Messages(i)
	return msgs[len(msgs)-1]
}

// The main session sends to its fork and waits: the fork runs a turn that
// starts with the message and who sent it, and main gets the fork's reply as
// the command's output.
func TestSendRunsATurnOnTheForkAndReturnsItsReply(t *testing.T) {
	conn, _, f, main, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent send 1 "please check the tests"`}}, // main
		fakellm.Step{Text: "the tests pass"},                                             // the fork's turn
		fakellm.Step{Text: "main done"},                                                  // main, with the reply
	)
	fork := forkAsSub(t, conn, main.SessionId, cwd)
	if err := <-promptAsync(conn, main.SessionId, "go"); err != nil {
		t.Fatal(err)
	}
	got := lastMessage(f, 1)
	for _, want := range []string{"[from session " + string(main.SessionId) + "]", "please check the tests", "studio-agent send " + string(main.SessionId)} {
		if !strings.Contains(got, want) {
			t.Errorf("the fork's turn lacks %q: %s", want, got)
		}
	}
	if got := lastMessage(f, 2); !strings.Contains(got, "the tests pass") {
		t.Errorf("main did not get the fork's reply: %s", got)
	}
	if rows := listSubs(t, conn, main.SessionId); len(rows) != 1 || rows[0].SessionId != string(fork) || rows[0].Turns < 1 {
		t.Errorf("the fork's turn is not recorded: %+v", rows)
	}
}

// A message to a fork that is in a turn is queued as a steer: the turn goes on
// and reads it before its next model call. Sent with -nowait, the reply then
// reaches main, which has finished its own turn, as a message of its own.
func TestSendToABusyForkIsASteer(t *testing.T) {
	conn, _, f, main, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{subWait}},                                                       // the fork, mid-turn
		fakellm.Step{Commands: []string{`studio-agent send -nowait 1 "change of plan: skip the lint"`}}, // main
		fakellm.Step{Text: "main waits"},                                                                // main ends its turn
		fakellm.Step{Text: "fork done"},                                                                 // the fork, after the steer
		fakellm.Step{Text: "main read the reply"},                                                       // main, woken by the reply
	)
	fork := forkAsSub(t, conn, main.SessionId, cwd)
	forkDone := promptAsync(conn, fork, "run the checks")
	waitFor(t, "the fork's command", func() bool { _, err := os.Stat(filepath.Join(cwd, "started")); return err == nil })
	if err := <-promptAsync(conn, main.SessionId, "tell it"); err != nil {
		t.Fatal(err)
	}
	if got := lastMessage(f, 2); !strings.Contains(got, "queued as a steer") {
		t.Errorf("send did not say it was a steer: %s", got)
	}
	if f.Requests() != 3 {
		t.Fatalf("the fork's turn was not left alone: %d requests", f.Requests())
	}
	if err := os.WriteFile(filepath.Join(cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-forkDone; err != nil {
		t.Fatal(err)
	}
	got := lastMessage(f, 3)
	if !strings.Contains(got, "[from session "+string(main.SessionId)+"] change of plan: skip the lint") {
		t.Errorf("the fork's next call lacks the steer: %s", got)
	}
	waitFor(t, "main's turn on the reply", func() bool { return f.Requests() == 5 })
	got = lastMessage(f, 4)
	if !strings.Contains(got, "[from session "+string(fork)+", answering your message]") || !strings.Contains(got, "fork done") {
		t.Errorf("main was not given the reply: %s", got)
	}
	// Let main's turn end before the directories go.
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: main.SessionId}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionsListsForksAndRefusesStrangers(t *testing.T) {
	conn, _, f, main, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent sessions`, `studio-agent send 7 hi; studio-agent send nosuchsession hi`}},
		fakellm.Step{Text: "done"},
	)
	fork := forkAsSub(t, conn, main.SessionId, cwd)
	if err := <-promptAsync(conn, main.SessionId, "go"); err != nil {
		t.Fatal(err)
	}
	got := lastMessage(f, 1)
	for _, want := range []string{string(fork), "fork", "idle", "look elsewhere", "no session number 7", `no session \"nosuchsession\" among`} {
		if !strings.Contains(got, want) {
			t.Errorf("the output lacks %q: %s", want, got)
		}
	}
}

func TestWaitsOnKeepsParallelSends(t *testing.T) {
	s := newServer(context.Background(), &config.Config{})
	end1, err := s.waitsOn("main", "f1")
	if err != nil {
		t.Fatal(err)
	}
	end2, err := s.waitsOn("main", "f2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.waitsOn("f1", "main"); err == nil {
		t.Error("f1 -> main while main waits on f1: want a refusal")
	}
	end1()
	if _, err := s.waitsOn("f2", "main"); err == nil {
		t.Error("f2 -> main while main still waits on f2: want a refusal")
	}
	end2()
	if len(s.sendWaits) != 0 {
		t.Errorf("sendWaits = %v; want empty", s.sendWaits)
	}
}

// A fork sends to its idle parent: the parent's turn is one its client did not
// ask for, so the client hears of it as a woken turn, and a prompt the person
// types meanwhile steers it instead of being refused.
func TestSendToAnIdleSessionIsAWokenTurn(t *testing.T) {
	conn, rec, f, main, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent send 1 "ping"`}}, // the fork
		fakellm.Step{Commands: []string{subWait}},                      // main, woken by the message
		fakellm.Step{Text: "main done"},                                // main, after the steer
		fakellm.Step{Text: "fork done"},                                // the fork, with main's reply
	)
	fork := forkAsSub(t, conn, main.SessionId, cwd)
	forkDone := promptAsync(conn, fork, "tell main")
	waitFor(t, "main's turn", func() bool { _, err := os.Stat(filepath.Join(cwd, "started")); return err == nil })
	waitFor(t, "the woken notice", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return fmt.Sprint(rec.woken) == "[true]"
	})
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: main.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock("and then?")}}); err != nil {
		t.Fatalf("a prompt during the turn the message started: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-forkDone; err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.Messages(2), "\n"); !strings.Contains(got, "and then?") {
		t.Errorf("main's turn did not get the person's prompt: %s", got)
	}
	waitFor(t, "the woken end", func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return fmt.Sprint(rec.woken) == "[true false]"
	})
}

// A session that stopped at its spend limit is not started by a message.
func TestSendRefusesASessionAtItsSpendLimit(t *testing.T) {
	conn, _, f, main, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`studio-agent send 1 "carry on"`}}, // the fork
		fakellm.Step{Text: "fork done"},
	)
	fork := forkAsSub(t, conn, main.SessionId, cwd)
	resp, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: main.SessionId, Meta: meta(map[string]any{"maxCostUSD": 0.01}), Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Meta["costLimitReached"]) != "true" {
		t.Fatalf("costLimitReached = %s, want true", resp.Meta["costLimitReached"])
	}
	if err := <-promptAsync(conn, fork, "tell main"); err != nil {
		t.Fatal(err)
	}
	if f.Requests() != 2 {
		t.Errorf("%d model requests, want 2 (none for main)", f.Requests())
	}
	if got := lastMessage(f, 1); !strings.Contains(got, "spend limit") {
		t.Errorf("send did not refuse for the limit: %s", got)
	}
}

// The turn a message starts has what the last prompt's limit left, not a new
// allowance.
func TestSendTurnIsBoundByWhatTheLimitLeft(t *testing.T) {
	conn, _, f, main, cwd := subSetup(t, true,
		fakellm.Step{Commands: []string{`echo '{"kind":"ask","cost":0.1}' >> "$STUDIO_AGENT_SESSION/ledger.jsonl"`}}, // main spends most of $0.2
		fakellm.Step{Text: "main done"},
		fakellm.Step{Commands: []string{`studio-agent send 1 "carry on"`}}, // the fork
		fakellm.Step{Text: "main again"},
		fakellm.Step{Text: "fork done"},
	)
	fork := forkAsSub(t, conn, main.SessionId, cwd)
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: main.SessionId, Meta: meta(map[string]any{"maxCostUSD": 0.2}), Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
		t.Fatal(err)
	}
	if err := <-promptAsync(conn, fork, "tell main"); err != nil {
		t.Fatal(err)
	}
	if f.Requests() != 5 {
		t.Fatalf("%d model requests, want 5; last: %s", f.Requests(), strings.Join(f.Messages(f.Requests()-1), "\n"))
	}
	n, _ := strconv.Atoi(f.Field(3, "max_tokens"))
	if n < 4500 || n > 5000 {
		t.Errorf("the message's turn has max_tokens %s, want about 4900 (what $0.2 left)", f.Field(3, "max_tokens"))
	}
}
