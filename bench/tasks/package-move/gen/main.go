// Command gen writes the starting repository of the package-move benchmark
// task from the templates beside it: one Go package, core, of about 120
// files and 30k lines, in which 25 record types and 20 configuration types
// are used at about 3,000 places, and the hidden tests of the two packages
// the types are to move to. The same flags always give the same files.
//
//	go run . -out repo -hidden dir
package main

import (
	"bytes"
	"embed"
	"flag"
	"fmt"
	"go/format"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/template"
)

//go:embed templates
var templates embed.FS

var (
	recNames = []string{"Account", "Invoice", "Payment", "Refund", "Customer", "Vendor", "Order", "Shipment",
		"Product", "Receipt", "Voucher", "Credit", "Debit", "Transfer", "Adjustment", "Budget", "Contract",
		"Quote", "Expense", "Deposit", "Withdrawal", "Statement", "Settlement", "Subscription", "Reminder"}
	cfgNames = []string{"Limits", "Retry", "Timeouts", "Rates", "Rounding", "Currency", "Calendar", "Fees",
		"Discounts", "Taxes", "Audit", "Notify", "Batch", "Export", "Import", "Policy", "Quota", "Schedule",
		"Locale", "Archive"}
	kinds = []string{"Sum", "Pick", "Describe", "Mark", "Combine", "Group"}
)

const (
	services       = 15 // service files, each with a test file
	funcsPerFile   = 20
	helpersPerFile = 34
)

// Rec is a record type; its Total is Amount*Qty + K.
type Rec struct {
	Name, Lower string
	K           int
}

// Cfg is a configuration type.
type Cfg struct {
	Name, Lower string
	Max, Ratio  int
}

// Fn is one service function.
type Fn struct {
	Name, Kind string
	R, R2, C   string
	Lower      string // of R
	A          int
}

// Row is one case of a helper's test.
type Row struct {
	In   int
	Want string // Go source
}

// Helper is one function of plain arithmetic or text.
type Helper struct {
	Name               string
	Kind               int
	M, A, Lo, Hi, S, W int
	P                  string
	Rows               []Row
}

// Svc is one service file.
type Svc struct {
	Num     string
	Funcs   []Fn
	Helpers []Helper
}

// Call is one call the command makes.
type Call struct {
	Kind, Fn, R, C string
	ID, Amount     int
}

func main() {
	out := flag.String("out", "", "the directory the repository is written to")
	hidden := flag.String("hidden", "", "the directory the hidden tests are written to")
	flag.Parse()
	if *out == "" || *hidden == "" {
		fmt.Fprintln(os.Stderr, "usage: gen -out dir -hidden dir")
		os.Exit(2)
	}
	if err := generate(*out, *hidden); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func generate(out, hidden string) error {
	rng := rand.New(rand.NewPCG(106, 2026))
	var recs []Rec
	for _, n := range recNames {
		recs = append(recs, Rec{Name: n, Lower: strings.ToLower(n), K: 3 + rng.IntN(95)})
	}
	var cfgs []Cfg
	for _, n := range cfgNames {
		cfgs = append(cfgs, Cfg{Name: n, Lower: strings.ToLower(n), Max: 50 + 10*rng.IntN(46), Ratio: 2 + rng.IntN(8)})
	}
	var svcs []Svc
	var calls []Call
	count := 0
	for k := 1; k <= services; k++ {
		s := Svc{Num: fmt.Sprintf("%02d", k)}
		for j := 0; j < funcsPerFile; j++ {
			r, c := recs[(count*7+3)%len(recs)], cfgs[(count*3+1)%len(cfgs)]
			kind := kinds[j%len(kinds)]
			f := Fn{Kind: kind, R: r.Name, R2: recs[(count*7+10)%len(recs)].Name, C: c.Name, Lower: r.Lower,
				A: 2 + rng.IntN(40), Name: fmt.Sprintf("%s%sF%s%02d", kind, r.Name, s.Num, j)}
			s.Funcs = append(s.Funcs, f)
			if j == 0 || j == 2 || j == 3 {
				calls = append(calls, Call{Kind: kind, Fn: f.Name, R: r.Name, C: c.Name, ID: 10*k + j, Amount: 5 + rng.IntN(90)})
			}
			count++
		}
		for j := 0; j < helpersPerFile; j++ {
			s.Helpers = append(s.Helpers, helper(rng, s.Num, j))
		}
		svcs = append(svcs, s)
	}

	tmpl, err := template.ParseFS(templates, "templates/*.tmpl")
	if err != nil {
		return err
	}
	render := func(dir, path, name string, data any) error {
		var b bytes.Buffer
		if err := tmpl.ExecuteTemplate(&b, name+".tmpl", data); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		src := b.Bytes()
		if strings.HasSuffix(path, ".go") {
			if src, err = format.Source(src); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		return write(filepath.Join(dir, path), src)
	}
	for _, f := range []struct{ path, tmpl string }{
		{"go.mod", "go.mod"}, {"core/doc.go", "doc.go"}, {"core/book.go", "book.go"}, {"core/book_test.go", "book_test.go"},
	} {
		if err := render(out, f.path, f.tmpl, nil); err != nil {
			return err
		}
	}
	if err := render(out, "cmd/books/main.go", "main.go", map[string]any{"Calls": calls}); err != nil {
		return err
	}
	for _, r := range recs {
		if err := render(out, "core/rec_"+r.Lower+".go", "rec.go", r); err != nil {
			return err
		}
		if err := render(out, "core/rec_"+r.Lower+"_test.go", "rec_test.go", r); err != nil {
			return err
		}
	}
	for _, c := range cfgs {
		if err := render(out, "core/cfg_"+c.Lower+".go", "cfg.go", c); err != nil {
			return err
		}
		if err := render(out, "core/cfg_"+c.Lower+"_test.go", "cfg_test.go", c); err != nil {
			return err
		}
	}
	for _, s := range svcs {
		if err := render(out, "core/svc"+s.Num+".go", "svc.go", s); err != nil {
			return err
		}
		if err := render(out, "core/svc"+s.Num+"_test.go", "svc_test.go", s); err != nil {
			return err
		}
	}
	if err := render(hidden, "model/model_hidden_test.go", "hidden_model_test.go", map[string]any{"Recs": recs}); err != nil {
		return err
	}
	if err := render(hidden, "config/config_hidden_test.go", "hidden_config_test.go", map[string]any{"Cfgs": cfgs}); err != nil {
		return err
	}
	var types strings.Builder
	for _, r := range recs {
		types.WriteString("model " + r.Name + "\n")
	}
	for _, c := range cfgs {
		types.WriteString("config " + c.Name + "\n")
	}
	if err := write(filepath.Join(hidden, "types.txt"), []byte(types.String())); err != nil {
		return err
	}
	return writeTestNames(out, hidden)
}

// helper draws helper number j of service file num, with the expected value
// of each row of its test.
func helper(rng *rand.Rand, num string, j int) Helper {
	h := Helper{Kind: j % 4, M: 5 + rng.IntN(60), A: 1 + rng.IntN(30), Lo: -rng.IntN(50), Hi: 100 + rng.IntN(900),
		S: 3 + rng.IntN(6), W: 4 + rng.IntN(5), P: string(rune('a'+rng.IntN(26))) + "-"}
	h.Name = fmt.Sprintf("%s%s%02d", []string{"bucket", "clamp", "spread", "pad"}[h.Kind], num, j)
	for _, n := range []int{-7, 0, 3, 41, 1000, -250} {
		var want string
		switch h.Kind {
		case 0:
			if n < 0 {
				n = -n
			}
			want = strconv.Itoa(n % h.M)
		case 1:
			v := n + h.A
			switch {
			case v > h.Hi:
				v = h.Hi
			case v < h.Lo:
				v = h.Lo
			}
			want = strconv.Itoa(v)
		case 2:
			sum := 0
			for i := 0; i < h.S; i++ {
				sum += n*i + h.A
				if sum > h.Hi {
					sum -= h.Hi
				}
			}
			want = strconv.Itoa(sum)
		default:
			s := strconv.Itoa(n)
			for len(s) < h.W {
				s = "0" + s
			}
			want = strconv.Quote(h.P + s)
		}
		h.Rows = append(h.Rows, Row{In: n, Want: want})
	}
	return h
}

// writeTestNames records the names of the original tests in the hidden
// directory, so that the check can see that none was dropped.
func writeTestNames(out, hidden string) error {
	var names []string
	err := filepath.WalkDir(filepath.Join(out, "core"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "func Test") {
				names = append(names, line[len("func "):strings.Index(line, "(")])
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(names)
	return write(filepath.Join(hidden, "tests.txt"), []byte(strings.Join(names, "\n")+"\n"))
}

func write(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
