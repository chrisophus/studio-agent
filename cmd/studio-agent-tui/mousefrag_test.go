package main

import (
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// splitReader hands out its chunks one read at a time, pausing between them,
// as a slow terminal or an ssh link does.
type splitReader struct {
	chunks []string
	i      int
}

func (r *splitReader) Read(p []byte) (int, error) {
	if r.i >= len(r.chunks) {
		time.Sleep(300 * time.Millisecond)
		return 0, io.EOF
	}
	time.Sleep(20 * time.Millisecond)
	n := copy(p, r.chunks[r.i])
	r.i++
	return n, nil
}

// collector records the messages its program receives.
type collector struct {
	mu   *sync.Mutex
	seen *[]string
}

func (c collector) Init() tea.Cmd {
	return tea.Tick(700*time.Millisecond, func(time.Time) tea.Msg { return tea.Quit() })
}
func (c collector) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case tea.KeyMsg:
		c.mu.Lock()
		*c.seen = append(*c.seen, m.String())
		c.mu.Unlock()
	}
	return c, nil
}
func (c collector) View() string { return "" }

// runSplit feeds chunks to a program and returns the keys it received.
func runSplit(t *testing.T, chunks []string, opts ...tea.ProgramOption) string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	p := tea.NewProgram(collector{&mu, &seen}, append([]tea.ProgramOption{tea.WithInput(&splitReader{chunks: chunks}), tea.WithOutput(io.Discard)}, opts...)...)
	_, _ = p.Run()
	mu.Lock()
	defer mu.Unlock()
	return strings.Join(seen, " ")
}

// wheelCut is a wheel report cut in the middle, twice, then a real letter.
var wheelCut = []string{"\x1b[<65;59;4", "7M\x1b", "[<65;57;48M", "x"}

func TestUnfilteredSplitMouseReportLeaks(t *testing.T) {
	if got := runSplit(t, wheelCut); !strings.Contains(got, "<") {
		t.Logf("this bubbletea version does not leak split reports: %q", got)
	}
}

func TestSplitMouseReportsNeverReachTheInputAsText(t *testing.T) {
	g := &mouseGuard{}
	got := runSplit(t, wheelCut, tea.WithFilter(g.filter))
	if strings.Contains(got, "<") || strings.Contains(got, "65") || strings.Contains(got, "esc") {
		t.Errorf("mouse report leaked as keys: %q", got)
	}
	if !strings.Contains(got, "x") {
		t.Errorf("the real key was lost: %q", got)
	}
}

func TestMouseGuardLeavesTypingAlone(t *testing.T) {
	g := &mouseGuard{}
	for _, text := range []string{"<", "a < b", "65;59;47M", "M", "5", "[", "hello"} {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)}
		if got := g.filter(nil, msg); got == nil {
			t.Errorf("typed %q was dropped", text)
		}
	}
	if got := g.filter(nil, tea.KeyMsg{Type: tea.KeyEsc}); got == nil {
		t.Error("esc was dropped with no mouse activity before it")
	}
	// A whole wheel turn does not make the next esc suspect: it must cancel.
	g.filter(nil, tea.MouseMsg{Type: tea.MouseWheelUp})
	if got := g.filter(nil, tea.KeyMsg{Type: tea.KeyEsc}); got == nil {
		t.Error("esc right after a whole wheel turn was dropped")
	}
	// Right after a piece of a cut report an esc is taken for part of it.
	g.filter(nil, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("[<65;59;4"), Alt: false})
	if got := g.filter(nil, tea.KeyMsg{Type: tea.KeyEsc}); got != nil {
		t.Error("esc right after a report piece was kept")
	}
	g.frag = time.Now().Add(-time.Second)
	if got := g.filter(nil, tea.KeyMsg{Type: tea.KeyEsc}); got == nil {
		t.Error("esc a second after the wheel was dropped")
	}
}

// A report cut right after its ESC shows up as a bare esc first; the model
// waits for the rest before it stops the turn.
func TestEscWaitsForACutMouseReport(t *testing.T) {
	m, _ := cfgRig(t, true)
	g := &mouseGuard{}
	m.guard = g
	m.busy = true
	_, cmd := m.key(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd == nil || m.cancelling {
		t.Fatalf("esc stopped the turn at once (cmd=%v cancelling=%v)", cmd != nil, m.cancelling)
	}
	since := time.Now()
	g.frag = since.Add(time.Millisecond) // the rest of the report arrived
	m.Update(escConfirm{since})
	if m.cancelling {
		t.Error("an esc that began a mouse report stopped the turn")
	}
	m.Update(escConfirm{since: since.Add(time.Second)}) // a lone esc
	if !m.cancelling {
		t.Error("a lone esc did not stop the turn")
	}
}

// A focus report (ESC [ I or ESC [ O) whose ESC was read apart from the rest
// does not reach the input as typed text, and typing O or I alone still does.
func TestMouseGuardDropsCutFocusReports(t *testing.T) {
	g := &mouseGuard{}
	for _, text := range []string{"O", "I"} {
		g.filter(nil, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("["), Alt: true})
		if got := g.filter(nil, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)}); got != nil {
			t.Errorf("alt+[ then %q: the %q reached the input", text, text)
		}
	}
	for _, text := range []string{"[O", "[I"} {
		if got := g.filter(nil, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)}); got != nil {
			t.Errorf("%q reached the input", text)
		}
	}
	g2 := &mouseGuard{}
	for _, text := range []string{"O", "I", "5"} {
		if got := g2.filter(nil, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)}); got == nil {
			t.Errorf("typed %q was dropped", text)
		}
	}
}
