package conf

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const sample = `%conf 1
# the service
name = "web # 1"
port = 8080

[limits]
burst = -3
debug = false
tags = ["a", "b\tc"]
`

func TestParseSample(t *testing.T) {
	d, err := Parse(strings.NewReader(sample))
	if err != nil {
		t.Fatal(err)
	}
	want := &Document{
		Root: []Entry{
			{Key: "name", Value: Value{Type: String, Str: "web # 1"}},
			{Key: "port", Value: Value{Type: Int, Int: 8080}},
		},
		Sections: []Section{{Name: "limits", Entries: []Entry{
			{Key: "burst", Value: Value{Type: Int, Int: -3}},
			{Key: "debug", Value: Value{Type: Bool, Bool: false}},
			{Key: "tags", Value: Value{Type: List, List: []Value{
				{Type: String, Str: "a"},
				{Type: String, Str: "b\tc"},
			}}},
		}}},
	}
	if !d.Equal(want) {
		t.Errorf("Parse = %+v, want %+v", d, want)
	}
}

func TestWriteSample(t *testing.T) {
	d := &Document{
		Root:     []Entry{{Key: "greeting", Value: Value{Type: String, Str: `say "hi"`}}},
		Sections: []Section{{Name: "empty"}},
	}
	var b bytes.Buffer
	if err := Write(&b, d); err != nil {
		t.Fatal(err)
	}
	want := "%conf 1\ngreeting = \"say \\\"hi\\\"\"\n\n[empty]\n"
	if b.String() != want {
		t.Errorf("Write = %q, want %q", b.String(), want)
	}
}

func TestParseDuplicateKey(t *testing.T) {
	_, err := Parse(strings.NewReader("%conf 1\na = 1\n\na = 2\n"))
	var pe *ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("error %v is not a *ParseError", err)
	}
	if pe.Line != 4 || pe.Kind != KindDuplicateKey {
		t.Errorf("got line %d kind %v, want line 4 kind %v", pe.Line, pe.Kind, KindDuplicateKey)
	}
}
