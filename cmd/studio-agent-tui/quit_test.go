package main

import (
	"testing"
	"time"
)

func TestAwaitLeft(t *testing.T) {
	note := leftNote{viewers: 1, pid: 42}
	get := func() leftNote { return note }
	never := make(chan struct{})
	closed := func() chan struct{} { c := make(chan struct{}); close(c); return c }

	t.Run("the note arrives", func(t *testing.T) {
		still, settled := awaitLeft(closed(), get, never, time.Second, time.Second)
		if !settled || still.pid != 42 {
			t.Fatalf("got %+v settled=%v", still, settled)
		}
	})
	t.Run("a stopped note leaves nothing running", func(t *testing.T) {
		stopped := func() leftNote { return leftNote{stopped: true, pid: 42} }
		still, settled := awaitLeft(closed(), stopped, never, time.Second, time.Second)
		if !settled || still.pid != 0 {
			t.Fatalf("got %+v settled=%v", still, settled)
		}
	})
	t.Run("the connection ends first, the note comes late", func(t *testing.T) {
		left := make(chan struct{})
		go func() { time.Sleep(50 * time.Millisecond); close(left) }()
		still, settled := awaitLeft(left, get, closed(), 2*time.Second, time.Minute)
		if !settled || still.pid != 42 {
			t.Fatalf("got %+v settled=%v", still, settled)
		}
	})
	t.Run("the connection ends and no note comes", func(t *testing.T) {
		start := time.Now()
		still, settled := awaitLeft(never, get, closed(), 50*time.Millisecond, time.Minute)
		if !settled || still.pid != 0 {
			t.Fatalf("got %+v settled=%v", still, settled)
		}
		if time.Since(start) < 40*time.Millisecond {
			t.Fatal("it did not wait for a late note")
		}
	})
	t.Run("neither happens", func(t *testing.T) {
		still, settled := awaitLeft(never, get, never, time.Second, 50*time.Millisecond)
		if settled || still.pid != 0 {
			t.Fatalf("got %+v settled=%v", still, settled)
		}
	})
}

func TestFateOfChild(t *testing.T) {
	const pid = 7
	cases := []struct {
		name    string
		kept    int
		still   leftNote
		settled bool
		want    childFate
	}{
		{"agent child, kept", pid, leftNote{}, true, childRelease},
		{"agent child serving others", 0, leftNote{pid: pid, viewers: 1}, true, childRelease},
		{"agent child stopped", 0, leftNote{}, true, childWait},
		{"adapter child of another agent", 0, leftNote{pid: 99, viewers: 1}, true, childWait},
		{"connection ended, no note", 0, leftNote{}, true, childWait},
		{"nothing known", 0, leftNote{}, false, childRelease},
	}
	for _, c := range cases {
		if got := fateOfChild(c.kept, c.still, c.settled, pid); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
