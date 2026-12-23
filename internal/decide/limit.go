package decide

import "strings"

// The decision endpoint refuses a request whose input, the questions
// included, is over MaxInputTokens (a 413 question_context_limit). Nothing
// here counts tokens exactly: sizes are estimated at BytesPerToken, and a
// margin is kept.
const (
	// MaxInputTokens is the most input tokens one request may have.
	MaxInputTokens = 32768
	// BytesPerToken is the estimate used to turn bytes into tokens; it is
	// low on purpose (code and logs run near 3), so the estimate errs high.
	BytesPerToken = 3
)

// InputBytes is the most bytes of input text a request with qs may carry and
// stay under MaxInputTokens, the questions' own text counted. A tenth of
// the cap is kept back for the estimate's error.
func InputBytes(qs []Question) int {
	n := MaxInputTokens * BytesPerToken * 9 / 10
	for _, q := range qs {
		n -= len(q.Name) + len(q.Ask) + 64
	}
	return max(n, 0)
}

// Fit returns head followed by body, with the oldest part of body left out
// when the whole is over what a request with qs may carry. Head is kept
// whole unless it alone is too long, then it is cut. body is cut at a line
// start where it can be.
func Fit(head, body string, qs []Question) string {
	room := InputBytes(qs)
	if len(head) > room {
		head = strings.ToValidUTF8(head[:room], "")
	}
	room -= len(head)
	if len(body) <= room {
		return head + body
	}
	const gone = "[the earlier part is left out]\n"
	room = max(room-len(gone), 0)
	tail := body[len(body)-room:]
	if i := strings.Index(tail, "\n"); i >= 0 && i < len(tail)-1 {
		tail = tail[i+1:]
	}
	return head + gone + strings.ToValidUTF8(tail, "")
}

// capText cuts the middle out of text when it is over what qs allow.
func capText(text string, qs []Question) string {
	room := InputBytes(qs)
	if len(text) <= room {
		return text
	}
	const gone = "\n[the middle is left out]\n"
	half := max(room-len(gone), 0) / 2
	return strings.ToValidUTF8(text[:half], "") + gone + strings.ToValidUTF8(text[len(text)-half:], "")
}
