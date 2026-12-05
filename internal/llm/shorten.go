package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ShortenResults cuts the bodies of command results, oldest first, to their
// first and last keep bytes, in either wire format. enough is asked after each
// cut with the bytes saved so far and stops the walk when it says yes (nil
// goes on to the end). It returns the new conversation, the index of the first
// message it changed (-1 when none) and the bytes saved. Results are only
// shortened, never removed, so each call keeps its result.
func ShortenResults(messages []json.RawMessage, keep int, enough func(saved int) bool) (out []json.RawMessage, first, saved int) {
	out = append([]json.RawMessage(nil), messages...)
	first = -1
	for i, raw := range out {
		if enough != nil && saved > 0 && enough(saved) {
			break
		}
		var msg map[string]json.RawMessage
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		var role string
		_ = json.Unmarshal(msg["role"], &role)
		n := 0
		switch role {
		case "tool":
			var text string
			if json.Unmarshal(msg["content"], &text) == nil {
				if short, ok := CutMiddle(text, keep); ok {
					n = len(text) - len(short)
					msg["content"] = mustJSON(short)
				}
			}
		case "user":
			var blocks []map[string]json.RawMessage
			if json.Unmarshal(msg["content"], &blocks) != nil {
				break
			}
			for _, b := range blocks {
				var typ, text string
				_ = json.Unmarshal(b["type"], &typ)
				if typ != "tool_result" || json.Unmarshal(b["content"], &text) != nil {
					continue
				}
				if short, ok := CutMiddle(text, keep); ok {
					n += len(text) - len(short)
					b["content"] = mustJSON(short)
				}
			}
			if n > 0 {
				msg["content"] = mustJSON(blocks)
			}
		}
		if n == 0 {
			continue
		}
		out[i] = mustJSON(msg)
		saved += n
		if first < 0 {
			first = i
		}
	}
	return out, first, saved
}

// CutMiddle keeps the first and last keep bytes of text and says how much it
// left out. ok is false when the cut would save little.
func CutMiddle(text string, keep int) (string, bool) {
	if len(text) <= 2*keep+200 {
		return text, false
	}
	head := strings.ToValidUTF8(text[:keep], "")
	tail := text[len(text)-keep:]
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	left := len(text) - len(head) - len(tail)
	return head + fmt.Sprintf("\n[… %d bytes of this result were cut by the framework to make room …]\n", left) + tail, true
}
