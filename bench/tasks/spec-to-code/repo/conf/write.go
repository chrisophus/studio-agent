package conf

import (
	"errors"
	"io"
)

// Write writes d to w in the canonical form of SPEC.md. It returns an error,
// writing nothing, when d cannot be written as a valid conf file.
func Write(w io.Writer, d *Document) error {
	return errors.New("not implemented")
}
