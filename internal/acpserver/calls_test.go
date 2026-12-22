package acpserver

import (
	"testing"
	"time"
)

// A call that ended while a sibling still runs is told of as finished, until
// the turn has saved it.
func TestOpenCallsKeepEndedUntilSaved(t *testing.T) {
	var o openCalls
	o.begin("s", "a", "true", 5)
	o.begin("s", "b", "sleep 9", 5)
	o.end("s", "a", "done", 0, time.Second, false)

	us := o.updates("s")
	if len(us) != 3 { // a start, a end, b start
		t.Fatalf("got %d updates, want 3", len(us))
	}
	if us[1].ToolCallUpdate == nil {
		t.Fatalf("second update is not the end of a: %+v", us[1])
	}

	o.forget("s", map[string]bool{"a": true})
	if us := o.updates("s"); len(us) != 1 {
		t.Fatalf("after a is saved got %d updates, want 1", len(us))
	}
	o.clear("s")
	if us := o.updates("s"); len(us) != 0 {
		t.Fatalf("after the turn got %d updates, want 0", len(us))
	}
}
