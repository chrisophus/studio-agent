// Package journal reads plain-text journal files into transactions. See the
// README for the format.
package journal

import (
	"bufio"
	"io"
	"strings"

	"example.com/ledger/internal/model"
)

// Parse reads a whole journal. Every transaction it returns is complete:
// elided amounts are filled in and the postings add up to zero.
func Parse(r io.Reader) ([]model.Transaction, error) {
	var (
		txns []model.Transaction
		cur  *model.Transaction
		n    int
	)
	flush := func() error {
		if cur == nil {
			return nil
		}
		t := *cur
		cur = nil
		if err := t.Complete(); err != nil {
			return &Error{Line: t.Line, Msg: err.Error()}
		}
		txns = append(txns, t)
		return nil
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		n++
		line := strings.TrimRight(sc.Text(), " \t\r")
		switch {
		case line == "":
			if err := flush(); err != nil {
				return nil, err
			}
		case line[0] == ';' || line[0] == '#':
			// A comment line.
		case line[0] == ' ' || line[0] == '\t':
			body := strings.TrimLeft(line, " \t")
			if body[0] == ';' {
				continue // a comment inside a transaction
			}
			if cur == nil {
				return nil, errorf(n, "posting outside a transaction")
			}
			p, err := parsePosting(body)
			if err != nil {
				return nil, errorf(n, "%v", err)
			}
			p.Line = n
			cur.Postings = append(cur.Postings, p)
		default:
			if err := flush(); err != nil {
				return nil, err
			}
			t, err := parseHeader(line)
			if err != nil {
				return nil, errorf(n, "%v", err)
			}
			t.Line = n
			cur = &t
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return txns, nil
}
