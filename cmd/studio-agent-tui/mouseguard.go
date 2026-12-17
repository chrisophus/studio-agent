package main

import (
	"regexp"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// A terminal reports a wheel turn as ESC [ < 65 ; col ; row M. Bubbletea reads
// that whole, but when a read ends inside it (over ssh, in tmux, or on a slow
// terminal) it takes the break for the end of the input and turns the pieces
// into keys: an alt+[ or esc, then the rest as typed text, which ends up in
// the message box. mouseGuard is a program filter that drops those pieces.
//
// A bare esc comes first when the break falls right after the ESC, and cannot
// be told from the real key by itself: it is dropped when it follows mouse
// activity by less than guardWindow. A real esc pressed right after scrolling
// is lost.
type mouseGuard struct {
	last    time.Time // the latest mouse event or piece of one
	pending bool      // the report began and its end has not come
}

const guardWindow = 250 * time.Millisecond

var (
	// A piece that begins a report, or a whole one (or several).
	reportStart = regexp.MustCompile(`^(\[<[0-9;]*[Mm]?|(\[<[0-9]+;[0-9]+;[0-9]+[Mm])+)$`)
	// A piece that continues a report whose start was seen.
	reportRest = regexp.MustCompile(`^<?[0-9;]*[Mm]?$`)
	reportEnd  = regexp.MustCompile(`[Mm]$`)
)

func (g *mouseGuard) filter(_ tea.Model, msg tea.Msg) tea.Msg {
	now := time.Now()
	if now.Sub(g.last) > guardWindow {
		g.pending = false
	}
	switch k := msg.(type) {
	case tea.MouseMsg:
		g.last = now
	case tea.KeyMsg:
		text := string(k.Runes)
		switch {
		case k.Type == tea.KeyEsc && now.Sub(g.last) < guardWindow:
			return nil
		case k.Type == tea.KeyRunes && k.Alt && text == "[":
			g.last, g.pending = now, true
			return nil
		case k.Type == tea.KeyRunes && !k.Paste && (reportStart.MatchString(text) || g.pending && reportRest.MatchString(text) && text != ""):
			g.last = now
			g.pending = !reportEnd.MatchString(text)
			return nil
		}
	}
	return msg
}
