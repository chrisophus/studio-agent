package acpserver

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// busyExceptions are the functions that may assign s.busy[id] = true without
// beginWork, and why. Work the driver asked for that waits on a model or a
// command must use beginWork, so that session/cancel, a close and a delete
// stop it (docs/design.md, "Work that holds the busy flag").
var busyExceptions = map[string]string{
	"Prompt":      "a turn registers its cancel with promptContext under the same lock",
	"SubStart":    "a sub-agent turn registers its cancel in the same critical section",
	"idle":        "waits for the running prompt to end, then holds the session briefly",
	"loadSession": "holds the session only to read it; no model call, no command",
	"deliver":     "appends a message to the conversation; no model call",
	"undo":        "restores files with a context that is not cancelled, so a cancel never leaves it half done",
}

// TestBusyIsOnlySetByBeginWork fails when a function outside beginWork and
// the list above assigns s.busy[...] = true.
func TestBusyIsOnlySetByBeginWork(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || as.Tok != token.ASSIGN || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
					return true
				}
				ix, ok := as.Lhs[0].(*ast.IndexExpr)
				if !ok {
					return true
				}
				sel, ok := ix.X.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "busy" {
					return true
				}
				if v, ok := as.Rhs[0].(*ast.Ident); !ok || v.Name != "true" {
					return true
				}
				if fn.Name.Name == "beginWork" {
					return true
				}
				seen[fn.Name.Name] = true
				if _, ok := busyExceptions[fn.Name.Name]; !ok {
					t.Errorf("%s: %s sets busy without beginWork; use beginWork so session/cancel, close and delete stop it, or list it in busyExceptions with the reason", fset.Position(as.Pos()), fn.Name.Name)
				}
				return true
			})
		}
	}
	for name := range busyExceptions {
		if !seen[name] {
			t.Errorf("busyExceptions lists %s, which no longer sets busy outside beginWork: remove it", name)
		}
	}
}

// startJoin forks a session and starts a join whose model call hangs.
func startJoin(t *testing.T) (conn *acp.ClientSideConnection, fk, parent acp.SessionId, f *fakellm.Model, done chan error) {
	t.Helper()
	f = fakellm.New(t,
		fakellm.Step{Text: "the parent answers"},
		fakellm.Step{Text: "the fork found the cause"},
		fakellm.Step{Text: "never", Delay: time.Hour},
	).Then(fakellm.Step{Text: "ok"})
	conn, _ = connect(t, f)
	parent = newSession(t, conn, t.TempDir(), nil).SessionId
	send(t, conn, parent, "main work")
	fk = fork(t, conn, parent).SessionId
	send(t, conn, fk, "why does it fail?")
	done = make(chan error, 1)
	go func() {
		_, err := join(t, conn, map[string]any{"sessionId": fk, "parentSessionId": parent})
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); f.Requests() < 3; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("join never called the model")
		}
	}
	return conn, fk, parent, f, done
}

func TestCancelStopsAJoin(t *testing.T) {
	conn, fk, parent, _, done := startJoin(t)
	before, beforeParent := messageCount(t, conn, fk), messageCount(t, conn, parent)
	if err := conn.Cancel(context.Background(), acp.CancelNotification{SessionId: fk}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("a cancelled join succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("join still running 10s after session/cancel")
	}
	if got := messageCount(t, conn, fk); got != before {
		t.Errorf("the fork's transcript changed: %s, was %s", got, before)
	}
	if got := messageCount(t, conn, parent); got != beforeParent {
		t.Errorf("the parent's transcript changed: %s, was %s", got, beforeParent)
	}
	send(t, conn, fk, "again")
}

func TestCloseEndsAJoin(t *testing.T) {
	conn, fk, parent, _, done := startJoin(t)
	beforeParent := messageCount(t, conn, parent)
	closed := make(chan error, 1)
	go func() {
		_, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: fk})
		closed <- err
	}()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("close waited for the model call")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("join still running after close")
	}
	if got := messageCount(t, conn, parent); got != beforeParent {
		t.Errorf("the parent's transcript changed: %s, was %s", got, beforeParent)
	}
}

// startTrim starts a model change whose trim hangs on the model call.
func startTrim(t *testing.T) (conn *acp.ClientSideConnection, id acp.SessionId, done chan error) {
	t.Helper()
	var steps []fakellm.Step
	for range 8 {
		steps = append(steps, fakellm.Step{Text: "ok", Usage: &fakellm.Usage{In: 30000, Out: 20}})
	}
	steps = append(steps, fakellm.Step{Text: "never", Delay: time.Hour})
	strong := fakellm.New(t, steps...).Then(fakellm.Step{Text: "ok"})
	cheap := fakellm.New(t)
	conn, _ = connectWith(t, optionsConfig(t, strong, cheap))
	id = newSession(t, conn, t.TempDir(), nil).SessionId
	for range 8 {
		runPrompt(t, conn, id)
	}
	done = make(chan error, 1)
	go func() {
		_, err := setOption(conn, id, "model", "cheap")
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); strong.Requests() < 9; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the trim never called the model")
		}
	}
	return conn, id, done
}

func TestCancelStopsATrim(t *testing.T) {
	conn, id, done := startTrim(t)
	before := messageCount(t, conn, id)
	if err := conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Error("a cancelled model change succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("trim still running 10s after session/cancel")
	}
	if got := messageCount(t, conn, id); got != before {
		t.Errorf("transcript changed: %s, was %s", got, before)
	}
	// The session stayed on its model and takes a prompt.
	data, err := os.ReadFile(filepath.Join(os.Getenv("STUDIO_AGENT_HOME"), "sessions", string(id), "meta.json"))
	if err != nil || !strings.Contains(string(data), `"tier": "strong"`) && !strings.Contains(string(data), `"tier":"strong"`) {
		t.Errorf("meta after a cancelled model change: %s, %v", data, err)
	}
	runPrompt(t, conn, id)
}

func TestCloseEndsATrim(t *testing.T) {
	conn, id, done := startTrim(t)
	closed := make(chan error, 1)
	go func() {
		_, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id})
		closed <- err
	}()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("close waited for the model call")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("trim still running after close")
	}
}
