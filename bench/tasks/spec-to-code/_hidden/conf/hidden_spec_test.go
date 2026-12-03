package conf

import (
	"bytes"
	"errors"
	"math"
	"math/rand"
	"strings"
	"testing"
)

// The tests in this file are the benchmark's hidden checks of SPEC.md.

func hS(s string) Value   { return Value{Type: String, Str: s} }
func hI(n int64) Value    { return Value{Type: Int, Int: n} }
func hB(b bool) Value     { return Value{Type: Bool, Bool: b} }
func hL(v ...Value) Value { return Value{Type: List, List: v} }

func hiddenValueEqual(a, b Value) bool {
	if a.Type != b.Type {
		return false
	}
	switch a.Type {
	case String:
		return a.Str == b.Str
	case Int:
		return a.Int == b.Int
	case Bool:
		return a.Bool == b.Bool
	case List:
		if len(a.List) != len(b.List) {
			return false
		}
		for i := range a.List {
			if !hiddenValueEqual(a.List[i], b.List[i]) {
				return false
			}
		}
		return true
	}
	return false
}

func hiddenEntriesEqual(a, b []Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key || !hiddenValueEqual(a[i].Value, b[i].Value) {
			return false
		}
	}
	return true
}

func hiddenDocEqual(a, b *Document) bool {
	if a == nil || b == nil {
		return a == b
	}
	if !hiddenEntriesEqual(a.Root, b.Root) || len(a.Sections) != len(b.Sections) {
		return false
	}
	for i := range a.Sections {
		if a.Sections[i].Name != b.Sections[i].Name || !hiddenEntriesEqual(a.Sections[i].Entries, b.Sections[i].Entries) {
			return false
		}
	}
	return true
}

func hiddenWrite(t *testing.T, d *Document) string {
	t.Helper()
	var b bytes.Buffer
	if err := Write(&b, d); err != nil {
		t.Fatalf("Write(%#v): %v", d, err)
	}
	return b.String()
}

func TestHiddenValid(t *testing.T) {
	cases := []struct {
		in   string
		want *Document
	}{
		{"%conf 1", &Document{}},
		{"%conf 1\n", &Document{}},
		{"%conf 1\n\n   \n\t\n# only comments\n   # indented # comment\n", &Document{}},
		{"%conf 1\n  \t key\t=\t\"v\"  # c\n", &Document{Root: []Entry{{"key", hS("v")}}}},
		{"%conf 1\na=1#c\nb=\"x\"#c\nc=[1]#c\n", &Document{Root: []Entry{{"a", hI(1)}, {"b", hS("x")}, {"c", hL(hI(1))}}}},
		{"%conf 1\na = \"x # y = z [w]\" # real comment\n", &Document{Root: []Entry{{"a", hS("x # y = z [w]")}}}},
		{"%conf 1\na = \"\"\nb = \"  pad  \"\n", &Document{Root: []Entry{{"a", hS("")}, {"b", hS("  pad  ")}}}},
		{`%conf 1
e = "\"\\\n\t\r\u{41}\u{1F600}\u{0}\u{e9}\u{00000A}\u{10FFFF}"
`, &Document{Root: []Entry{{"e", hS("\"\\\n\t\rA\U0001F600\x00é\n\U0010FFFF")}}}},
		{"%conf 1\nt = \"a\tb\"\nu = \"héllo 世界 😀\u2028\"\n", &Document{Root: []Entry{{"t", hS("a\tb")}, {"u", hS("héllo 世界 😀\u2028")}}}},
		{"%conf 1\na = 0\nb = -5\nc = 9223372036854775807\nd = -9223372036854775808\ne = true\nf = false\n",
			&Document{Root: []Entry{{"a", hI(0)}, {"b", hI(-5)}, {"c", hI(math.MaxInt64)}, {"d", hI(math.MinInt64)}, {"e", hB(true)}, {"f", hB(false)}}}},
		{"%conf 1\na = []\nb = [ ]\nc = [ 1 ,\"a\",\ttrue ]\nd = [\"]\", \",\", \"[\"]\n",
			&Document{Root: []Entry{{"a", hL()}, {"b", hL()}, {"c", hL(hI(1), hS("a"), hB(true))}, {"d", hL(hS("]"), hS(","), hS("["))}}}},
		{"%conf 1\nx = 1\n[a.b-c_d]\n[  _E9  ]   # c\nx = 2\n[z]#c\nx = 3\nX = 4\n",
			&Document{Root: []Entry{{"x", hI(1)}}, Sections: []Section{
				{Name: "a.b-c_d"},
				{Name: "_E9", Entries: []Entry{{"x", hI(2)}}},
				{Name: "z", Entries: []Entry{{"x", hI(3)}, {"X", hI(4)}}},
			}}},
		{"%conf 1\n[only]", &Document{Sections: []Section{{Name: "only"}}}},
		{"%conf 1\nk = \"=\"\nk2 = \"a=b\"\n", &Document{Root: []Entry{{"k", hS("=")}, {"k2", hS("a=b")}}}},
	}
	for _, c := range cases {
		d, err := Parse(strings.NewReader(c.in))
		if err != nil {
			t.Errorf("Parse(%q): %v", c.in, err)
			continue
		}
		if !hiddenDocEqual(d, c.want) {
			t.Errorf("Parse(%q) =\n%#v\nwant\n%#v", c.in, d, c.want)
		}
	}
}

func TestHiddenErrors(t *testing.T) {
	cases := []struct {
		in   string
		kind Kind
		line int
	}{
		{"", KindHeader, 1},
		{"\n%conf 1\n", KindHeader, 1},
		{"%conf 1 \n", KindHeader, 1},
		{" %conf 1\n", KindHeader, 1},
		{"%conf 1 # c\n", KindHeader, 1},
		{"# c\n%conf 1\n", KindHeader, 1},
		{"%conf\n", KindHeader, 1},
		{"%CONF 1\n", KindHeader, 1},
		{"%conf x\n", KindHeader, 1},
		{"%conf 1\r\n", KindHeader, 1},
		{"%conf 2\n", KindVersion, 1},
		{"%conf 10\na = 1\n", KindVersion, 1},
		{"%conf 01\n", KindVersion, 1},
		{"%conf 1\na = \"\xff\"\n", KindEncoding, 2},
		{"%conf 1\n\n# \xfe comment\n", KindEncoding, 3},
		{"%conf 1\na = 1\r\n", KindSyntax, 2},
		{"%conf 1\na = \"x\x00\"\n", KindSyntax, 2},
		{"%conf 1\n# \x1b\n", KindSyntax, 2},
		{"%conf 1\na = \"\x7f\"\n", KindSyntax, 2},
		{"%conf 1\n\n# ok\na 1\n", KindSyntax, 4},
		{"%conf 1\njust words\n", KindSyntax, 2},
		{"%conf 1\n[sec\n", KindSyntax, 2},
		{"%conf 1\n[]\n", KindKey, 2},
		{"%conf 1\n[ 9a ]\n", KindKey, 2},
		{"%conf 1\n[a b]\n", KindKey, 2},
		{"%conf 1\n[a] x\n", KindSyntax, 2},
		{"%conf 1\n[a]]\n", KindSyntax, 2},
		{"%conf 1\n[a]\n[b]\nk = 1\n[a]\n", KindDuplicateSection, 5},
		{"%conf 1\n= 1\n", KindKey, 2},
		{"%conf 1\nmy key = 1\n", KindKey, 2},
		{"%conf 1\n\"a\" = 1\n", KindKey, 2},
		{"%conf 1\nkéy = 1\n", KindKey, 2},
		{"%conf 1\n-a = 1\n", KindKey, 2},
		{"%conf 1\n1a = 1\n", KindKey, 2},
		{"%conf 1\nmy key = yes\n", KindKey, 2},
		{"%conf 1\na =\n", KindValue, 2},
		{"%conf 1\na =   # nothing\n", KindValue, 2},
		{"%conf 1\na = yes\n", KindValue, 2},
		{"%conf 1\na = True\n", KindValue, 2},
		{"%conf 1\na = -0\n", KindValue, 2},
		{"%conf 1\na = +1\n", KindValue, 2},
		{"%conf 1\na = 01\n", KindValue, 2},
		{"%conf 1\na = 1_000\n", KindValue, 2},
		{"%conf 1\na = 1.5\n", KindValue, 2},
		{"%conf 1\na = 0x10\n", KindValue, 2},
		{"%conf 1\na = -\n", KindValue, 2},
		{"%conf 1\na = 9223372036854775808\n", KindValue, 2},
		{"%conf 1\na = -9223372036854775809\n", KindValue, 2},
		{"%conf 1\na == 1\n", KindValue, 2},
		{"%conf 1\na = 1 2\n", KindSyntax, 2},
		{"%conf 1\na = \"x\"y\n", KindSyntax, 2},
		{"%conf 1\na = \"x\" \"y\"\n", KindSyntax, 2},
		{"%conf 1\na = 1]\n", KindSyntax, 2},
		{"%conf 1\na = [1] 2\n", KindSyntax, 2},
		{"%conf 1\na = \"abc\n", KindUnterminated, 2},
		{"%conf 1\na = \"abc # c\n", KindUnterminated, 2},
		{"%conf 1\na = \"abc\\\n", KindUnterminated, 2},
		{"%conf 1\na = \"abc\\\"\n", KindUnterminated, 2},
		{"%conf 1\na = [1, \"x]\n", KindUnterminated, 2},
		{`%conf 1` + "\n" + `a = "\q"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\q`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\x41"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u0041"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{1234567}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{0000041}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{110000}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{d800}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{DFFF}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{zz}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\u{-1}"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\'"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\/"`, KindEscape, 2},
		{`%conf 1` + "\n" + `a = "\N"`, KindEscape, 2},
		{"%conf 1\na = [1,]\n", KindValue, 2},
		{"%conf 1\na = [,]\n", KindValue, 2},
		{"%conf 1\na = [[1]]\n", KindValue, 2},
		{"%conf 1\na = [1, [2]]\n", KindValue, 2},
		{"%conf 1\na = [1, yes]\n", KindValue, 2},
		{"%conf 1\na = [1 2]\n", KindSyntax, 2},
		{"%conf 1\na = [1, 2\n", KindSyntax, 2},
		{"%conf 1\na = [\"a\"\n", KindSyntax, 2},
		{"%conf 1\na = [1, 2 # c ]\n", KindSyntax, 2},
		{"%conf 1\na = 1\n\na = 2\n", KindDuplicateKey, 4},
		{"%conf 1\n[s]\na = 1\n# c\na = \"x\"\n", KindDuplicateKey, 5},
		{"%conf 1\na = 1\na = yes\n", KindValue, 3},
		{"%conf 1\na = 1\na = 2 3\n", KindSyntax, 3},
		{"%conf 1\na = yes\n[[\n", KindValue, 2},
		{"%conf 1\nok = 1\n[s]\nok = 2\n[t]\nok = 3\nbad = \"\\e\"\n", KindEscape, 7},
	}
	for _, c := range cases {
		d, err := Parse(strings.NewReader(c.in))
		var pe *ParseError
		if !errors.As(err, &pe) {
			t.Errorf("Parse(%q) = %v, %v; want a *ParseError %v on line %d", c.in, d, err, c.kind, c.line)
			continue
		}
		if pe.Kind != c.kind || pe.Line != c.line {
			t.Errorf("Parse(%q): got %v on line %d, want %v on line %d", c.in, pe.Kind, pe.Line, c.kind, c.line)
		}
	}
}

func TestHiddenWriteExact(t *testing.T) {
	d := &Document{
		Root: []Entry{
			{"quote", hS(`say "hi"`)},
			{"back", hS(`C:\dir\`)},
			{"ctl", hS("a\nb\tc\rd\x00e\x01f\x1bg\x1fh\x7fi")},
			{"text", hS("é#= [x], 世界 😀\u2028\u0080")},
			{"empty", hS("")},
			{"pad", hS("  lead and trail  ")},
			{"looks", hS(`\u{41} \n`)},
			{"n", hI(-42)},
			{"min", hI(math.MinInt64)},
			{"b", hB(true)},
			{"l", hL(hI(1), hS("x, y"), hB(false))},
			{"e", hL()},
		},
		Sections: []Section{
			{Name: "first"},
			{Name: "second.part", Entries: []Entry{{"k", hS("v")}}},
		},
	}
	want := `%conf 1
quote = "say \"hi\""
back = "C:\\dir\\"
ctl = "a\nb\tc\rd\u{0}e\u{1}f\u{1b}g\u{1f}h\u{7f}i"
text = "é#= [x], 世界 😀` + "\u2028\u0080" + `"
empty = ""
pad = "  lead and trail  "
looks = "\\u{41} \\n"
n = -42
min = -9223372036854775808
b = true
l = [1, "x, y", false]
e = []

[first]

[second.part]
k = "v"
`
	if got := hiddenWrite(t, d); got != want {
		t.Errorf("Write =\n%s\nwant\n%s", got, want)
	}
	if got := hiddenWrite(t, &Document{}); got != "%conf 1\n" {
		t.Errorf("Write(empty) = %q", got)
	}
	if got := hiddenWrite(t, &Document{Sections: []Section{{Name: "s", Entries: []Entry{}}}}); got != "%conf 1\n\n[s]\n" {
		t.Errorf("Write(one empty section) = %q", got)
	}
}

func TestHiddenCanonical(t *testing.T) {
	canon := []string{
		"%conf 1\n",
		"%conf 1\na = 1\n",
		"%conf 1\n\n[s]\n",
		"%conf 1\nx = \"a\\tb\\\\c\\\"d\\ne\\r\\u{0}\\u{7f}#=\"\ny = [true, -1, \"\"]\n\n[s]\nx = []\n\n[t]\nz = \"世界\"\n",
	}
	for _, x := range canon {
		d, err := Parse(strings.NewReader(x))
		if err != nil {
			t.Errorf("Parse(%q): %v", x, err)
			continue
		}
		if got := hiddenWrite(t, d); got != x {
			t.Errorf("Write(Parse(%q)) = %q", x, got)
		}
	}
	// Not canonical, but parse to the same document as the canonical text.
	loose := "%conf 1\n# c\n  x   =  \"\\u{41}\\u{9}\"   # c\ny=[ 1 ,2 ]\n\n\n[ s ]  # c\n"
	want := "%conf 1\nx = \"A\\t\"\ny = [1, 2]\n\n[s]\n"
	d, err := Parse(strings.NewReader(loose))
	if err != nil {
		t.Fatalf("Parse(%q): %v", loose, err)
	}
	if got := hiddenWrite(t, d); got != want {
		t.Errorf("Write(Parse(%q)) = %q, want %q", loose, got, want)
	}
}

func TestHiddenWriteRejects(t *testing.T) {
	bad := map[string]*Document{
		"bad key":           {Root: []Entry{{"a b", hI(1)}}},
		"empty key":         {Root: []Entry{{"", hI(1)}}},
		"digit key":         {Root: []Entry{{"1a", hI(1)}}},
		"bad section":       {Sections: []Section{{Name: "a]"}}},
		"empty section":     {Sections: []Section{{Name: ""}}},
		"dup root key":      {Root: []Entry{{"a", hI(1)}, {"a", hI(2)}}},
		"dup section key":   {Sections: []Section{{Name: "s", Entries: []Entry{{"a", hI(1)}, {"a", hB(true)}}}}},
		"dup section":       {Sections: []Section{{Name: "s"}, {Name: "t"}, {Name: "s"}}},
		"bad utf8":          {Root: []Entry{{"a", hS("x\xffy")}}},
		"bad utf8 in list":  {Root: []Entry{{"a", hL(hS("\xc3"))}}},
		"unknown type":      {Root: []Entry{{"a", Value{}}}},
		"unknown type list": {Root: []Entry{{"a", hL(Value{Type: 99})}}},
		"nested list":       {Root: []Entry{{"a", hL(hI(1), hL())}}},
		"late bad key":      {Root: []Entry{{"ok", hI(1)}}, Sections: []Section{{Name: "s", Entries: []Entry{{"ok", hI(1)}, {"no=", hI(2)}}}}},
	}
	for name, d := range bad {
		var b bytes.Buffer
		if err := Write(&b, d); err == nil {
			t.Errorf("%s: Write succeeded, wrote %q", name, b.String())
		} else if b.Len() != 0 {
			t.Errorf("%s: Write failed but wrote %q", name, b.String())
		}
	}
}

type hiddenErrReader struct{}

var hiddenReadErr = errors.New("disk on fire")

func (hiddenErrReader) Read([]byte) (int, error) { return 0, hiddenReadErr }

func TestHiddenReaderError(t *testing.T) {
	if _, err := Parse(hiddenErrReader{}); !errors.Is(err, hiddenReadErr) {
		t.Errorf("Parse(failing reader) = %v, want the reader's error", err)
	}
}

func TestHiddenLongLine(t *testing.T) {
	long := strings.Repeat("x\"y\\z ", 50000) + "\n"
	d := &Document{Root: []Entry{{"big", hS(long)}, {"after", hI(1)}}}
	out := hiddenWrite(t, d)
	got, err := Parse(strings.NewReader(out))
	if err != nil {
		t.Fatalf("Parse of a %d-byte document: %v", len(out), err)
	}
	if !hiddenDocEqual(got, d) {
		t.Errorf("long string did not survive a round trip")
	}
}

var hiddenRunes = []rune{
	'a', 'Z', '0', ' ', ' ', '\t', '\n', '\r', '"', '"', '\\', '\\', '#', '=', '[', ']', ',',
	'{', '}', 'u', '%', '-', '\'', 0, 1, 0x1f, 0x7f, 0x80, 'é', '世', '😀', 0x2028, 0xfeff, 0x10ffff,
}

var hiddenTrickyStrings = []string{
	"", " ", "true", "1", "-0", "[1]", "# not a comment", "a = b", `\u{41}`, `\"`, `\`,
	"\\n", "\n", "%conf 1", "[section]", " lead", "trail ", "\"quoted\"",
}

func hiddenString(r *rand.Rand) string {
	if r.Intn(5) == 0 {
		return hiddenTrickyStrings[r.Intn(len(hiddenTrickyStrings))]
	}
	var b strings.Builder
	for n := r.Intn(14); n > 0; n-- {
		b.WriteRune(hiddenRunes[r.Intn(len(hiddenRunes))])
	}
	return b.String()
}

func hiddenName(r *rand.Rand) string {
	const first = "abcxyzABCXYZ_"
	const rest = "abcxyzABCXYZ_0189.-"
	b := []byte{first[r.Intn(len(first))]}
	for n := r.Intn(6); n > 0; n-- {
		b = append(b, rest[r.Intn(len(rest))])
	}
	return string(b)
}

func hiddenScalar(r *rand.Rand) Value {
	switch r.Intn(3) {
	case 0:
		return hS(hiddenString(r))
	case 1:
		ints := []int64{0, 1, -1, 10, -10, math.MaxInt64, math.MinInt64, math.MinInt64 + 1}
		if r.Intn(2) == 0 {
			return hI(ints[r.Intn(len(ints))])
		}
		n := r.Int63() >> uint(r.Intn(63))
		if r.Intn(2) == 0 {
			n = -n
		}
		return hI(n)
	}
	return hB(r.Intn(2) == 0)
}

func hiddenEntries(r *rand.Rand) []Entry {
	var es []Entry
	seen := map[string]bool{}
	for n := r.Intn(6); n > 0; n-- {
		k := hiddenName(r)
		if seen[k] {
			continue
		}
		seen[k] = true
		v := hiddenScalar(r)
		if r.Intn(4) == 0 {
			v = hL()
			for m := r.Intn(5); m > 0; m-- {
				v.List = append(v.List, hiddenScalar(r))
			}
		}
		es = append(es, Entry{k, v})
	}
	return es
}

func hiddenDoc(r *rand.Rand) *Document {
	d := &Document{Root: hiddenEntries(r)}
	seen := map[string]bool{}
	for n := r.Intn(5); n > 0; n-- {
		name := hiddenName(r)
		if seen[name] {
			continue
		}
		seen[name] = true
		d.Sections = append(d.Sections, Section{Name: name, Entries: hiddenEntries(r)})
	}
	return d
}

func TestHiddenRoundTrip(t *testing.T) {
	r := rand.New(rand.NewSource(20260101))
	failures := 0
	for i := 0; i < 2000 && failures < 5; i++ {
		d := hiddenDoc(r)
		var b bytes.Buffer
		if err := Write(&b, d); err != nil {
			t.Errorf("doc %d: Write(%#v): %v", i, d, err)
			failures++
			continue
		}
		out := b.String()
		got, err := Parse(strings.NewReader(out))
		if err != nil {
			t.Errorf("doc %d: Parse(Write(d)) failed: %v\ntext:\n%q", i, err, out)
			failures++
			continue
		}
		if !hiddenDocEqual(got, d) {
			t.Errorf("doc %d: Parse(Write(d)) != d\n d  = %#v\ngot = %#v\ntext: %q", i, d, got, out)
			failures++
			continue
		}
		var b2 bytes.Buffer
		if err := Write(&b2, got); err != nil || b2.String() != out {
			t.Errorf("doc %d: Write(Parse(x)) != x for canonical x %q (got %q, %v)", i, out, b2.String(), err)
			failures++
		}
	}
}
