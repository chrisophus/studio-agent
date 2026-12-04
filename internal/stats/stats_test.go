package stats

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEditPayoffCountsTheResultsThatFollowed checks the payoff of an edit
// whose turn's command results made the first call after it larger than the
// call before it, and that an unsettled edit leaves the payoff alone.
func TestEditPayoffCountsTheResultsThatFollowed(t *testing.T) {
	dir := t.TempDir()
	events := []string{
		`{"type":"model","usage":{"in":10,"cache_read":900,"cache_write":40,"out":50}}`,
		// The edit cut the context; 400 tokens of results followed it.
		`{"type":"model","usage":{"in":0,"cache_read":700,"cache_write":450,"out":50}}`,
		`{"type":"edit","outcome":"adopted","context_before":1000,"context_after":1200,"results_tokens":400,"price_cache_write":5,"price_cache_read":0.5}`,
		`{"type":"model","usage":{"in":0,"cache_read":1200,"cache_write":30,"out":20}}`,
		`{"type":"edit","outcome":"unsettled","context_before":1250}`,
		`{"type":"model","error":"502"}`,
		`{"type":"model","usage":{"in":0,"cache_read":1230,"cache_write":30,"out":20}}`,
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"id":"s"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(events, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Without the edit the call after it would have read 1000+400 tokens; it
	// read 1200-50. Of its 450 written tokens, 400 were the results.
	cost, saved := 50*(5-0.5)/1e6, 250*2*0.5/1e6
	if r.TokensRemoved == nil || *r.TokensRemoved != 250 || math.Abs(*r.EditCost-cost) > 1e-12 ||
		math.Abs(*r.EditSaved-saved) > 1e-12 || *r.EditsAdopted != 1 || len(r.Edits) != 1 || r.Edits[0].LaterCalls != 2 {
		t.Errorf("row: %+v, edits %+v", r, r.Edits)
	}
}
