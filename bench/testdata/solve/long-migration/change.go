package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// changeAll makes the change request in each stage's CHANGE.md, reading
// the request's names and numbers from its text.
func changeAll(root string) error {
	mds, err := filepath.Glob(filepath.Join(root, "stages", "*", "CHANGE.md"))
	if err != nil {
		return err
	}
	if len(mds) != 40 {
		return fmt.Errorf("%d change requests", len(mds))
	}
	for _, md := range mds {
		if err := change(filepath.Dir(md)); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(filepath.Dir(md)), err)
		}
	}
	return nil
}

// pkgSrc is a stage's rules.go and options.go, edited in memory.
type pkgSrc struct {
	files map[string]string
	err   error
}

// replace replaces old, which must occur once in the file, with new.
func (p *pkgSrc) replace(file, old, new string) {
	if p.err != nil {
		return
	}
	if n := strings.Count(p.files[file], old); n != 1 {
		p.err = fmt.Errorf("%s has %q %d times", file, old, n)
		return
	}
	p.files[file] = strings.Replace(p.files[file], old, new, 1)
}

// replaceFunc replaces the declaration of the function name with src.
func (p *pkgSrc) replaceFunc(file, name, src string) {
	if p.err != nil {
		return
	}
	s := p.files[file]
	start := strings.Index(s, "\nfunc "+name+"(")
	end := strings.Index(s[start+1:], "\n}\n")
	if start < 0 || end < 0 {
		p.err = fmt.Errorf("%s has no func %s", file, name)
		return
	}
	p.files[file] = s[:start+1] + strings.TrimSpace(src) + s[start+1+end+2:]
}

// must is the first group of re in text.
func must(text, re string) string {
	m := regexp.MustCompile(re).FindStringSubmatch(text)
	if m == nil {
		panic(fmt.Sprintf("no %s in the change request", re))
	}
	return m[1]
}

func change(dir string) (err error) {
	b, err := os.ReadFile(filepath.Join(dir, "CHANGE.md"))
	if err != nil {
		return err
	}
	md := strings.Join(strings.Fields(string(b)), " ")
	p := &pkgSrc{files: map[string]string{}}
	for _, f := range []string{"rules.go", "options.go"} {
		src, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			return err
		}
		p.files[f] = string(src)
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	title := must(md, `^# \w+: (.*?) [A-Z`+"`"+`]`)
	// field is the Options field that the option key is read into.
	field := func(key string) string {
		return must(p.files["options.go"], `(?s)case "`+key+`":.*?\so\.(\w+) = n`)
	}
	switch {
	case strings.HasPrefix(title, "discounts in multiples of"):
		step := must(md, "a multiple of `(\\d+)` cents")
		ret := map[string]string{
			"to the nearest multiple": "(exact + unit/2) / unit * " + step,
			"up to the next multiple": "(exact + unit - 1) / unit * " + step,
			"down to the multiple":    "exact / unit * " + step,
		}
		round := must(md, "by rounding it (to the nearest multiple|up to the next multiple|down to the multiple)")
		p.replace("rules.go", "\treturn price * discountPercent / 100\n",
			"\texact := price * discountPercent // in hundredths of a cent\n\tunit := "+step+" * 100\n\treturn "+ret[round]+"\n")
	case strings.HasPrefix(title, "summaries carry"):
		name := must(md, "new int field `(\\w+)`")
		key := must(md, "under the key `(\\w+)`")
		var count, merge string
		switch {
		case strings.Contains(md, "have a quantity of"):
			count = "if r.Qty >= " + must(md, "have a quantity of `(\\d+)` or more") + " {\ns." + name + "++\n}"
		case strings.Contains(md, "records cost"):
			count = "if r.Price >= " + must(md, "records cost `(\\d+)` cents or more") + " {\ns." + name + "++\n}"
		case strings.Contains(md, "carry the tag"):
			count = "if r.HasTag(\"" + must(md, "carry the tag `(\\w+)`") + "\") {\ns." + name + "++\n}"
		case strings.Contains(md, "the highest price"):
			count = "s." + name + " = max(s." + name + ", r.Price)"
		default:
			return fmt.Errorf("what does %s count?", name)
		}
		merge = "a." + name + " + b." + name
		if strings.Contains(md, "keeps the larger") {
			merge = "max(a." + name + ", b." + name + ")"
		}
		p.replace("options.go", "Units   int // their quantities added up\n", "Units   int // their quantities added up\n"+name+" int\n")
		p.replace("options.go", "\t\ts.Units += r.Qty\n", "\t\ts.Units += r.Qty\n"+count+"\n")
		p.replace("options.go", "Units: a.Units + b.Units}", "Units: a.Units + b.Units, "+name+": "+merge+"}")
		p.replace("options.go", `"records=%d units=%d", s.Records, s.Units)`, `"records=%d units=%d `+key+`=%d", s.Records, s.Units, s.`+name+`)`)
	case strings.HasPrefix(title, "callers must tell"):
		name := must(md, "exported error `(\\w+)`")
		text := must(md, "with the text `([^`]+)`")
		lines := map[string]string{
			"a quantity out of range": `"record %d: quantity %d out of range 1..%d", r.ID, r.Qty, maxQty`,
			"a name that is too long": `"record %d: name longer than %d", r.ID, maxNameLen`,
			"a negative price":        `"record %d: negative price %d", r.ID, r.Price`,
		}
		old := lines[must(md, "rejects a record for (a quantity out of range|a name that is too long|a negative price)")]
		p.replace("rules.go", "import (\n", "import (\n\t\"errors\"\n")
		p.replace("rules.go", "// Validate reports", fmt.Sprintf("// %s is the error of a record that Validate rejects for this.\nvar %s = errors.New(%q)\n\n// Validate reports", name, name, text))
		p.replace("rules.go", old+")", strings.Replace(old, `", r.ID`, `: %w", r.ID`, 1)+", "+name+")")
	case strings.HasPrefix(title, "option "):
		old, new := must(md, "option `(\\w+)` is renamed"), must(md, "is renamed `(\\w+)`")
		f := field(old)
		read := "\t\t\to." + f + " = n\n"
		if strings.Contains(md, "both given") {
			p.replace("options.go", "\to := defaults\n", "\to := defaults\n\tseen := map[string]bool{}\n")
			read = "\t\t\tseen[k] = true\n\t\t\tif seen[\"" + old + "\"] && seen[\"" + new + "\"] {\n" +
				"\t\t\t\treturn Options{}, fmt.Errorf(\"options " + old + " and " + new + " both given\")\n\t\t\t}\n" + read
		} else {
			p.replace("options.go", "\to := defaults\n", "\to := defaults\n\tnewSeen := false\n")
			read = "\t\t\tif k == \"" + new + "\" {\n\t\t\t\tnewSeen = true\n\t\t\t} else if newSeen {\n\t\t\t\tcontinue\n\t\t\t}\n" + read
		}
		p.replace("options.go", "case \""+old+"\":", "case \""+old+"\", \""+new+"\":")
		p.replace("options.go", "\t\t\to."+f+" = n\n", read)
		p.replace("options.go", old+"=%d", new+"=%d")
	case strings.Contains(title, " defaults to "):
		key, value := must(md, "leave `(\\w+)` out"), must(md, "out, it is `(\\d+)`")
		f := field(key)
		def := must(p.files["options.go"], "var defaults = Options{.*\\b"+f+`: (\d+)`)
		p.replace("options.go", f+": "+def, f+": "+value)
		if strings.Contains(md, "means the default too") {
			p.replace("options.go", "\t\t\to."+f+" = n\n", "\t\t\tif n == 0 {\n\t\t\t\tn = defaults."+f+"\n\t\t\t}\n\t\t\to."+f+" = n\n")
		}
	case strings.Contains(title, " must be between "):
		key := must(md, "rejects a `(\\w+)`")
		lo, hi := must(md, "below `(\\d+)`"), must(md, "above `(\\d+)`")
		f := field(key)
		p.replace("options.go", "\t\t\to."+f+" = n\n", "\t\t\tif n < "+lo+" || n > "+hi+" {\n\t\t\t\treturn Options{}, fmt.Errorf(\"option "+key+": %d not in "+lo+".."+hi+"\", n)\n\t\t\t}\n\t\t\to."+f+" = n\n")
	case title == "an average of nothing":
		tag, value := must(md, "Records tagged `(\\w+)` are samples"), must(md, "`Average` returns `(\\d+)`")
		p.replaceFunc("rules.go", "Average", `
func Average(rs []rec.Record) int {
	total, n := 0, 0
	for _, r := range rs {
		if r.HasTag("`+tag+`") {
			continue
		}
		total += r.Qty
		n++
	}
	if n == 0 {
		return `+value+`
	}
	return total / n
}`)
	case strings.HasPrefix(title, "the histogram starts at"):
		start := must(md, "quantities from `(\\d+)`")
		p.replace("rules.go", "\treturn qty / bucketWidth\n", "\tif qty < "+start+" {\n\t\treturn 0\n\t}\n\treturn min((qty-"+start+")/bucketWidth, buckets-1)\n")
	case strings.HasPrefix(title, "Top breaks ties by"):
		less := map[string]string{
			"price, the most expensive first": "out[i].Price > out[j].Price",
			"price, the cheapest first":       "out[i].Price < out[j].Price",
			"name, in alphabetical order":     "out[i].Name < out[j].Name",
			"id, the highest first":           "out[i].ID > out[j].ID",
		}[must(md, "equal quantity are ordered by (.*?)\\. ")]
		small := "return nil"
		if strings.Contains(md, "gives all the records") {
			small = "n = len(out)"
		}
		p.replaceFunc("rules.go", "Top", `
func Top(rs []rec.Record, n int) []rec.Record {
	out := append([]rec.Record(nil), rs...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Qty != out[j].Qty {
			return out[i].Qty > out[j].Qty
		}
		return `+less+`
	})
	if n < 1 {
		`+small+`
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}`)
	case strings.HasPrefix(title, "flag "):
		tag, qty := must(md, "A record tagged `(\\w+)`"), must(md, "with a quantity of `(\\d+)` or more")
		p.replace("rules.go", "\treturn r.Price > flagPrice\n", "\treturn r.Price >= flagPrice || r.HasTag(\""+tag+"\") && r.Qty >= "+qty+"\n")
	case strings.HasPrefix(title, "prices in"):
		sep := must(md, "in threes with `([^`]+)`")
		sym := must(md, "currency sign `([^`]+)`")
		amount := "sign + " + fmt.Sprintf("%q", sym) + " + amount"
		if strings.Contains(md, "after the amount") {
			amount = "sign + amount + \" " + sym + "\""
		}
		p.replaceFunc("rules.go", "FormatPrice", `
func FormatPrice(cents int) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	units := strconv.Itoa(cents / 100)
	for i := len(units) - 3; i > 0; i -= 3 {
		units = units[:i] + `+fmt.Sprintf("%q", sep)+` + units[i:]
	}
	amount := fmt.Sprintf("%s.%02d", units, cents%100)
	return `+amount+`
}`)
	case strings.HasPrefix(title, "quantities in"):
		unit, mult := must(md, "followed by the unit `(\\w+)`"), must(md, "multiplies it by `(\\d+)`")
		p.replaceFunc("rules.go", "ParseQty", `
func ParseQty(s string) (int, error) {
	t := strings.TrimSpace(s)
	mult := 1
	if u, ok := strings.CutSuffix(t, "`+unit+`"); ok {
		t, mult = strings.TrimSpace(u), `+mult+`
	}
	n, err := strconv.Atoi(t)
	if err != nil {
		return 0, fmt.Errorf("quantity %q: %w", s, err)
	}
	if n < 0 {
		return 0, fmt.Errorf("quantity %q is negative", s)
	}
	return n * mult, nil
}`)
	case strings.HasPrefix(title, "a minimum fee of"):
		least, free := must(md, "never less than `(\\d+)` cents"), must(md, "a price below `(\\d+)` cents")
		p.replace("rules.go", "\treturn price * feeBasisPoints / 10000\n", "\tif price < "+free+" {\n\t\treturn 0\n\t}\n\treturn max("+least+", price*feeBasisPoints/10000)\n")
	case title == "count tags as the report reads them":
		alias, canon := must(md, "The tag `(\\w+)` is an old spelling"), must(md, "old spelling of `(\\w+)`")
		p.replaceFunc("rules.go", "CountTags", `
func CountTags(rs []rec.Record) map[string]int {
	counts := map[string]int{}
	for _, r := range rs {
		seen := map[string]bool{}
		for _, t := range r.Tags {
			t = strings.ToLower(t)
			if t == "`+alias+`" {
				t = "`+canon+`"
			}
			if !seen[t] {
				seen[t] = true
				counts[t]++
			}
		}
	}
	return counts
}`)
	default:
		return fmt.Errorf("a change request I do not know: %q", title)
	}
	if p.err != nil {
		return p.err
	}
	for f, src := range p.files {
		if err := writeGo(filepath.Join(dir, f), []byte(src)); err != nil {
			return err
		}
	}
	return nil
}
