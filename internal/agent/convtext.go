package agent

import (
	"encoding/json"
	"fmt"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// entryTextMax is the most bytes of a user or agent message one entry shows.
const entryTextMax = 3000

// conversationEntries lays the whole conversation out as text entries for a
// decision question.
func (s *Session) conversationEntries(notes bool, resultBytes int) []string {
	return s.entriesOf(s.messages, notes, resultBytes)
}

// entriesOf lays messages out as text entries, one per part: user prompts,
// the agent's replies, its commands and their results, each result cut to
// resultBytes. Framework notes are left out unless notes is set.
func (s *Session) entriesOf(messages []json.RawMessage, notes bool, resultBytes int) []string {
	var out []string
	for _, p := range s.client.History(messages) {
		switch p.Kind {
		case llm.PartUser:
			out = append(out, "USER: "+cut(p.Text, entryTextMax)+"\n\n")
		case llm.PartNote:
			if t := withoutFooter(p.Text); notes && t != "" {
				out = append(out, "FRAMEWORK NOTE: "+cut(t, entryTextMax)+"\n\n")
			}
		case llm.PartText:
			out = append(out, "ASSISTANT: "+cut(p.Text, entryTextMax)+"\n\n")
		case llm.PartCall:
			out = append(out, "COMMAND: "+cut(p.Call.Command, 1000)+"\n\n")
		case llm.PartResult:
			t := withoutFooter(p.Text)
			short, _ := llm.CutMiddle(t, resultBytes/2)
			out = append(out, fmt.Sprintf("RESULT (%d bytes): %s\n\n", len(t), short))
		}
	}
	return out
}

// newestEntries returns the newest of the entries, in their order, that fit
// in room bytes. The latest entry is kept even when it alone is over.
func newestEntries(entries []string, room int) []string {
	n, i := 0, len(entries)
	for i > 0 && (n+len(entries[i-1]) <= room || i == len(entries)) {
		i--
		n += len(entries[i])
	}
	return entries[i:]
}
