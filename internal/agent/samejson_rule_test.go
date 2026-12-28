package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoByteComparisonOfRawMessages enforces the design rule that "is this the
// same message, or how much did an edit change it" is answered only through
// sameJSON/canonicalJSON (samejson.go), because another program may have
// written one side and Go and Python escape strings differently. Raw bytes are
// right for "what exactly is sent to the model" (printOf, fingerprint,
// totalBytes, estimateTokens), and those do not compare messages. It fails on bytes.Equal, or a string(...)
// conversion used as a map key, applied to a json.RawMessage.
func TestNoByteComparisonOfRawMessages(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, name := range files {
		if name == "samejson.go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range rawMessageByteUses(t, name, src) {
			t.Errorf("%s: %s; compare with sameJSON or key with canonicalJSON", name, p)
		}
	}
}

func rawMessageByteUses(t *testing.T, name string, src []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Names declared as json.RawMessage, []json.RawMessage elements, or
	// returned from them are found by their declared type; the check is
	// syntactic, so it follows variables, parameters, fields and results.
	raw := map[string]bool{}
	isRaw := func(e ast.Expr) bool {
		for {
			switch x := e.(type) {
			case *ast.ArrayType:
				e = x.Elt
				continue
			case *ast.Ellipsis:
				e = x.Elt
				continue
			case *ast.StarExpr:
				e = x.X
				continue
			case *ast.SelectorExpr:
				id, ok := x.X.(*ast.Ident)
				return ok && id.Name == "json" && x.Sel.Name == "RawMessage"
			}
			return false
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Field:
			if isRaw(x.Type) {
				for _, id := range x.Names {
					raw[id.Name] = true
				}
			}
		case *ast.ValueSpec:
			if x.Type != nil && isRaw(x.Type) {
				for _, id := range x.Names {
					raw[id.Name] = true
				}
			}
		case *ast.RangeStmt:
			// for _, m := range msgs, where msgs holds raw messages
			if id, ok := x.X.(*ast.Ident); ok && raw[id.Name] {
				if v, ok := x.Value.(*ast.Ident); ok {
					raw[v.Name] = true
				}
			}
		}
		return true
	})
	var mentions func(e ast.Expr) bool
	mentions = func(e ast.Expr) bool {
		found := false
		ast.Inspect(e, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && raw[id.Name] {
				found = true
			}
			if c, ok := n.(*ast.CallExpr); ok {
				if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "RawMessage" {
					found = true
				}
			}
			return !found
		})
		return found
	}
	isStringConv := func(e ast.Expr) bool {
		c, ok := e.(*ast.CallExpr)
		if !ok || len(c.Args) != 1 {
			return false
		}
		id, ok := c.Fun.(*ast.Ident)
		return ok && id.Name == "string" && mentions(c.Args[0])
	}
	var out []string
	at := func(n ast.Node) string { return fset.Position(n.Pos()).String() }
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if s, ok := x.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Equal" {
				if id, ok := s.X.(*ast.Ident); ok && id.Name == "bytes" {
					for _, a := range x.Args {
						if mentions(a) {
							out = append(out, at(x)+" bytes.Equal on json.RawMessage")
							break
						}
					}
				}
			}
		case *ast.IndexExpr:
			if isStringConv(x.Index) {
				out = append(out, at(x)+" string(json.RawMessage) as a map key")
			}
		}
		return true
	})
	return out
}

func TestRawMessageByteRuleSeesTheBugs(t *testing.T) {
	bad := `package agent
import ("bytes"; "encoding/json")
func f(before, edited []json.RawMessage) bool { return bytes.Equal(before[0], edited[0]) }
func g(msgs []json.RawMessage) { seen := map[string]int{}; for _, m := range msgs { seen[string(m)]++ } }
`
	if got := rawMessageByteUses(t, "bad.go", []byte(bad)); len(got) != 2 {
		t.Errorf("want 2 findings, got %v", got)
	}
	ok := `package agent
import ("bytes"; "encoding/json")
func f(a, b []byte, m json.RawMessage) bool { _ = canonicalJSON(m); return bytes.Equal(a, b) }
`
	if got := rawMessageByteUses(t, "ok.go", []byte(ok)); len(got) != 0 {
		t.Errorf("want none, got %v", got)
	}
}
