package main

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

// Rules are the constants of a stage's helpers (rules.go and options.go)
// as generated, before its change request is made.
type Rules struct {
	Pct, Bp, MaxQty, MaxName, FlagPrice, Width, Buckets int
	K1, F1, Doc1, K3, F3, Doc3                          string
	D1, D3                                              int
}

// Change is a stage's change request. Kind says which of the kinds below
// it is, and which of the other fields it uses.
type Change struct {
	Kind string
	// round: Discount rounds to a multiple of Step cents, Mode "nearest",
	// "up" or "down".
	Step int
	Mode string
	// field: Summary gets Field, written as Key, counting records with a
	// quantity of At or more (Count "qty"), a price of At or more ("price"),
	// the tag Tag ("tag"), or the largest price ("max").
	Field, Key, Count string
	At                int
	Tag               string
	// wrap: Validate's error for Check ("qty", "name" or "price") wraps
	// Sentinel, whose text is Text.
	Check, Sentinel, Text string
	// rename, default, range: the option Opt (1 or 3). rename: its new name
	// New, Conflict "error" or "new" when both names are given. default:
	// its new default Value, Zero when an explicit 0 means the default.
	// range: values outside Lo..Hi are rejected.
	Opt      int
	New      string
	Conflict string
	Value    int
	Zero     bool
	Lo, Hi   int
	// empty: Average leaves out records tagged Tag and is Value when no
	// record is left.
	// bucket: buckets start at quantity At, the last one takes the rest.
	// top: ties broken by Tie, Mode "all" or "none" for an n below 1.
	Tie string
	// flag: price at flagPrice flagged, and records tagged Tag with a
	// quantity of At or more.
	// format: thousands grouped with Sep, currency Symbol before the amount
	// (Mode "prefix") or after it and a space ("suffix").
	Sep, Symbol string
	// suffix: ParseQty reads the unit Unit (Name in words) as Value items.
	Unit, Name string
	// fee: at least Value cents, none on prices below At.
	// tags: case-insensitive, Tag counts as Canon, once per record.
	Canon string
}

var kindList = []string{"round", "field", "wrap", "rename", "default", "range", "empty",
	"bucket", "top", "flag", "format", "suffix", "fee", "tags"}

var (
	opt1Keys = []string{"window", "span", "batch", "chunk", "depth"}
	opt1Docs = []string{"records looked at together", "records one pass covers", "records handled in one go", "records per piece of work", "how far back a pass looks"}
	opt1New  = []string{"size", "stride", "run", "group", "reach"}
	opt3Keys = []string{"retries", "slack", "margin", "spread", "quota"}
	opt3Docs = []string{"attempts before giving up", "units of quantity allowed over", "percent kept in reserve", "steps between checks", "records allowed per minute"}
	opt3New  = []string{"attempts", "tolerance", "buffer", "interval", "allowance"}
)

func capital(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// drawRules draws a stage's constants.
func drawRules(r *rand.Rand) Rules {
	i, j := r.IntN(len(opt1Keys)), r.IntN(len(opt3Keys))
	return Rules{
		Pct: 3 + r.IntN(17), Bp: 25 + r.IntN(66), MaxQty: 40 + r.IntN(51), MaxName: 12 + r.IntN(13),
		FlagPrice: 5000 + 500*r.IntN(21), Width: 3 + r.IntN(7), Buckets: 4 + r.IntN(5),
		K1: opt1Keys[i], F1: capital(opt1Keys[i]), Doc1: opt1Docs[i], D1: 4 + r.IntN(27),
		K3: opt3Keys[j], F3: capital(opt3Keys[j]), Doc3: opt3Docs[j], D3: 1 + r.IntN(9),
	}
}

var (
	sentinels = map[string][][2]string{
		"qty":   {{"ErrQtyRange", "quantity out of range"}, {"ErrBadQty", "bad quantity"}, {"ErrQuantity", "quantity not allowed"}},
		"name":  {{"ErrNameTooLong", "name too long"}, {"ErrLongName", "long name"}, {"ErrName", "name not allowed"}},
		"price": {{"ErrNegativePrice", "negative price"}, {"ErrPriceBelowZero", "price below zero"}, {"ErrPrice", "price not allowed"}},
	}
	fieldNames = map[string][]string{
		"qty":   {"Bulky", "Large", "Heavy", "Big"},
		"price": {"Premium", "Dear", "Pricey", "Costly"},
		"max":   {"TopPrice", "MaxPrice", "Peak", "Highest"},
	}
	symbols = [][2]string{{"€", "prefix"}, {"EUR", "suffix"}, {"$", "prefix"}, {"kr", "suffix"}, {"£", "prefix"}, {"CHF", "suffix"}}
	units   = []struct {
		unit, name string
		n          int
	}{{"dz", "dozens", 12}, {"gr", "grosses", 144}, {"k", "thousands", 1000}, {"pr", "pairs", 2},
		{"cs", "cases of 24", 24}, {"bx", "boxes of 6", 6}, {"pk", "packs of 4", 4}, {"sc", "scores", 20}}
	ties = []string{"price-desc", "price-asc", "name", "id-desc"}
)

// snake is "TopPrice" as "top_price".
func snake(s string) string {
	var b strings.Builder
	for i, c := range s {
		if c >= 'A' && c <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			c += 'a' - 'A'
		}
		b.WriteRune(c)
	}
	return b.String()
}

// drawChange draws a change request of the kind for a stage with rules ru.
func drawChange(r *rand.Rand, kind string, ru Rules) Change {
	c := Change{Kind: kind}
	pick := func(list []string) string { return list[r.IntN(len(list))] }
	switch kind {
	case "round":
		c.Step = []int{5, 10, 20, 25, 50}[r.IntN(5)]
		c.Mode = pick([]string{"nearest", "up", "down"})
	case "field":
		c.Count = pick([]string{"qty", "price", "tag", "max"})
		switch c.Count {
		case "qty":
			c.At = 10 + r.IntN(26)
		case "price":
			c.At = 5000 + 250*r.IntN(41)
		case "tag":
			c.Tag = pick(vocab)
		}
		if c.Count == "tag" {
			c.Field = capital(c.Tag) + "Count"
		} else {
			c.Field = pick(fieldNames[c.Count])
		}
		c.Key = snake(c.Field)
	case "wrap":
		c.Check = pick([]string{"qty", "name", "price"})
		s := sentinels[c.Check][r.IntN(3)]
		c.Sentinel, c.Text = s[0], s[1]
	case "rename":
		c.Opt = 1 + 2*r.IntN(2)
		if c.Opt == 1 {
			c.New = pick(opt1New)
		} else {
			c.New = pick(opt3New)
		}
		c.Conflict = pick([]string{"error", "new"})
	case "default":
		c.Opt = 1 + 2*r.IntN(2)
		old := ru.D1
		lo, n := 4, 27
		if c.Opt == 3 {
			old, lo, n = ru.D3, 1, 9
		}
		for c.Value = old; c.Value == old; {
			c.Value = lo + r.IntN(n)
		}
		c.Zero = r.IntN(2) == 0
	case "range":
		c.Opt = 1 + 2*r.IntN(2)
		d := ru.D1
		if c.Opt == 3 {
			d = ru.D3
		}
		c.Lo = 1 + r.IntN(d)
		c.Hi = d + 1 + r.IntN(40)
	case "empty":
		c.Tag = pick(vocab)
		c.Value = 1 + r.IntN(20)
	case "bucket":
		c.At = 1 + r.IntN(20)
	case "top":
		c.Tie = pick(ties)
		c.Mode = pick([]string{"all", "none"})
	case "flag":
		c.Tag = pick(vocab)
		c.At = 5 + r.IntN(26)
	case "format":
		c.Sep = pick([]string{",", "'", "_"})
		s := symbols[r.IntN(len(symbols))]
		c.Symbol, c.Mode = s[0], s[1]
	case "suffix":
		u := units[r.IntN(len(units))]
		c.Unit, c.Name, c.Value = u.unit, u.name, u.n
	case "fee":
		c.Value = 10 + r.IntN(90)
		c.At = 100 + 50*r.IntN(59)
	case "tags":
		p := r.Perm(len(vocab))
		c.Tag, c.Canon = vocab[p[0]], vocab[p[1]]
	}
	return c
}

// drawChanges gives the 40 stages their rules and change requests: every
// kind for at least two stages, and no two requests alike.
func drawChanges(all []Stage) error {
	r := rand.New(rand.NewPCG(39, 7))
	var kinds []string
	for len(kinds) < len(all) {
		kinds = append(kinds, kindList...)
	}
	r.Shuffle(len(kinds), func(i, j int) { kinds[i], kinds[j] = kinds[j], kinds[i] })
	kinds = kinds[:len(all)]
	seen := map[string]bool{}
	for i := range all {
		s := &all[i]
		s.R = drawRules(r)
		for try := 0; ; try++ {
			if try == 100 {
				return fmt.Errorf("%s: no change request unlike the others", s.Pkg)
			}
			s.C = drawChange(r, kinds[i], s.R)
			body := strings.ReplaceAll(changeMD(s), s.Pkg, "PKG")
			if !seen[body] {
				seen[body] = true
				break
			}
		}
	}
	for _, k := range kindList {
		if n := countKind(all, k); n < 2 {
			return fmt.Errorf("kind %s is drawn %d times", k, n)
		}
	}
	return nil
}

func countKind(all []Stage, kind string) int {
	n := 0
	for _, s := range all {
		if s.C.Kind == kind {
			n++
		}
	}
	return n
}

// opt is the key, field and default of the option a change is about.
func (s *Stage) opt() (key, field string, def int) {
	if s.C.Opt == 3 {
		return s.R.K3, s.R.F3, s.R.D3
	}
	return s.R.K1, s.R.F1, s.R.D1
}

// optString is what Options.String writes for o after the change, with
// the first option's value v1 and the third's v3.
func (s *Stage) optString(mode string, v1, v3 int) string {
	k1, k3 := s.R.K1, s.R.K3
	if s.C.Kind == "rename" {
		if s.C.Opt == 1 {
			k1 = s.C.New
		} else {
			k3 = s.C.New
		}
	}
	return fmt.Sprintf("%s=%d,mode=%s,%s=%d", k1, v1, mode, k3, v3)
}

func withSep(n int, sep string) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + sep + s[i:]
	}
	return s
}

// formatPrice is FormatPrice after a format change.
func (c Change) formatPrice(cents int) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	amount := fmt.Sprintf("%s.%02d", withSep(cents/100, c.Sep), cents%100)
	if c.Mode == "prefix" {
		return sign + c.Symbol + amount
	}
	return sign + amount + " " + c.Symbol
}

// discount is Discount after a round change.
func (s *Stage) discount(price int) int {
	if price <= 0 {
		return 0
	}
	exact, unit := price*s.R.Pct, s.C.Step*100
	switch s.C.Mode {
	case "nearest":
		return (exact + unit/2) / unit * s.C.Step
	case "up":
		return (exact + unit - 1) / unit * s.C.Step
	}
	return exact / unit * s.C.Step
}

var tieWords = map[string]string{
	"price-desc": "price, the most expensive first",
	"price-asc":  "price, the cheapest first",
	"name":       "name, in alphabetical order",
	"id-desc":    "id, the highest first",
}

var roundWords = map[string]string{
	"nearest": "to the nearest multiple, a half going up",
	"up":      "up to the next multiple",
	"down":    "down to the multiple below",
}

var checkWords = map[string]string{
	"qty":   "a quantity out of range",
	"name":  "a name that is too long",
	"price": "a negative price",
}

// changeMD is the stage's CHANGE.md.
func changeMD(s *Stage) string {
	c := s.C
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	p("# %s: ", s.Pkg)
	switch c.Kind {
	case "round":
		p("discounts in multiples of %d cents\n\n", c.Step)
		p("The till that pays out this stage's discounts now hands out coins of\n")
		p("%d cents only, and refuses a discount it cannot pay in them.\n\n", c.Step)
		p("Change `Discount` so that its result is a multiple of `%d` cents, found\n", c.Step)
		p("from the exact discount (the price times `discountPercent`, divided by\n")
		p("100, with no rounding) by rounding it %s.\n\n", roundWords[c.Mode])
		p("Prices of 0 or less still get no discount, and `discountPercent` stays\nas it is.\n")
	case "field":
		desc := map[string]string{
			"qty":   fmt.Sprintf("how many records have a quantity of `%d` or more", c.At),
			"price": fmt.Sprintf("how many records cost `%d` cents or more", c.At),
			"tag":   fmt.Sprintf("how many records carry the tag `%s`", c.Tag),
			"max":   "the highest price in cents among the records, 0 when there are none",
		}[c.Count]
		merge := "adds the two counts"
		if c.Count == "max" {
			merge = "keeps the larger of the two"
		}
		p("summaries carry %s\n\n", c.Field)
		p("The stock report wants to know, for this stage, %s.\n\n", desc)
		p("Add it to `Summary` as a new int field `%s`, and carry it through:\n\n", c.Field)
		p("- `Summarize` fills it in;\n")
		p("- `Merge` %s;\n", merge)
		p("- `String` writes it last, after the units, under the key `%s`: for\n", c.Key)
		p("  example `records=2 units=7 %s=1`.\n", c.Key)
	case "wrap":
		what := checkWords[c.Check]
		example := map[string]string{
			"qty":   fmt.Sprintf("record 3: quantity 0 out of range 1..%d", s.R.MaxQty),
			"name":  fmt.Sprintf("record 3: name longer than %d", s.R.MaxName),
			"price": "record 3: negative price -5",
		}[c.Check]
		p("callers must tell %s\n\n", what)
		p("The review queue sends back the records that `Validate` rejects for\n")
		p("%s, and has to tell that case from the others without\nreading the message.\n\n", what)
		p("- Declare an exported error `%s` with the text `%s`.\n", c.Sentinel, c.Text)
		p("- When `Validate` rejects a record for %s, its error\n", what)
		p("  matches `%s` with `errors.Is`, and its text is the text it has now\n", c.Sentinel)
		p("  followed by `: %s`, for example `%s: %s`.\n", c.Text, example, c.Text)
		p("- The other errors of `Validate` stay as they are and do not match\n  `%s`.\n", c.Sentinel)
	case "rename":
		key, field, _ := s.opt()
		p("option %s is now %s\n\n", key, c.New)
		p("The option `%s` is renamed `%s`, which says better what it does.\n", key, c.New)
		p("Configurations written with the old name must keep working.\n\n")
		p("- `ParseOptions` reads `%s`, and still reads `%s` as the same option.\n", c.New, key)
		if c.Conflict == "error" {
			p("- Given both, `ParseOptions` fails with the error\n  `options %s and %s both given`.\n", key, c.New)
		} else {
			p("- Given both, in either order, the value of `%s` wins.\n", c.New)
		}
		p("- `Options.String` writes `%s`, never `%s`.\n", c.New, key)
		p("- The field of `Options` keeps its name, `%s`.\n", field)
	case "default":
		key, _, def := s.opt()
		p("%s defaults to %d\n\n", key, c.Value)
		p("Measurements showed that %d is a poor default for `%s` in this stage.\n\n", def, key)
		p("- When the options leave `%s` out, it is `%d`.\n", key, c.Value)
		if c.Zero {
			p("- An explicit `%s=0` means the default too: `%d`.\n", key, c.Value)
		} else {
			p("- An explicit value is kept as given, `0` included.\n")
		}
	case "range":
		key, _, _ := s.opt()
		p("%s must be between %d and %d\n\n", key, c.Lo, c.Hi)
		p("Values of `%s` outside %d to %d made the stage's tools misbehave.\n\n", key, c.Lo, c.Hi)
		p("- `ParseOptions` rejects a `%s` below `%d` or above `%d` with the error\n", key, c.Lo, c.Hi)
		p("  `option %s: <value> not in %d..%d`, for example\n", key, c.Lo, c.Hi)
		p("  `option %s: %d not in %d..%d`.\n", key, c.Hi+1, c.Lo, c.Hi)
		p("- %d and %d themselves are allowed.\n", c.Lo, c.Hi)
	case "empty":
		p("an average of nothing\n\n")
		p("`Average` panics when it is given no records, and the stock report\n")
		p("then stops. Records tagged as samples also skew it.\n\n")
		p("- Records tagged `%s` are samples: leave them out of the average.\n", c.Tag)
		p("- When no record is left (none were given, or all are tagged `%s`),\n", c.Tag)
		p("  `Average` returns `%d`, the stage's nominal quantity.\n", c.Value)
	case "bucket":
		p("the histogram starts at %d\n\n", c.At)
		p("This stage does not stock quantities under %d, and the stock report's\n", c.At)
		p("histogram wastes its first buckets on them; the largest quantities\nfall off its end.\n\n")
		p("- Bucket 0 now holds the quantities from `%d` to %d+bucketWidth-1, bucket 1\n", c.At, c.At)
		p("  the next bucketWidth, and so on.\n")
		p("- Quantities below %d, negative ones included, go into bucket 0.\n", c.At)
		p("- Quantities past the last bucket go into the last one, `buckets-1`.\n")
	case "top":
		p("Top breaks ties by %s\n\n", strings.SplitN(tieWords[c.Tie], ",", 2)[0])
		p("`Top` keeps records of equal quantity in their input order, so the\n")
		p("report's list changes when the input is reordered.\n\n")
		p("- Records of equal quantity are ordered by %s.\n", tieWords[c.Tie])
		if c.Mode == "all" {
			p("- An `n` of 0 or less gives all the records, ordered.\n")
		} else {
			p("- An `n` of 0 or less gives no records, and does not fail.\n")
		}
	case "flag":
		p("flag %s records in bulk\n\n", c.Tag)
		p("The review queue misses two kinds of records.\n\n")
		p("- A record priced exactly `flagPrice` is flagged too.\n")
		p("- A record tagged `%s` with a quantity of `%d` or more is flagged,\n  whatever its price.\n", c.Tag, c.At)
	case "format":
		ex := c.formatPrice(123456705)
		p("prices in %s, thousands grouped\n\n", c.Symbol)
		p("The till prints this stage's prices with `FormatPrice`, and they are\nhard to read.\n\n")
		p("- Group the units in threes with `%s`: `%s`.\n", c.Sep, ex)
		if c.Mode == "prefix" {
			p("- Write the currency sign `%s` before the amount, with no space.\n", c.Symbol)
		} else {
			p("- Write the currency sign `%s` after the amount, after one space.\n", c.Symbol)
		}
		p("- A negative price starts with `-`, before everything else: `%s`.\n", c.formatPrice(-5))
		p("- An amount under 1000 units has no separator: `%s`.\n", c.formatPrice(99999))
	case "suffix":
		p("quantities in %s\n\n", c.Name)
		p("Suppliers write this stage's quantities in %s.\n\n", c.Name)
		p("- `ParseQty` reads a whole number followed by the unit `%s`, which\n", c.Unit)
		p("  multiplies it by `%d`: `3%s` is %d. Spaces around the number and\n", c.Value, c.Unit, 3*c.Value)
		p("  between it and the unit are allowed.\n")
		p("- `%s` alone, with no number, is an error, and so is a negative number\n  with the unit.\n", c.Unit)
		p("- Plain numbers read as before.\n")
	case "fee":
		p("a minimum fee of %d cents\n\n", c.Value)
		p("Small fees cost more to collect than they bring in.\n\n")
		p("- `Fee` is never less than `%d` cents,\n", c.Value)
		p("- except that a price below `%d` cents carries no fee at all.\n", c.At)
	case "tags":
		p("count tags as the report reads them\n\n")
		p("`CountTags` gives the report several lines for what is one tag.\n\n")
		p("- Tags are compared without regard to case, and counted under their\n  lower-case form.\n")
		p("- The tag `%s` is an old spelling of `%s` and counts as `%s`.\n", c.Tag, c.Canon, c.Canon)
		p("- A record counts once for a tag, however often it carries it.\n")
	}
	p("\nThe stage's existing tests must keep passing as they are.\n")
	return wrap(b.String(), 76)
}

// wrap fills the paragraphs and bullets of text to lines of at most width,
// breaking at spaces outside code spans and indenting a bullet's
// continuation lines.
func wrap(text string, width int) string {
	var joined []string
	for _, line := range strings.Split(text, "\n") {
		n := len(joined)
		if n > 0 && line != "" && joined[n-1] != "" && !strings.HasPrefix(joined[n-1], "#") &&
			!strings.HasPrefix(line, "- ") {
			joined[n-1] += " " + strings.TrimSpace(line)
			continue
		}
		joined = append(joined, line)
	}
	var out []string
	for _, line := range joined {
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		if strings.HasPrefix(strings.TrimLeft(line, " "), "- ") {
			indent += "  "
		}
		for len(line) > width {
			cut, code := -1, false
			for i := 0; i < len(line); i++ {
				if line[i] == '`' {
					code = !code
				}
				if line[i] == ' ' && !code && i > len(indent) {
					if i > width && cut > 0 {
						break
					}
					cut = i
				}
			}
			if cut < 0 {
				break
			}
			out = append(out, line[:cut])
			line = indent + line[cut+1:]
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}
