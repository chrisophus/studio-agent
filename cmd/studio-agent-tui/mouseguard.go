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
// be told from the real key by itself. It is dropped when it follows a piece of
// a cut report by less than guardWindow; and one that comes first is kept, but
// the model waits escDelay before acting on it and drops it if a piece came in
// between (see model.escConfirm). Whole mouse events do not count, so esc right
// after scrolling still cancels. A real alt+[ is dropped.
type mouseGuard struct {
	last    time.Time // the latest mouse event or piece of one
	frag    time.Time // the latest piece of a cut report
	pending bool      // the report began and its end has not come
}

const guardWindow = 250 * time.Millisecond

var (
	// A piece that begins a report, or a whole one (or several).
	reportStart = regexp.MustCompile(`^(\[<[0-9;]*[Mm]?|(\[<[0-9]+;[0-9]+;[0-9]+[Mm])+)$`)
	// A piece that continues a report whose start was seen.
	reportRest = regexp.MustCompile(`^(<?[0-9;]*[Mm]?|[IO])$`)
	// A focus report (ESC [ I, ESC [ O) whose ESC was read apart from the rest.
	focusRest = regexp.MustCompile(`^\[[IO]$`)
	reportEnd = regexp.MustCompile(`[MmIO]$`)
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
		case k.Type == tea.KeyEsc && now.Sub(g.frag) < guardWindow:
			return nil
		case k.Type == tea.KeyRunes && k.Alt && text == "[":
			g.last, g.frag, g.pending = now, now, true
			return nil
		case k.Type == tea.KeyRunes && !k.Paste && focusRest.MatchString(text):
			g.last, g.frag, g.pending = now, now, false
			return nil
		case k.Type == tea.KeyRunes && !k.Paste && (reportStart.MatchString(text) || g.pending && reportRest.MatchString(text) && text != ""):
			g.last, g.frag = now, now
			g.pending = !reportEnd.MatchString(text)
			return nil
		}
	}
	return msg
}
