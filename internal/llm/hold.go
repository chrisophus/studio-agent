package llm

import (
	"sync"
	"time"
	"unicode/utf8"
)

// Hold is how long a try's streamed text and reasoning are kept back from the
// driver, unless the try delivers a complete content block sooner. A try that
// fails within the hold shows nothing, so its retry does not repeat it.
var Hold = 2 * time.Second

// gate holds one try's text and reasoning until the try has proved itself.
type gate struct {
	mu       sync.Mutex
	text     func(string)
	thought  func(string)
	held     []heldDelta
	released bool
	done     bool
	chars    int // characters passed on to the driver
	timer    *time.Timer
}

type heldDelta struct {
	thought bool
	s       string
}

func newGate(ev Events) *gate {
	g := &gate{text: ev.Text, thought: ev.Thought}
	g.timer = time.AfterFunc(Hold, g.release)
	return g
}

// events returns ev with its streaming callbacks going through the gate.
func (g *gate) events(ev Events) Events {
	ev.Text = func(d string) { g.add(false, d) }
	ev.Thought = func(d string) { g.add(true, d) }
	ev.blockDone = g.release
	return ev
}

func (g *gate) pass(thought bool, s string) {
	f := g.text
	if thought {
		f = g.thought
	}
	if f != nil && s != "" {
		g.chars += utf8.RuneCountInString(s)
		f(s)
	}
}

func (g *gate) add(thought bool, s string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done {
		return
	}
	if g.released {
		g.pass(thought, s)
		return
	}
	g.held = append(g.held, heldDelta{thought, s})
}

// release lets the held output go and passes the rest on as it arrives.
func (g *gate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.done || g.released {
		return
	}
	g.released = true
	for _, h := range g.held {
		g.pass(h.thought, h.s)
	}
	g.held = nil
}

// finish ends a try that succeeded: whatever is still held goes out.
func (g *gate) finish() {
	g.timer.Stop()
	g.release()
	g.mu.Lock()
	g.done = true
	g.mu.Unlock()
}

// abort ends a try that failed and returns how many characters the driver had
// already been shown from it.
func (g *gate) abort() int {
	g.timer.Stop()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.done = true
	g.held = nil
	return g.chars
}
