// Package conf reads and writes conf files, the small sectioned key/value
// format described in SPEC.md at the root of this repository.
package conf

import "fmt"

// Document is a whole conf file.
type Document struct {
	// Root holds the entries that come before the first section header.
	Root []Entry
	// Sections are in file order.
	Sections []Section
}

// Section is a [name] header and the entries under it.
type Section struct {
	Name    string
	Entries []Entry
}

// Entry is one key = value line.
type Entry struct {
	Key   string
	Value Value
}

// ValueType says which field of a Value is used.
type ValueType int

// The types a value can have.
const (
	String ValueType = iota + 1
	Int
	Bool
	List
)

func (t ValueType) String() string {
	switch t {
	case String:
		return "string"
	case Int:
		return "int"
	case Bool:
		return "bool"
	case List:
		return "list"
	}
	return fmt.Sprintf("ValueType(%d)", int(t))
}

// Value is a typed value. Only the field that matches Type is meaningful.
type Value struct {
	Type ValueType
	Str  string
	Int  int64
	Bool bool
	// List holds the elements of a List value; they are never lists.
	List []Value
}

// Kind is the category of a parse error; SPEC.md says which applies when.
type Kind int

// The kinds of parse error.
const (
	KindHeader Kind = iota + 1
	KindVersion
	KindEncoding
	KindSyntax
	KindKey
	KindValue
	KindEscape
	KindUnterminated
	KindDuplicateKey
	KindDuplicateSection
)

var kindNames = map[Kind]string{
	KindHeader:           "header",
	KindVersion:          "version",
	KindEncoding:         "encoding",
	KindSyntax:           "syntax",
	KindKey:              "key",
	KindValue:            "value",
	KindEscape:           "escape",
	KindUnterminated:     "unterminated string",
	KindDuplicateKey:     "duplicate key",
	KindDuplicateSection: "duplicate section",
}

func (k Kind) String() string {
	if s, ok := kindNames[k]; ok {
		return s
	}
	return fmt.Sprintf("Kind(%d)", int(k))
}

// ParseError is the error Parse returns for input that breaks the format.
type ParseError struct {
	Line int // 1-based
	Kind Kind
	Msg  string
}

func (e *ParseError) Error() string {
	return fmt.Sprintf("line %d: %s: %s", e.Line, e.Kind, e.Msg)
}

// Equal reports whether two values are the same, looking only at the field
// their Type uses.
func (v Value) Equal(o Value) bool {
	if v.Type != o.Type {
		return false
	}
	switch v.Type {
	case String:
		return v.Str == o.Str
	case Int:
		return v.Int == o.Int
	case Bool:
		return v.Bool == o.Bool
	case List:
		if len(v.List) != len(o.List) {
			return false
		}
		for i := range v.List {
			if !v.List[i].Equal(o.List[i]) {
				return false
			}
		}
		return true
	}
	return true
}

// Equal reports whether two documents hold the same sections and entries in
// the same order. A nil slice equals an empty one.
func (d *Document) Equal(o *Document) bool {
	if d == nil || o == nil {
		return d == o
	}
	if !entriesEqual(d.Root, o.Root) || len(d.Sections) != len(o.Sections) {
		return false
	}
	for i, s := range d.Sections {
		if s.Name != o.Sections[i].Name || !entriesEqual(s.Entries, o.Sections[i].Entries) {
			return false
		}
	}
	return true
}

func entriesEqual(a, b []Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key || !a[i].Value.Equal(b[i].Value) {
			return false
		}
	}
	return true
}
