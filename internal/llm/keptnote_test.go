package llm

import (
	"strings"
	"testing"
)

func TestKeyErrorKeptNote(t *testing.T) {
	t.Setenv("OTHER_KEY", "sekrit-value")
	t.Setenv("MISSING_KEY", "")
	m := Model{KeyEnv: "MISSING_KEY", Model: "m"}
	_, plain := m.Key()
	if plain == nil || plain.Error() != "MISSING_KEY is not set (the key for model m)" {
		t.Fatalf("plain error: %v", plain)
	}
	SetKeptNote("this agent (pid 7) is kept")
	t.Cleanup(func() { SetKeptNote("") })
	_, err := m.Key()
	if err == nil || !strings.Contains(err.Error(), "this agent (pid 7) is kept") || strings.Contains(err.Error(), "sekrit-value") {
		t.Fatalf("noted error: %v", err)
	}
}
