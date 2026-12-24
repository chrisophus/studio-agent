package main

import (
	"fmt"
	"os"
	"strings"
	"sync"

	"charm.land/glamour/v2"
	glamouransi "charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
	"charm.land/lipgloss/v2"
	"github.com/AlexanderGrooff/mermaid-ascii/pkg/diagram"
	mermaid "github.com/AlexanderGrooff/mermaid-ascii/pkg/render"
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

var (
	darkOnce sync.Once
	darkBG   = true
)

// darkBackground says whether the terminal's background is dark, asked of the
// terminal once. It is asked before the program starts reading the keyboard
// (see main), because the answer comes in on the same input. Without a
// terminal it is dark.
func darkBackground() bool {
	darkOnce.Do(func() { darkBG = lipgloss.HasDarkBackground(os.Stdin, os.Stdout) })
	return darkBG
}

// mdStyle is glamour's light or dark style, matched to the terminal as the
// rest of the TUI's colours are, without the page margin and blank lines
// around the document, so a reply lines up with everything else on screen.
func mdStyle() glamouransi.StyleConfig {
	cfg := styles.DarkStyleConfig
	if !darkBackground() {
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
	out, err := d.r.Render(drawMermaid(text, width))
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

// fenceOpen reads a line as the opening of a fenced code block: the fence
// character, its length and the info string after it.
func fenceOpen(line string) (ch byte, n int, info string, ok bool) {
	t := strings.TrimRight(line, "\r")
	i := 0
	for i < len(t) && i < 4 && t[i] == ' ' {
		i++
	}
	if i > 3 || i >= len(t) || (t[i] != '`' && t[i] != '~') {
		return 0, 0, "", false
	}
	ch = t[i]
	j := i
	for j < len(t) && t[j] == ch {
		j++
	}
	if j-i < 3 {
		return 0, 0, "", false
	}
	return ch, j - i, strings.TrimSpace(t[j:]), true
}

// fenceCloses reports whether line closes a fence of n ch characters.
func fenceCloses(line string, ch byte, n int) bool {
	t := strings.TrimSpace(line)
	return len(t) >= n && strings.Trim(t, string(ch)) == ""
}

// mermaidDrawn remembers drawn diagrams by source and width, so a streaming
// reply does not draw its closed blocks again on every chunk.
var (
	mermaidMu    sync.Mutex
	mermaidDrawn = map[string]string{}
)

func drawBlock(src string, width int) string {
	key := fmt.Sprintf("%d\x00%s", width, src)
	mermaidMu.Lock()
	out, ok := mermaidDrawn[key]
	mermaidMu.Unlock()
	if ok {
		return out
	}
	drawn, err := mermaidASCII(src, max(width-4, 20))
	if err != nil || strings.TrimSpace(drawn) == "" {
		drawn = ""
	}
	mermaidMu.Lock()
	if len(mermaidDrawn) >= mdMaxCached {
		mermaidDrawn = map[string]string{}
	}
	mermaidDrawn[key] = drawn
	mermaidMu.Unlock()
	return drawn
}

// drawMermaid replaces each closed top-level ```mermaid block in text with the
// diagram drawn in box characters, in a plain code block. A block that does
// not parse or fit the width stays as the source it was; a block still
// streaming in (no closing fence yet) is not touched, and neither is a
// mermaid fence inside another code block.
func drawMermaid(text string, width int) string {
	if !strings.Contains(text, "mermaid") {
		return text
	}
	lines := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		ch, n, info, ok := fenceOpen(lines[i])
		if !ok {
			out = append(out, lines[i])
			continue
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if fenceCloses(lines[j], ch, n) {
				end = j
				break
			}
		}
		if end < 0 {
			out = append(out, lines[i:]...)
			break
		}
		if info == "mermaid" {
			src := strings.ReplaceAll(strings.Join(lines[i+1:end], "\n"), "\r", "")
			if drawn := drawBlock(src, width); drawn != "" {
				out = append(out, "```text", drawn, "```")
				i = end
				continue
			}
		}
		out = append(out, lines[i:end+1]...)
		i = end
	}
	return strings.Join(out, "\n")
}

// mermaidASCII draws one diagram at most width columns wide where it can.
// The library may panic on input it does not expect; that is an error here.
func mermaidASCII(src string, width int) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = "", fmt.Errorf("mermaid: %v", r)
		}
	}()
	cfg := diagram.DefaultConfig()
	cfg.MaxWidth = width
	drawn, err := mermaid.RenderDiagram(src, cfg)
	if err != nil {
		return "", err
	}
	lines := strings.Split(drawn, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	out = strings.Trim(strings.Join(lines, "\n"), "\n")
	// A drawing the terminal would wrap is unreadable: keep the source then.
	for _, l := range lines {
		if lipgloss.Width(l) > width {
			return "", fmt.Errorf("mermaid: the diagram is %d columns wide, over the %d available", lipgloss.Width(l), width)
		}
	}
	return out, nil
}
