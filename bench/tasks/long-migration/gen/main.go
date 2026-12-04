// Command gen writes the starting repository of the long-migration
// benchmark task from the templates beside it, with each stage package's
// change request (CHANGE.md), and the hidden tests its check
// copies into the repository: the app's test and inputs (app/) and each
// stage's test of its change request (stages/). The same flags always give
// the same files.
//
//	go run . -out repo -hidden dir
package main

import (
	"bytes"
	"embed"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
)

//go:embed templates
var templates embed.FS

// Stage is one generated stage package and the constants its template uses.
type Stage struct {
	Pkg, Kind                             string
	Factor, Limit, Every, Rem             int
	Percent, Ceiling, Shift, Width, Least int
	High                                  int
	Tag, Drop, Key                        string
	R                                     Rules  // the helpers' constants
	C                                     Change // the change request
}

// Site is one log call of the generated code, as the hidden test expects
// it after the migration.
type Site struct {
	Pos, Msg, Keys string
	Level          int
}

var (
	kinds = []string{"scale", "price", "label", "tag", "audit"}
	vocab = []string{"red", "green", "blue", "bulk", "sale", "new", "old", "eco"}
)

func stages() []Stage {
	var list []Stage
	for i := 0; i < 40; i++ {
		k := i / len(kinds)
		s := Stage{Kind: kinds[i%len(kinds)]}
		s.Pkg = fmt.Sprintf("%s%02d", s.Kind, i+1)
		switch s.Kind {
		case "scale":
			s.Factor, s.Limit, s.Every, s.Rem = 2+k%2, 400+50*k, 5+k%4, k%5
		case "price":
			s.Percent, s.Ceiling = 3+k, 15000+1000*k
		case "label":
			s.Shift, s.Width, s.Every, s.Rem = 1+(3*k)%25, 14-k, 6+k%3, (k+1)%5
		case "tag":
			s.Tag, s.Drop, s.Least, s.Every, s.Rem = fmt.Sprintf("t%02d", i+1), vocab[k], 10+5*k, 7+k%3, k%6
		case "audit":
			s.Key, s.High, s.Every, s.Rem = []string{"id", "qty", "price", "name"}[k%4], 8000+1000*k, 8+k%4, k%7
		}
		list = append(list, s)
	}
	return list
}

func main() {
	out := flag.String("out", "", "the directory the repository is written to")
	hidden := flag.String("hidden", "", "the directory the hidden tests and inputs are written to")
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
	tmpl, err := template.ParseFS(templates, "templates/*.tmpl")
	if err != nil {
		return err
	}
	render := func(dir, path, name string, data any) error {
		var b bytes.Buffer
		if err := tmpl.ExecuteTemplate(&b, name+".tmpl", data); err != nil {
			return err
		}
		src := b.Bytes()
		if strings.HasSuffix(path, ".go") {
			if src, err = format.Source(src); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}
		return write(filepath.Join(dir, path), src)
	}
	all := stages()
	if err := drawChanges(all); err != nil {
		return err
	}
	files := []struct{ path, tmpl string }{
		{"go.mod", "go.mod"},
		{"logx/logx.go", "logx.go"},
		{"rec/rec.go", "rec.go"},
		{"rec/rec_test.go", "rec_test.go"},
		{"app/app.go", "app.go"},
		{"app/app_test.go", "app_test.go"},
		{"cmd/pipeline/main.go", "main.go"},
	}
	for _, s := range all {
		dir := "stages/" + s.Pkg + "/"
		files = append(files, struct{ path, tmpl string }{dir + s.Pkg + ".go", s.Kind + ".go"},
			struct{ path, tmpl string }{dir + s.Pkg + "_test.go", s.Kind + "_test.go"},
			struct{ path, tmpl string }{dir + "rules.go", "rules.go"},
			struct{ path, tmpl string }{dir + "rules_test.go", "rules_test.go"},
			struct{ path, tmpl string }{dir + "options.go", "options.go"},
			struct{ path, tmpl string }{dir + "options_test.go", "options_test.go"})
		if err := write(filepath.Join(out, dir, "CHANGE.md"), []byte(changeMD(&s))); err != nil {
			return err
		}
		src, err := format.Source([]byte(hiddenTest(&s)))
		if err != nil {
			return fmt.Errorf("%s hidden test: %w", s.Pkg, err)
		}
		if err := write(filepath.Join(hidden, dir, "change_hidden_test.go"), src); err != nil {
			return err
		}
	}
	data := map[string]any{"Stages": all}
	var sites []Site
	for _, f := range files {
		d := any(data)
		if strings.HasPrefix(f.path, "stages/") {
			d = all[indexOf(all, strings.Split(f.path, "/")[1])]
		}
		if err := render(out, f.path, f.tmpl, d); err != nil {
			return err
		}
		if strings.HasSuffix(f.path, ".go") && !strings.HasSuffix(f.path, "_test.go") && !strings.HasPrefix(f.path, "logx/") {
			found, err := logSites(filepath.Join(out, f.path), f.path)
			if err != nil {
				return err
			}
			sites = append(sites, found...)
		}
	}
	if len(sites) < 250 {
		return fmt.Errorf("only %d log calls", len(sites))
	}
	if err := write(filepath.Join(out, "app/testdata/sample.csv"), input(1, 40)); err != nil {
		return err
	}
	for i := 1; i <= 3; i++ {
		if err := write(filepath.Join(hidden, "app", "testdata", "hidden", fmt.Sprintf("in%d.csv", i)), input(uint64(i+1), 60)); err != nil {
			return err
		}
	}
	// An even sample of 20 of the call sites.
	var sample []Site
	for i := 0; i < 20; i++ {
		sample = append(sample, sites[i*len(sites)/20])
	}
	return render(filepath.Join(hidden, "app"), "longmigration_hidden_test.go", "hidden_test.go", map[string]any{"Sample": sample})
}

func indexOf(all []Stage, pkg string) int {
	for i, s := range all {
		if s.Pkg == pkg {
			return i
		}
	}
	panic(pkg)
}

func write(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

var levels = map[string]int{"Debugf": -4, "Infof": 0, "Warnf": 4, "Errorf": 8}

// logSites finds the logx calls in a file, direct or through a variable
// that holds a logx function, and what their slog form logs.
func logSites(path, name string) ([]Site, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	consts := map[string]string{}
	bound := map[string]string{}
	logxFunc := func(e ast.Expr) string {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "logx" {
				if _, ok := levels[sel.Sel.Name]; ok {
					return sel.Sel.Name
				}
			}
		}
		return ""
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for i, v := range n.Values {
				if lit, ok := v.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					consts[n.Names[i].Name], _ = strconv.Unquote(lit.Value)
				}
				if fn := logxFunc(v); fn != "" {
					bound[n.Names[i].Name] = fn
				}
			}
		case *ast.AssignStmt:
			for i, v := range n.Rhs {
				if fn := logxFunc(v); fn != "" {
					bound[n.Lhs[i].(*ast.Ident).Name] = fn
				}
			}
		}
		return true
	})
	var eval func(e ast.Expr) (string, bool)
	eval = func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		case *ast.Ident:
			s, ok := consts[e.Name]
			return s, ok
		case *ast.BinaryExpr:
			a, ok1 := eval(e.X)
			b, ok2 := eval(e.Y)
			return a + b, ok1 && ok2 && e.Op == token.ADD
		}
		return "", false
	}
	var sites []Site
	var bad error
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fn := logxFunc(call.Fun)
		if id, ok := call.Fun.(*ast.Ident); ok && fn == "" {
			fn = bound[id.Name]
		}
		if fn == "" {
			return true
		}
		pos := fset.Position(call.Pos())
		where := fmt.Sprintf("%s:%d", name, pos.Line)
		format, ok := eval(call.Args[0])
		if !ok {
			bad = fmt.Errorf("%s: the format is not a constant", where)
			return false
		}
		msg, keys := SplitFormat(format)
		if strings.Contains(msg, "%") || len(keys) != len(call.Args)-1 {
			bad = fmt.Errorf("%s: format %q does not fit the message and key=value form", where, format)
			return false
		}
		sites = append(sites, Site{Pos: where, Msg: msg, Keys: strings.Join(keys, ","), Level: levels[fn]})
		return true
	})
	return sites, bad
}

var keyVerb = regexp.MustCompile(`\s*(\w+)=%[a-z]$`)

// SplitFormat splits "message key=%d other=%q: %w" into the message and the
// keys, err for the wrapped error.
func SplitFormat(format string) (string, []string) {
	var keys []string
	if s, ok := strings.CutSuffix(format, ": %w"); ok {
		format, keys = s, []string{"err"}
	}
	for {
		m := keyVerb.FindStringSubmatchIndex(format)
		if m == nil {
			break
		}
		keys = append([]string{format[m[2]:m[3]]}, keys...)
		format = format[:m[0]]
	}
	return strings.TrimSpace(format), keys
}

// input is a file of n records for the program, with a comment, a blank
// line and a line it cannot read among them.
func input(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, 42))
	var b bytes.Buffer
	b.WriteString("# id,name,qty,price,tags\n")
	id := 0
	bad := 1 + r.IntN(n-1)
	for i := 0; i < n; i++ {
		if i == bad {
			b.WriteString("\n" + strconv.Itoa(id+1) + ",broken,many,100,\n")
		}
		id += 1 + r.IntN(3)
		name := make([]byte, 6+r.IntN(11))
		for j := range name {
			name[j] = byte('a' + r.IntN(26))
		}
		price := 0
		if r.IntN(10) > 0 {
			price = 100 + r.IntN(19901)
		}
		var tags []string
		for _, j := range r.Perm(len(vocab))[:r.IntN(4)] {
			tags = append(tags, vocab[j])
		}
		fmt.Fprintf(&b, "%d,%s,%d,%d,%s\n", id, name, 1+r.IntN(40), price, strings.Join(tags, "|"))
	}
	return b.Bytes()
}
