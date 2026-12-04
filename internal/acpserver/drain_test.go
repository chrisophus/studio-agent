package acpserver

import "testing"

func TestPendingIDKey(t *testing.T) {
	p := newPending()
	p.seen([]byte(`{"id":1,"method":"a"}`))
	p.seen([]byte(`{"id":1,"method":"b"}`))
	p.answered([]byte(`{"id":1.0,"result":{}}`))
	if len(p.ids) != 1 {
		t.Fatalf("want one pending after one reply, got %v", p.ids)
	}
	p.answered([]byte(`{"id":1e0,"result":{}}`))
	if len(p.ids) != 0 {
		t.Fatalf("want none pending, got %v", p.ids)
	}
}
