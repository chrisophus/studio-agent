package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// checkNoDirectGit parses the non-test Go files of dir and fails for each
// exec.Command or exec.CommandContext call whose program is "git", except in
// the files in skip. Each skip entry's reason must name (as TestXxx) a test
// function that exists in dir, which exercises that file's git calls under the
// property the check protects; one that names none, or a missing one, fails.
func checkNoDirectGit(t *testing.T, dir string, skip map[string]string) {
	t.Helper()
	checkSkipReasons(t, dir, skip)
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files in %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		base := filepath.Base(f)
		if _, skipped := skip[base]; strings.HasSuffix(base, "_test.go") || skipped {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "exec" {
				return true
			}
			arg := 0
			switch sel.Sel.Name {
			case "Command":
			case "CommandContext":
				arg = 1
			default:
				return true
			}
			if len(call.Args) > arg {
				if lit, ok := call.Args[arg].(*ast.BasicLit); ok && lit.Value == `"git"` {
					t.Errorf("%s: git started without Session.GitCommand", fset.Position(call.Pos()))
				}
			}
			return true
		})
	}
}

var testName = regexp.MustCompile(`\bTest[A-Za-z0-9_]*`)

// checkSkipReasons fails for each skip entry whose reason names no test
// function declared in the _test.go files of dir.
func checkSkipReasons(t *testing.T, dir string, skip map[string]string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files in %s: %v", dir, err)
	}
	declared := map[string]bool{}
	fset := token.NewFileSet()
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
				declared[fn.Name.Name] = true
			}
		}
	}
	for file, reason := range skip {
		names := testName.FindAllString(reason, -1)
		if len(names) == 0 {
			t.Errorf("%s is skipped with no test named in its reason: %q", file, reason)
		}
		for _, n := range names {
			if !declared[n] {
				t.Errorf("%s is skipped with a reason naming %s, which is not a test in %s", file, n, dir)
			}
		}
	}
}
