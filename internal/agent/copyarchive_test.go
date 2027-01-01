package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func TestCopyArchiveReadsSnapshotsInOrder(t *testing.T) {
	s := newSession(t, fakellm.New(t))
	if got, err := s.CopyArchive(); len(got) != 0 || err != nil {
		t.Fatalf("copy archive before any edits: %v, %v", got, err)
	}
	write := func(turn int, suffix, text string) {
		t.Helper()
		s.Meta.Turn = turn
		messages := []json.RawMessage{
			s.client.UserMessage(text, nil),
			json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"reply"},{"type":"tool_use","id":"c1","name":"bash","input":{"command":"echo café"}}]}`),
			json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"café\n"}]}`),
		}
		if s.saveConversation(messages, suffix) == "" {
			t.Fatal("could not write test snapshot")
		}
	}
	write(10000, "-compact10", "newest")
	write(9999, "-compact9", "compacted")
	write(9999, "", "edited")
	got, err := s.CopyArchive()
	want := [][]CopyBlock{
		{{Kind: "user", Text: "> edited"}, {Kind: "agent", Text: "reply"}, {Kind: "call", Text: "$ echo café\ncafé", Fold: "output", Command: "$ echo café"}},
		{{Kind: "user", Text: "> compacted"}, {Kind: "agent", Text: "reply"}, {Kind: "call", Text: "$ echo café\ncafé", Fold: "output", Command: "$ echo café"}},
		{{Kind: "user", Text: "> newest"}, {Kind: "agent", Text: "reply"}, {Kind: "call", Text: "$ echo café\ncafé", Fold: "output", Command: "$ echo café"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("copy archive: got %v, %v; want %v", got, err, want)
	}

	outside := filepath.Join(t.TempDir(), "transcript.json")
	if err := os.WriteFile(outside, []byte(`[{"role":"user","content":"must not read"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.Dir, "edits", "10001.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.CopyArchive(); err == nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("copy archive with unsafe snapshot: %v, %v", got, err)
	}
}

func TestCopyArchiveKeepsThinkingSeparateFromNotes(t *testing.T) {
	got := copyBlocks([]llm.Part{
		{Kind: llm.PartThought, Text: "thinking"},
		{Kind: llm.PartNote, Text: "note"},
	})
	want := []CopyBlock{{Kind: "thought", Text: "thinking", Fold: "thinking"}, {Kind: "note", Text: "note"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("copy archive blocks: got %v; want %v", got, want)
	}
}
