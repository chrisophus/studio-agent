// Command solve makes the long-migration task's change: first each stage
// package's change request, read from its CHANGE.md (change.go), then the
// migration from logx to log/slog: every call to a logx function, directly or through a variable,
// becomes the slog call with the format's keys as key and value pairs, the
// command sets a debug-level handler on standard error, and logx goes.
//
//	go run . workdir
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: solve workdir")
		os.Exit(2)
	}
	if err := migrate(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "solve:", err)
		os.Exit(1)
	}
}

func migrate(root string) error {
	if err := changeAll(root); err != nil {
		return err
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "logx") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		return rewrite(path)
	})
	if err != nil {
		return err
	}
	main := filepath.Join(root, "cmd", "pipeline", "main.go")
	src, err := os.ReadFile(main)
	if err != nil {
		return err
	}
	s := strings.Replace(string(src), "import (", "import (\n\t\"log/slog\"", 1)
	s = strings.Replace(s, "func main() {", "func main() {\n\tslog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))", 1)
	if err := writeGo(main, []byte(s)); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(root, "logx"))
}

var levels = map[string]string{"Debugf": "Debug", "Infof": "Info", "Warnf": "Warn", "Errorf": "Error"}

type edit struct {
	start, end int
	text       string
}

func rewrite(path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	const imp = `"example.com/pipeline/logx"`
	if !bytes.Contains(src, []byte(imp)) {
		return nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return err
	}
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	text := func(n ast.Node) string { return string(src[off(n.Pos()):off(n.End())]) }
	logxFunc := func(e ast.Expr) string {
		if sel, ok := e.(*ast.SelectorExpr); ok {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "logx" {
				return sel.Sel.Name
			}
		}
		return ""
	}
	// The variables that hold a logx function.
	bound := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			for i, v := range n.Values {
				if levels[logxFunc(v)] != "" {
					bound[n.Names[i].Name] = true
				}
			}
		case *ast.AssignStmt:
			for i, v := range n.Rhs {
				if levels[logxFunc(v)] != "" {
					bound[n.Lhs[i].(*ast.Ident).Name] = true
				}
			}
		}
		return true
	})
	var edits []edit
	var bad error
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			fn := logxFunc(n.Fun)
			id, isIdent := n.Fun.(*ast.Ident)
			if levels[fn] == "" && !(isIdent && bound[id.Name]) {
				return true
			}
			name := text(n.Fun)
			if fn != "" {
				name = "slog." + levels[fn]
			}
			msg, keys, err := message(n.Args[0], text)
			if err != nil {
				bad = fmt.Errorf("%s: %w", fset.Position(n.Pos()), err)
				return false
			}
			if len(keys) != len(n.Args)-1 {
				bad = fmt.Errorf("%s: %d keys for %d values", fset.Position(n.Pos()), len(keys), len(n.Args)-1)
				return false
			}
			parts := []string{msg}
			for i, k := range keys {
				parts = append(parts, strconv.Quote(k), text(n.Args[i+1]))
			}
			edits = append(edits, edit{off(n.Pos()), off(n.End()), name + "(" + strings.Join(parts, ", ") + ")"})
			return false
		case *ast.SelectorExpr:
			fn := logxFunc(n)
			switch {
			case levels[fn] != "":
				edits = append(edits, edit{off(n.Pos()), off(n.End()), "slog." + levels[fn]})
			case fn == "Func":
				edits = append(edits, edit{off(n.Pos()), off(n.End()), "func(string, ...any)"})
			case fn != "":
				bad = fmt.Errorf("%s: logx.%s", fset.Position(n.Pos()), fn)
			}
			return false
		}
		return true
	})
	if bad != nil {
		return bad
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	out := append([]byte(nil), src...)
	for _, e := range edits {
		out = append(out[:e.start:e.start], append([]byte(e.text), out[e.end:]...)...)
	}
	out = bytes.Replace(out, []byte(imp), []byte(`"log/slog"`), 1)
	return writeGo(path, out)
}

var keyVerb = regexp.MustCompile(`\s*(\w+)=%[a-z]$`)

// message is the source of the slog message for a format: the format
// without its key=%v pairs and wrapped error, whose keys it returns. In a
// format built by concatenation only the last literal holds keys.
func message(format ast.Expr, text func(ast.Node) string) (string, []string, error) {
	prefix := ""
	last := format
	if b, ok := format.(*ast.BinaryExpr); ok && b.Op == token.ADD {
		prefix, last = text(b.X), b.Y
	}
	lit, ok := last.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		if prefix == "" {
			return "", nil, fmt.Errorf("format %s is not a literal", text(format))
		}
		return text(format), nil, nil
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", nil, err
	}
	var keys []string
	if t, ok := strings.CutSuffix(s, ": %w"); ok {
		s, keys = t, []string{"err"}
	}
	for {
		m := keyVerb.FindStringSubmatchIndex(s)
		if m == nil {
			break
		}
		keys = append([]string{s[m[2]:m[3]]}, keys...)
		s = s[:m[0]]
	}
	if strings.Contains(s, "%") {
		return "", nil, fmt.Errorf("format %q has a verb outside key=value", s)
	}
	switch {
	case prefix == "":
		return strconv.Quote(s), keys, nil
	case s == "":
		return prefix, keys, nil
	}
	return prefix + " + " + strconv.Quote(s), keys, nil
}

func writeGo(path string, src []byte) error {
	out, err := format.Source(src)
	if err != nil {
		return fmt.Errorf("%s: %w\n%s", path, err, src)
	}
	return os.WriteFile(path, out, 0o644)
}
