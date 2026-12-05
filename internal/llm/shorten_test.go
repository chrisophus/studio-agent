package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestShortenResultsBothFormats(t *testing.T) {
	big := strings.Repeat("x", 10000)
	bigJSON, _ := json.Marshal(big)
	messages := raw(
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":`+string(bigJSON)+`}]}`,
		`{"role":"tool","tool_call_id":"b","content":`+string(bigJSON)+`}`,
		`{"role":"tool","tool_call_id":"c","content":"short"}`,
	)
	out, first, saved := ShortenResults(messages, 100, nil)
	if first != 0 || saved < 2*9000 {
		t.Fatalf("first=%d saved=%d", first, saved)
	}
	if len(out) != 3 || string(out[2]) != string(messages[2]) {
		t.Fatalf("short result changed or messages lost: %s", out[2])
	}
	for _, i := range []int{0, 1} {
		if len(out[i]) >= len(messages[i])/2 || !strings.Contains(string(out[i]), "cut by the framework") {
			t.Errorf("message %d not shortened: %d bytes", i, len(out[i]))
		}
	}
	// enough stops the walk after the first cut.
	out, _, _ = ShortenResults(messages, 100, func(int) bool { return true })
	if string(out[1]) != string(messages[1]) {
		t.Errorf("walk did not stop")
	}
	// Nothing long enough: nothing changes.
	if _, first, _ := ShortenResults(messages[2:], 100, nil); first != -1 {
		t.Errorf("first = %d, want -1", first)
	}
}

func TestCutMiddleKeepsEnds(t *testing.T) {
	text := "HEAD" + strings.Repeat("-", 5000) + "TAIL"
	got, ok := CutMiddle(text, 10)
	if !ok || !strings.HasPrefix(got, "HEAD") || !strings.HasSuffix(got, "TAIL") {
		t.Fatalf("got %q ok=%v", got, ok)
	}
	if _, ok := CutMiddle("small", 10); ok {
		t.Errorf("small text was cut")
	}
}
