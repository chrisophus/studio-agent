// Package format lays reports out as plain-text tables.
package format

import (
	"bufio"
	"io"
	"strings"
	"unicode/utf8"
)

// Align says on which side of its column a cell sits.
type Align int

// The alignments.
const (
	Left Align = iota
	Right
)

// Column is one column of a table.
type Column struct {
	Title string
	Align Align
}

// Gap is the space between two columns.
const Gap = "  "

// Table collects rows and writes them with every column as wide as its
// widest cell.
type Table struct {
	cols []Column
	rows []row
}

type row struct {
	cells []string
	rule  bool
}

// NewTable starts a table with the given columns.
func NewTable(cols ...Column) *Table {
	return &Table{cols: cols}
}

// Row adds a row. Missing cells are left blank; extra cells are dropped.
func (t *Table) Row(cells ...string) {
	r := make([]string, len(t.cols))
	copy(r, cells)
	t.rows = append(t.rows, row{cells: r})
}

// Rule adds a line of dashes under every column.
func (t *Table) Rule() {
	t.rows = append(t.rows, row{rule: true})
}

// Widths is how wide each column must be to hold its title and cells.
func (t *Table) Widths() []int {
	w := make([]int, len(t.cols))
	for i, c := range t.cols {
		w[i] = Width(c.Title)
	}
	for _, r := range t.rows {
		for i, cell := range r.cells {
			if n := Width(cell); n > w[i] {
				w[i] = n
			}
		}
	}
	return w
}

// Write writes the table: the titles, then the rows. Lines carry no
// trailing spaces.
func (t *Table) Write(w io.Writer) error {
	widths := t.Widths()
	bw := bufio.NewWriter(w)
	titles := make([]string, len(t.cols))
	for i, c := range t.cols {
		titles[i] = c.Title
	}
	t.writeLine(bw, titles, widths)
	for _, r := range t.rows {
		if r.rule {
			dashes := make([]string, len(widths))
			for i, n := range widths {
				dashes[i] = strings.Repeat("-", n)
			}
			t.writeLine(bw, dashes, widths)
			continue
		}
		t.writeLine(bw, r.cells, widths)
	}
	return bw.Flush()
}

func (t *Table) writeLine(w *bufio.Writer, cells []string, widths []int) {
	var b strings.Builder
	for i, cell := range cells {
		if i > 0 {
			b.WriteString(Gap)
		}
		b.WriteString(Pad(cell, widths[i], t.cols[i].Align))
	}
	w.WriteString(strings.TrimRight(b.String(), " "))
	w.WriteByte('\n')
}

// Width is how many characters s takes up.
func Width(s string) int {
	return utf8.RuneCountInString(s)
}

// Pad fills s with spaces to width n, on the right for Left and on the left
// for Right. Strings already n wide or wider are returned as they are.
func Pad(s string, n int, a Align) string {
	fill := n - Width(s)
	if fill <= 0 {
		return s
	}
	if a == Right {
		return strings.Repeat(" ", fill) + s
	}
	return s + strings.Repeat(" ", fill)
}
