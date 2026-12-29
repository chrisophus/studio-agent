package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// -yolo turns the confirm gate off for the first session and those of /clear,
// and says so in each; without it both sessions ask.
func TestYolo(t *testing.T) {
	for _, c := range []struct {
		yolo bool
		want string
	}{{false, `"destructive"`}, {true, `"off"`}} {
		f := &cfgAgent{offer: true, model: "strong", effort: "high"}
		m := newModel(f, options{cwd: "/work", yolo: c.yolo})
		m.Update(tea.WindowSizeMsg{Width: 200, Height: 30})
		m.Update(m.connect()())
		for i := range 2 {
			if i == 1 {
				runLine(m, "/clear")
			}
			if len(f.news) != i+1 {
				t.Fatalf("yolo %v: %d new sessions, want %d", c.yolo, len(f.news), i+1)
			}
			meta := f.news[i].Meta
			if got := string(meta["confirm"]); got != c.want {
				t.Errorf("yolo %v, session %d: confirm = %s, want %s", c.yolo, i, got, c.want)
			}
			if got := string(meta["mode"]); got != `"interactive"` {
				t.Errorf("yolo %v, session %d: mode = %s", c.yolo, i, got)
			}
			if got := strings.Contains(text(m, &m.tr), "every command runs without asking"); got != c.yolo {
				t.Errorf("yolo %v, session %d: note shown = %v", c.yolo, i, got)
			}
		}
	}
}
