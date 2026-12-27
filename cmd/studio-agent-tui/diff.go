package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	acp "github.com/coder/acp-go-sdk"
)

// The agent compares the work tree before and after each command and sends
// the files that changed, old text and new. They show under the command as a
// diff, cut to diffTail lines unless ctrl+o shows everything.

const (
	// diffTail is how many lines of one command's diffs show unless the user
	// asks for all of them.
	diffTail = 20
	// diffContext is the unchanged lines kept around a change.
	diffContext = 3
	// maxDiffCells bounds the table that matches the changed lines of the two
	// texts; past it they show as all removed, then all added.
	maxDiffCells = 4_000_000
)

// diffLine is a line of a diff: ' ', '-' or '+' and its text, or '@' where
// unchanged lines were left out.
type diffLine struct {
	op   byte
	text string
}

// fileDiff is one changed file, ready to draw. It is worked out once, when
// the update arrives: the conversation is drawn again on every update.
type fileDiff struct {
	path           string
	created, empty bool
	added, removed int
	lines          []diffLine
}

func newFileDiff(d *acp.ToolCallContentDiff) fileDiff {
	f := fileDiff{path: d.Path, created: d.OldText == nil, empty: d.NewText == ""}
	old := ""
	if d.OldText != nil {
		old = *d.OldText
	}
	all := lineDiff(splitLines(old), splitLines(d.NewText))
	// keep marks the changed lines and those near one.
	keep := make([]bool, len(all))
	for i, l := range all {
		switch l.op {
		case '+':
			f.added++
		case '-':
			f.removed++
		default:
			continue
		}
		for j := max(i-diffContext, 0); j <= min(i+diffContext, len(all)-1); j++ {
			keep[j] = true
		}
	}
	for i, l := range all {
		if keep[i] {
			f.lines = append(f.lines, diffLine{l.op, cleanLine(l.text)})
		} else if len(f.lines) > 0 && f.lines[len(f.lines)-1].op != '@' {
			f.lines = append(f.lines, diffLine{op: '@'})
		}
	}
	if n := len(f.lines); n > 0 && f.lines[n-1].op == '@' {
		f.lines = f.lines[:n-1]
	}
	return f
}

// splitLines is text's lines; a last line without its newline differs from
// one with it, and says so.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		return lines[:len(lines)-1]
	}
	lines[len(lines)-1] += " (no newline at the end)"
	return lines
}

// cleanLine makes a file's line safe to draw: tabs as spaces, and no control
// characters, which could move the cursor or change the screen.
func cleanLine(s string) string {
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, s)
}

// lineDiff is the shortest way from a to b, line by line.
func lineDiff(a, b []string) []diffLine {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}
	var out []diffLine
	for _, l := range a[:pre] {
		out = append(out, diffLine{' ', l})
	}
	x, y := a[pre:len(a)-suf], b[pre:len(b)-suf]
	i, j := 0, 0
	if w := len(y) + 1; (len(x)+1)*w <= maxDiffCells {
		// common[i*w+j] is the most lines x[i:] and y[j:] have in common.
		common := make([]int32, (len(x)+1)*w)
		for i := len(x) - 1; i >= 0; i-- {
			for j := len(y) - 1; j >= 0; j-- {
				if x[i] == y[j] {
					common[i*w+j] = common[(i+1)*w+j+1] + 1
				} else {
					common[i*w+j] = max(common[(i+1)*w+j], common[i*w+j+1])
				}
			}
		}
		for i < len(x) && j < len(y) {
			switch {
			case x[i] == y[j]:
				out = append(out, diffLine{' ', x[i]})
				i, j = i+1, j+1
			case common[(i+1)*w+j] >= common[i*w+j+1]:
				out = append(out, diffLine{'-', x[i]})
				i++
			default:
				out = append(out, diffLine{'+', y[j]})
				j++
			}
		}
	}
	for ; i < len(x); i++ {
		out = append(out, diffLine{'-', x[i]})
	}
	for ; j < len(y); j++ {
		out = append(out, diffLine{'+', y[j]})
	}
	for _, l := range a[len(a)-suf:] {
		out = append(out, diffLine{' ', l})
	}
	return out
}

// callDiffs is the diffs among a call's content.
func callDiffs(content []acp.ToolCallContent) []fileDiff {
	var ds []fileDiff
	for _, c := range content {
		if c.Diff != nil {
			ds = append(ds, newFileDiff(c.Diff))
		}
	}
	return ds
}

// renderDiffs draws a call's diffs: every file's name and counts, and the
// changed lines up to diffTail in all, or all of them with ctrl+o.
func (m *model) renderDiffs(ds []fileDiff) []string {
	left := diffTail
	var out []string
	for _, d := range ds {
		name := d.path
		if rel, err := filepath.Rel(m.workDir(), d.path); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			name = rel
		}
		head := "  " + lipgloss.NewStyle().Bold(true).Render(cleanLine(name)) + " " +
			okSty.Render(fmt.Sprintf("+%d", d.added)) + " " + failSty.Render(fmt.Sprintf("-%d", d.removed))
		if d.created {
			head += dim.Render(" new file")
		} else if d.empty {
			head += dim.Render(" now empty or deleted")
		}
		out = append(out, head)
		lines, hidden := d.lines, 0
		if !m.expanded && len(lines) > left {
			lines, hidden = lines[:left], len(lines)-left
		}
		left -= len(lines)
		for _, l := range lines {
			switch l.op {
			case '+':
				out = append(out, okSty.Render("  + "+l.text))
			case '-':
				out = append(out, failSty.Render("  - "+l.text))
			case '@':
				out = append(out, dim.Render("  ⋯"))
			default:
				out = append(out, dim.Render("    "+l.text))
			}
		}
		if hidden > 0 {
			out = append(out, dim.Render(fmt.Sprintf("  … %d more lines of this diff (ctrl+o shows all)", hidden)))
		}
	}
	return out
}
