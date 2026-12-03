package conf

import (
	"errors"
	"io"
)

// Parse reads a conf file. Input that breaks the format gives a *ParseError
// (see SPEC.md); errors from r are returned as they are.
func Parse(r io.Reader) (*Document, error) {
	return nil, errors.New("not implemented")
}
