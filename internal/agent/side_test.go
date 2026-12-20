package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func TestForkSavedRefusesAConversationThatEndsMidCall(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo hi"}}, fakellm.Step{Text: "done"}, fakellm.Step{Text: "on the fork"})
	s := newSession(t, f)
	if _, err := s.Prompt(context.Background(), "first", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	fork, err := ForkSaved(s.cfg, s)
	if err != nil {
		t.Fatal(err)
	}
	if fork.Meta.ForkedFrom != s.Meta.ID || fork.Meta.ForkedAt != 4 || fork.Meta.ForkedMark == "" {
		t.Errorf("fork meta = %+v", fork.Meta)
	}
	if at, known := fork.forkPoint(); at != 4 || !known {
		t.Errorf("fork point = %d, %v", at, known)
	}
	// The same conversation cut after the reply that calls the command.
	whole := s.saved
	s.messages = s.messages[:2]
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := ForkSaved(s.cfg, s); !errors.Is(err, ErrMidCall) {
		t.Errorf("a fork from a conversation that ends with a call: %v", err)
	}
	s.saved = whole

	// The fork point is found again after the messages before it moved, and
	// is unknown once the marked message is gone.
	if _, err := fork.Prompt(context.Background(), "side", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	fork.messages = fork.messages[1:]
	if at, known := fork.forkPoint(); at != 3 || !known {
		t.Errorf("fork point after a cut = %d, %v", at, known)
	}
	fork.messages = fork.messages[3:]
	if _, known := fork.forkPoint(); known {
		t.Error("the fork point is known without its message")
	}
	if strings.Contains(string(fork.messages[0]), "first") {
		t.Errorf("unexpected messages: %s", fork.messages)
	}
}
