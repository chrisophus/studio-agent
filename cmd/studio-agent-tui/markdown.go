package main

import (
	"strings"

	"github.com/charmbracelet/glamour"
	glamouransi "github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
)

// mdRenderer draws the agent's markdown replies. It keeps the glamour
// renderer for the width in use and the text it has already drawn, so a long
// conversation is not drawn again on every streamed chunk.
type mdRenderer struct {
	width int
	r     *glamour.TermRenderer
	done  map[string]string
}

// mdMaxCached bounds the memory of drawn replies; past it the cache starts over.
const mdMaxCached = 400

// mdStyle is glamour's light or dark style, matched to the terminal as the
// rest of the TUI's colours are, without the page margin and blank lines
// around the document, so a reply lines up with everything else on screen.
func mdStyle() glamouransi.StyleConfig {
	cfg := styles.DarkStyleConfig
	if !lipgloss.HasDarkBackground() {
		cfg = styles.LightStyleConfig
	}
	zero := uint(0)
	cfg.Document.Margin = &zero
	cfg.Document.BlockPrefix, cfg.Document.BlockSuffix = "", ""
	cfg.Document.Color = nil
	// Headings are told apart by colour and weight; the "##" that glamour
	// puts before them reads as markdown that did not render.
	for _, h := range []*glamouransi.StyleBlock{&cfg.H2, &cfg.H3, &cfg.H4, &cfg.H5, &cfg.H6} {
		h.Prefix = ""
	}
	return cfg
}

// render draws text as markdown at width. Text it cannot draw comes back as it
// was.
func (d *mdRenderer) render(text string, width int) string {
	if d.r == nil || d.width != width {
		r, err := glamour.NewTermRenderer(glamour.WithStyles(mdStyle()), glamour.WithWordWrap(width))
		if err != nil {
			return text
		}
		d.r, d.width, d.done = r, width, nil
	}
	if out, ok := d.done[text]; ok {
		return out
	}
	out, err := d.r.Render(text)
	if err != nil {
		return text
	}
	out = strings.Trim(out, "\n")
	if d.done == nil || len(d.done) >= mdMaxCached {
		d.done = map[string]string{}
	}
	d.done[text] = out
	return out
}
