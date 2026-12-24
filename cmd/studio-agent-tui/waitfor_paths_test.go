package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// TestWaitForTakesNoFullTempPath fails when a test waits on screen for a full
// path derived from t.TempDir() or a rig's cwd. The screen shortens long
// directories to fit the footer, so the full path is never drawn where the
// temporary directory's path is long (TMPDIR of 60 or more characters, as
// pre-push and CI run it). Wait for filepath.Base(dir), and check the full
// value in the model (second.m.sessionCwd).
func TestWaitForTakesNoFullTempPath(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "waitFor" && sel.Sel.Name != "waitForAfter") {
				return true
			}
			// waitForAfter(mark, want): both are screen text.
			for _, arg := range call.Args {
				if bad := fullPathIn(arg); bad != "" {
					t.Errorf("%s: %s waits for the full path %s; wait for filepath.Base(...) and check the value in the model",
						fset.Position(arg.Pos()), sel.Sel.Name, bad)
				}
			}
			return true
		})
	}
}

// fullPathIn names the first full directory path in e that is not wrapped in
// filepath.Base or shortDir (which shortens it as the footer does).
func fullPathIn(e ast.Expr) string {
	found := ""
	var walk func(n ast.Node) bool
	walk = func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			switch fn := x.Fun.(type) {
			case *ast.SelectorExpr:
				if fn.Sel.Name == "Base" {
					return false
				}
				if fn.Sel.Name == "TempDir" {
					found = "from TempDir()"
					return false
				}
			case *ast.Ident:
				if fn.Name == "shortDir" {
					return false
				}
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "cwd" {
				found = "in .cwd"
				return false
			}
		}
		return true
	}
	ast.Inspect(e, walk)
	return found
}
