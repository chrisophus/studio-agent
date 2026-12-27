package acpserver

import (
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The chunks of one model reply carry one messageId, and the next reply another,
// in the same turn and in the next one.
func TestEachReplyHasAMessageID(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "first reply", Commands: []string{"true"}},
		fakellm.Step{Text: "second reply"},
		fakellm.Step{Text: "third reply"})
	conn, rec := connect(t, f)
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	send(t, conn, id, "go")
	send(t, conn, id, "again")

	rec.mu.Lock()
	defer rec.mu.Unlock()
	var ids, texts []string
	for _, u := range rec.updates {
		c := u.AgentMessageChunk
		if c == nil {
			continue
		}
		if c.MessageId == nil || *c.MessageId == "" {
			t.Fatalf("a chunk without a messageId: %q", c.Content.Text.Text)
		}
		if n := len(ids); n == 0 || ids[n-1] != string(*c.MessageId) {
			ids, texts = append(ids, string(*c.MessageId)), append(texts, "")
		}
		texts[len(texts)-1] += c.Content.Text.Text
	}
	if len(texts) != 3 || texts[0] != "first reply" || texts[1] != "second reply" || texts[2] != "third reply" {
		t.Fatalf("messages by id: %q", texts)
	}
	if ids[0] == ids[1] || ids[1] == ids[2] || ids[0] == ids[2] {
		t.Errorf("ids repeat: %q", ids)
	}
}
