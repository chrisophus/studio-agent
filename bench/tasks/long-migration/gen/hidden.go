package main

import (
	"fmt"
	"sort"
	"strings"
)

// record is a rec.Record of a hidden test.
type record struct {
	ID         int
	Name       string
	Qty, Price int
	Tags       []string
}

func (r record) lit() string {
	tags := ""
	if r.Tags != nil {
		tags = fmt.Sprintf(", Tags: %#v", r.Tags)
	}
	return fmt.Sprintf("{ID: %d, Name: %q, Qty: %d, Price: %d%s}", r.ID, r.Name, r.Qty, r.Price, tags)
}

func lits(rs []record) string {
	var b strings.Builder
	b.WriteString("[]rec.Record{\n")
	for _, r := range rs {
		b.WriteString("\t\t" + r.lit() + ",\n")
	}
	return b.String() + "\t}"
}

func has(tags []string, tag string) bool {
	for _, t := range tags {
		if t == tag {
			return true
		}
	}
	return false
}

// hiddenTest is the stage's hidden test of its change request.
func hiddenTest(s *Stage) string {
	c := s.C
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	imports := []string{`"testing"`}
	if c.Kind == "wrap" {
		imports = append(imports, `"errors"`)
	}
	if c.Kind == "range" {
		imports = append(imports, `"fmt"`)
	}
	if c.Kind != "round" && c.Kind != "format" && c.Kind != "suffix" && c.Kind != "fee" && c.Kind != "bucket" &&
		c.Kind != "rename" && c.Kind != "default" && c.Kind != "range" {
		imports = append(imports, "", `"example.com/pipeline/rec"`)
	}
	p("package %s\n\n// Hidden test of %s's change request (CHANGE.md): copied in by check.sh.\n\n", s.Pkg, s.Pkg)
	p("import (\n%s\n)\n\n", strings.Join(imports, "\n"))
	p("func TestHiddenChangeRequest(t *testing.T) {\n")
	ints := func(call string, cases [][2]int) {
		p("for _, c := range [][2]int{\n")
		for _, x := range cases {
			p("{%d, %d},\n", x[0], x[1])
		}
		p("} {\nif got := %s(c[0]); got != c[1] {\nt.Errorf(\"%s(%%d) = %%d, want %%d\", c[0], got, c[1])\n}\n}\n", call, call)
	}
	switch c.Kind {
	case "round":
		var cases [][2]int
		for _, price := range []int{0, -100, 5, 99, 250, 1234, 4321, 7777, 10000, 18999} {
			cases = append(cases, [2]int{price, s.discount(price)})
		}
		ints("Discount", cases)
	case "fee":
		var cases [][2]int
		for _, price := range []int{0, c.At - 1, c.At, c.At + 37, 5000, 12345, 100000, 1000000} {
			fee := 0
			if price >= c.At {
				fee = max(c.Value, price*s.R.Bp/10000)
			}
			cases = append(cases, [2]int{price, fee})
		}
		ints("Fee", cases)
	case "bucket":
		var cases [][2]int
		w, n := s.R.Width, s.R.Buckets
		for _, q := range []int{-5, 0, c.At - 1, c.At, c.At + w - 1, c.At + w, c.At + w*n - 1, c.At + w*n, 1000} {
			b := 0
			if q >= c.At {
				b = min((q-c.At)/w, n-1)
			}
			cases = append(cases, [2]int{q, b})
		}
		ints("Bucket", cases)
	case "format":
		p("for cents, want := range map[int]string{\n")
		for _, cents := range []int{0, 5, 99999, 100000, 123456789, 100000000, -5, -123456} {
			p("%d: %q,\n", cents, c.formatPrice(cents))
		}
		p("} {\nif got := FormatPrice(cents); got != want {\nt.Errorf(\"FormatPrice(%%d) = %%q, want %%q\", cents, got, want)\n}\n}\n")
	case "suffix":
		u := c.Unit
		p("for s, want := range map[string]int{\n")
		p("%q: %d,\n%q: %d,\n%q: %d,\n%q: %d,\n", "3"+u, 3*c.Value, " 2 "+u+" ", 2*c.Value, "0"+u, 0, "7", 7)
		p("} {\nif got, err := ParseQty(s); err != nil || got != want {\nt.Errorf(\"ParseQty(%%q) = %%d, %%v; want %%d\", s, got, err, want)\n}\n}\n")
		p("for _, s := range []string{%q, %q, %q, %q} {\nif _, err := ParseQty(s); err == nil {\nt.Errorf(\"ParseQty(%%q) has no error\", s)\n}\n}\n",
			u, " "+u, "-1"+u, "x"+u)
	case "field":
		qty, price := []int{2, 3, 4, 5}, []int{300, 9999, 50, 1200}
		tag := "eco"
		switch c.Count {
		case "qty":
			qty = []int{c.At - 1, c.At, c.At + 5, 1}
		case "price":
			price = []int{c.At - 1, c.At, c.At + 100, 0}
		case "tag":
			tag = c.Tag
		}
		tags := [][]string{{tag}, {"promo", tag}, {"promo"}, nil}
		var rs []record
		units, want := 0, 0
		for i := range qty {
			r := record{ID: i + 1, Name: fmt.Sprintf("item%d", i+1), Qty: qty[i], Price: price[i], Tags: tags[i]}
			rs = append(rs, r)
			units += r.Qty
			switch {
			case c.Count == "qty" && r.Qty >= c.At, c.Count == "price" && r.Price >= c.At, c.Count == "tag" && has(r.Tags, c.Tag):
				want++
			case c.Count == "max":
				want = max(want, r.Price)
			}
		}
		p("rs := %s\n", lits(rs))
		p("s := Summarize(rs)\nif s.%s != %d {\nt.Errorf(\"Summarize(rs).%s = %%d, want %d\", s.%s)\n}\n", c.Field, want, c.Field, want, c.Field)
		p("if m := Merge(Summarize(rs[:2]), Summarize(rs[2:])); m != s {\nt.Errorf(\"Merge of two halves = %%+v, want %%+v\", m, s)\n}\n")
		p("if z := Summarize(nil); z.%s != 0 {\nt.Errorf(\"Summarize(nil).%s = %%d\", z.%s)\n}\n", c.Field, c.Field, c.Field)
		str := fmt.Sprintf("records=4 units=%d %s=%d", units, c.Key, want)
		p("if got := s.String(); got != %q {\nt.Errorf(\"String() = %%q, want %%q\", got, %q)\n}\n", str, str)
	case "wrap":
		bad := map[string][]record{
			"qty":   {{ID: 3, Name: "a", Qty: 0, Price: 100}, {ID: 4, Name: "a", Qty: s.R.MaxQty + 1, Price: 100}},
			"name":  {{ID: 3, Name: strings.Repeat("n", s.R.MaxName+1), Qty: 1, Price: 100}},
			"price": {{ID: 3, Name: "a", Qty: 1, Price: -5}},
		}
		text := func(check string, r record) string {
			switch check {
			case "qty":
				return fmt.Sprintf("record %d: quantity %d out of range 1..%d", r.ID, r.Qty, s.R.MaxQty)
			case "name":
				return fmt.Sprintf("record %d: name longer than %d", r.ID, s.R.MaxName)
			}
			return fmt.Sprintf("record %d: negative price %d", r.ID, r.Price)
		}
		p("if %s.Error() != %q {\nt.Errorf(\"%s is %%q\", %s.Error())\n}\n", c.Sentinel, c.Text, c.Sentinel, c.Sentinel)
		for _, r := range bad[c.Check] {
			want := text(c.Check, r) + ": " + c.Text
			p("if err := Validate(rec.Record%s); !errors.Is(err, %s) || err.Error() != %q {\n", r.lit(), c.Sentinel, want)
			p("t.Errorf(\"Validate: %%v, want %%q matching %s\", err, %q)\n}\n", c.Sentinel, want)
		}
		for _, check := range []string{"qty", "name", "price"} {
			if check == c.Check {
				continue
			}
			r := bad[check][0]
			p("if err := Validate(rec.Record%s); err == nil || errors.Is(err, %s) || err.Error() != %q {\n", r.lit(), c.Sentinel, text(check, r))
			p("t.Errorf(\"Validate: %%v, want %%q not matching %s\", err, %q)\n}\n", c.Sentinel, text(check, r))
		}
	case "rename":
		old, field, _ := s.opt()
		p("for _, in := range []string{%q, %q} {\n", c.New+"=97", old+"=97")
		p("if o, err := ParseOptions(in); err != nil || o.%s != 97 {\nt.Errorf(\"ParseOptions(%%q) = %%+v, %%v\", in, o, err)\n}\n}\n", field)
		str := s.optString("strict", s.R.D1, s.R.D3)
		p("if o, _ := ParseOptions(\"\"); o.String() != %q {\nt.Errorf(\"String() = %%q, want %%q\", o.String(), %q)\n}\n", str, str)
		both := []string{fmt.Sprintf("%s=5,%s=6", old, c.New), fmt.Sprintf("%s=6,%s=5", c.New, old)}
		p("for _, in := range []string{%q, %q} {\n", both[0], both[1])
		if c.Conflict == "error" {
			msg := fmt.Sprintf("options %s and %s both given", old, c.New)
			p("if _, err := ParseOptions(in); err == nil || err.Error() != %q {\nt.Errorf(\"ParseOptions(%%q): %%v, want %%q\", in, err, %q)\n}\n}\n", msg, msg)
		} else {
			p("if o, err := ParseOptions(in); err != nil || o.%s != 6 {\nt.Errorf(\"ParseOptions(%%q) = %%+v, %%v; want %s 6\", in, o, err)\n}\n}\n", field, field)
		}
	case "default":
		key, field, _ := s.opt()
		v1, v3 := s.R.D1, s.R.D3
		if c.Opt == 1 {
			v1 = c.Value
		} else {
			v3 = c.Value
		}
		str := s.optString("strict", v1, v3)
		zero := 0
		if c.Zero {
			zero = c.Value
		}
		p("o, err := ParseOptions(\"\")\nif err != nil || o.%s != %d || o.String() != %q {\nt.Errorf(\"ParseOptions(\\\"\\\") = %%+v, %%v; want %s %d, written %s\", o, err)\n}\n", field, c.Value, str, field, c.Value, str)
		p("for in, want := range map[string]int{%q: %d, %q: %d} {\n", key+"=0", zero, key+"=31", 31)
		p("if o, err := ParseOptions(in); err != nil || o.%s != want {\nt.Errorf(\"ParseOptions(%%q) = %%+v, %%v; want %s %%d\", in, o, err, want)\n}\n}\n", field, field)
	case "range":
		key, field, _ := s.opt()
		p("for _, n := range []int{%d, %d} {\n", c.Lo, c.Hi)
		p("if o, err := ParseOptions(fmt.Sprintf(\"%s=%%d\", n)); err != nil || o.%s != n {\nt.Errorf(\"%s=%%d: %%+v, %%v\", n, o, err)\n}\n}\n", key, field, key)
		p("for _, n := range []int{%d, %d} {\n", c.Lo-1, c.Hi+1)
		p("want := fmt.Sprintf(\"option %s: %%d not in %d..%d\", n)\n", key, c.Lo, c.Hi)
		p("if _, err := ParseOptions(fmt.Sprintf(\"%s=%%d\", n)); err == nil || err.Error() != want {\nt.Errorf(\"%s=%%d: %%v, want %%q\", n, err, want)\n}\n}\n", key, key)
	case "empty":
		mixed := []record{{ID: 1, Name: "a", Qty: 2}, {ID: 2, Name: "b", Qty: 7}, {ID: 3, Name: "c", Qty: 100, Tags: []string{c.Tag}}}
		all := []record{{ID: 4, Name: "d", Qty: 3, Tags: []string{"promo", c.Tag}}}
		p("for _, c := range []struct {\nrs []rec.Record\nwant int\n}{\n{nil, %d},\n{%s, %d},\n{%s, 4},\n} {\n", c.Value, lits(all), c.Value, lits(mixed))
		p("if got := Average(c.rs); got != c.want {\nt.Errorf(\"Average(%%v) = %%d, want %%d\", c.rs, got, c.want)\n}\n}\n")
	case "top":
		rs := []record{{ID: 1, Name: "delta", Qty: 5, Price: 300}, {ID: 2, Name: "alpha", Qty: 9, Price: 100},
			{ID: 3, Name: "charlie", Qty: 5, Price: 900}, {ID: 4, Name: "bravo", Qty: 5, Price: 200}, {ID: 5, Name: "echo", Qty: 1, Price: 50}}
		sorted := append([]record(nil), rs...)
		sort.SliceStable(sorted, func(i, j int) bool {
			a, b := sorted[i], sorted[j]
			if a.Qty != b.Qty {
				return a.Qty > b.Qty
			}
			switch c.Tie {
			case "price-desc":
				return a.Price > b.Price
			case "price-asc":
				return a.Price < b.Price
			case "name":
				return a.Name < b.Name
			}
			return a.ID > b.ID
		})
		ids := func(rs []record) string {
			var s []string
			for _, r := range rs {
				s = append(s, fmt.Sprint(r.ID))
			}
			return "[]int{" + strings.Join(s, ", ") + "}"
		}
		none := "[]int{}"
		if c.Mode == "all" {
			none = ids(sorted)
		}
		p("rs := %s\n", lits(rs))
		p("for n, want := range map[int][]int{3: %s, 5: %s, 9: %s, 0: %s, -1: %s} {\n", ids(sorted[:3]), ids(sorted), ids(sorted), none, none)
		p("got := Top(rs, n)\nvar ids []int\nfor _, r := range got {\nids = append(ids, r.ID)\n}\n")
		p("if len(ids) != len(want) {\nt.Errorf(\"Top(rs, %%d) has ids %%v, want %%v\", n, ids, want)\ncontinue\n}\n")
		p("for i := range want {\nif ids[i] != want[i] {\nt.Errorf(\"Top(rs, %%d) has ids %%v, want %%v\", n, ids, want)\nbreak\n}\n}\n}\n")
	case "flag":
		cases := []struct {
			r    record
			want bool
		}{
			{record{ID: 1, Name: "a", Qty: 1, Price: s.R.FlagPrice}, true},
			{record{ID: 2, Name: "b", Qty: 1, Price: s.R.FlagPrice - 1}, false},
			{record{ID: 3, Name: "c", Qty: c.At, Price: 0, Tags: []string{"promo", c.Tag}}, true},
			{record{ID: 4, Name: "d", Qty: c.At - 1, Price: 0, Tags: []string{c.Tag}}, false},
			{record{ID: 5, Name: "e", Qty: c.At + 10, Price: 0, Tags: []string{"promo"}}, false},
		}
		p("for _, c := range []struct {\nr rec.Record\nwant bool\n}{\n")
		for _, x := range cases {
			p("{rec.Record%s, %v},\n", x.r.lit(), x.want)
		}
		p("} {\nif got := Flag(c.r); got != c.want {\nt.Errorf(\"Flag(%%v) = %%v, want %%v\", c.r, got, c.want)\n}\n}\n")
	case "tags":
		rs := []record{
			{ID: 1, Name: "a", Qty: 1, Tags: []string{c.Canon, strings.ToUpper(c.Canon)}},
			{ID: 2, Name: "b", Qty: 1, Tags: []string{c.Tag}},
			{ID: 3, Name: "c", Qty: 1, Tags: []string{capital(c.Tag), "Promo"}},
			{ID: 4, Name: "d", Qty: 1, Tags: []string{"promo", "promo"}},
		}
		p("rs := %s\n", lits(rs))
		p("want := map[string]int{%q: 3, \"promo\": 2}\ngot := CountTags(rs)\n", c.Canon)
		p("if len(got) != len(want) || got[%q] != 3 || got[\"promo\"] != 2 {\nt.Errorf(\"CountTags(rs) = %%v, want %%v\", got, want)\n}\n", c.Canon)
	}
	p("}\n")
	return b.String()
}
