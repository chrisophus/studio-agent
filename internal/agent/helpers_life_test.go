package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// A helper started in one turn must still reach the session after that turn
// ends; closing the session is what ends the socket, and the caller is told so.
func TestHelperSocketOutlivesTheTurn(t *testing.T) {
	s := newSession(t, fakellm.New(t, fakellm.Step{Text: "ok"}))
	if _, err := s.Prompt(context.Background(), "hi", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if s.socket == "" {
		t.Fatal("the socket should still be served after the turn")
	}
	res, err := CallHelper(context.Background(), s.socket, HelperRequest{Kind: "about"})
	if err != nil || res.Error != "" {
		t.Fatalf("call after the turn: %v %q", err, res.Error)
	}
	var kinds []string
	for _, e := range readEvents(t, s) {
		if e.Type == "helper_end" {
			kinds = append(kinds, e.Type)
		}
	}
	if len(kinds) != 1 {
		t.Errorf("want one helper_end event, got %d", len(kinds))
	}
	sock := s.socket
	s.Close()
	_, err = CallHelper(context.Background(), sock, HelperRequest{Kind: "about"})
	if err == nil || !strings.Contains(err.Error(), "reaching the agent") {
		t.Errorf("after Close: %v", err)
	}
}
