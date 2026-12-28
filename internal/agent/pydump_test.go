package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pythonDump rewrites the transcript of dir the way Python's json.dump does
// (no HTML escaping, non-ASCII as \uXXXX, surrogate pairs above the BMP), after
// edit changes the decoded messages, if it is not nil. It is done in Go so the
// test runs without python3. Every feature that keeps something derived from
// the transcript (the fork mark; the ledger and compaction markers keep
// none today) should be tested through it, because a byte comparison or hash
// of a message passes with what Go writes and fails after this.
func pythonDump(t *testing.T, dir string, edit func([]map[string]any)) {
	t.Helper()
	p := filepath.Join(dir, "transcript.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m []map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(m)
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for _, r := range strings.TrimSpace(buf.String()) {
		switch {
		case r < 0x80:
			out.WriteRune(r)
		case r >= 0x10000:
			r -= 0x10000
			fmt.Fprintf(&out, "\\u%04x\\u%04x", 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			fmt.Fprintf(&out, "\\u%04x", r)
		}
	}
	if err := os.WriteFile(p, []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}
