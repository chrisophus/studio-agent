package acpserver

import (
	"context"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// After two replies a client gets the user's likely next message; before,
// and while a prompt runs, it gets none and is told why.
func TestSuggestMethod(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"}, fakellm.Step{Text: "try it out"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	prompt := func() {
		if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
			t.Fatal(err)
		}
	}
	prompt()
	raw, err := conn.CallExtension(context.Background(), SuggestMethod, map[string]any{"sessionId": id})
	if err != nil || !strings.Contains(string(raw), `"skipped":"too early"`) {
		t.Fatalf("after one reply: %s %v", raw, err)
	}
	prompt()
	raw, err = conn.CallExtension(context.Background(), SuggestMethod, map[string]any{"sessionId": id})
	if err != nil || !strings.Contains(string(raw), `"text":"try it out"`) {
		t.Fatalf("after two: %s %v", raw, err)
	}
}

func TestSuggestSkippedWhileBusy(t *testing.T) {
	conn, id, done := startBusy(t)
	raw, err := conn.CallExtension(context.Background(), SuggestMethod, map[string]any{"sessionId": id})
	if err != nil || !strings.Contains(string(raw), `"skipped":"busy"`) {
		t.Errorf("suggest on a busy session: %s %v", raw, err)
	}
	if _, err := conn.CloseSession(context.Background(), acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
}

// A prompt that starts while a suggestion is on its way cancels it.
func TestPromptCancelsSuggestion(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"},
		fakellm.Step{Text: "too late", Delay: 30 * time.Second}, fakellm.Step{Text: "three"})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	prompt := func() {
		if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
			t.Fatal(err)
		}
	}
	prompt()
	prompt()
	errc := make(chan error, 1)
	go func() {
		_, err := conn.CallExtension(context.Background(), SuggestMethod, map[string]any{"sessionId": id})
		errc <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); f.Requests() < 3; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the suggestion was not sent")
		}
	}
	start := time.Now()
	prompt()
	select {
	case err := <-errc:
		if err == nil {
			t.Error("the cancelled suggestion succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the suggestion still runs")
	}
	if time.Since(start) > 10*time.Second {
		t.Error("the prompt waited for the suggestion")
	}
}

func TestRecapMethod(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "Working on X; next, Y."})
	conn, _, _ := confirmSetup(t, f, nil, choose(optReject))
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	raw, err := conn.CallExtension(context.Background(), RecapMethod, map[string]any{"sessionId": id})
	if err != nil || !strings.Contains(string(raw), `"skipped":"too early"`) {
		t.Fatalf("before a reply: %s %v", raw, err)
	}
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
		t.Fatal(err)
	}
	raw, err = conn.CallExtension(context.Background(), RecapMethod, map[string]any{"sessionId": id, "force": true})
	if err != nil || !strings.Contains(string(raw), `"text":"Working on X; next, Y."`) {
		t.Fatalf("recap: %s %v", raw, err)
	}
}
