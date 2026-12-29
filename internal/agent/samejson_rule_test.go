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
// written one side and Go and Python escape strings differently. A hash of a json.RawMessage is held to the same rule. rawMarkOf, printOf
// and fingerprint are raw on purpose; the lint does not see fingerprint, as its
// bytes go through a closure. Raw bytes are right for "what exactly is sent to
// the model" (printOf, fingerprint, totalBytes, estimateTokens), and those do
// not compare messages. It fails on bytes.Equal, or a string(...)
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
			t.Errorf("%s: %s; compare with sameJSON or key and hash with canonicalJSON", name, p)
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
	// Names declared as json.RawMessage (or slices of it), and range and :=
	// variables taken from them, are tracked by bare name per function. The check
	// is syntactic, not type-resolved: it can miss values that pass through
	// calls, and a same-named []byte in the same function can be a false positive.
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
	isConv := func(e ast.Expr) bool {
		s, ok := e.(*ast.CallExpr).Fun.(*ast.SelectorExpr)
		return ok && s.Sel.Name == "RawMessage"
	}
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
	// mentionsRaw is mentions, but a value already passed through canonicalJSON
	// is canonical and is not followed.
	mentionsRaw := func(e ast.Expr) bool {
		found := false
		ast.Inspect(e, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "canonicalJSON" {
					return false
				}
			}
			if id, ok := n.(*ast.Ident); ok && raw[id.Name] {
				found = true
			}
			return !found
		})
		return found
	}
	collect := func(root ast.Node) {
		ast.Inspect(root, func(n ast.Node) bool {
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
				// for _, m := range s.msgs, where msgs holds raw messages
				if v, ok := x.Value.(*ast.Ident); ok && mentions(x.X) {
					raw[v.Name] = true
				}
			case *ast.AssignStmt:
				// m := s.msgs[i]; calls other than a RawMessage conversion
				// (len, helpers) are not followed
				if len(x.Lhs) != len(x.Rhs) {
					break
				}
				for i, r := range x.Rhs {
					id, ok := x.Lhs[i].(*ast.Ident)
					if _, call := r.(*ast.CallExpr); ok && mentions(r) && (!call || isConv(r)) {
						raw[id.Name] = true
					}
				}
			}
			return true
		})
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
	check := func(root ast.Node, fn string) {
		// names assigned from sha256.New(): Write on them hashes
		hashers := map[string]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			if a, ok := n.(*ast.AssignStmt); ok && len(a.Lhs) == len(a.Rhs) {
				for i, r := range a.Rhs {
					c, ok := r.(*ast.CallExpr)
					if !ok {
						continue
					}
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "New" {
						if pk, ok := sel.X.(*ast.Ident); ok && pk.Name == "sha256" {
							if l, ok := a.Lhs[i].(*ast.Ident); ok {
								hashers[l.Name] = true
							}
						}
					}
				}
			}
			return true
		})
		ast.Inspect(root, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				// A hash of a json.RawMessage is a mark of identity too. rawMarkOf
				// reads marks saved before markOf was canonical; printOf hashes the
				// bytes sent, because the prompt cache matches bytes.
				if s, ok := x.Fun.(*ast.SelectorExpr); ok && fn != "rawMarkOf" && fn != "printOf" {
					id, _ := s.X.(*ast.Ident)
					isSum := id != nil && id.Name == "sha256" && s.Sel.Name == "Sum256"
					if isSum || s.Sel.Name == "Write" && id != nil && hashers[id.Name] {
						for _, a := range x.Args {
							if mentionsRaw(a) {
								out = append(out, at(x)+" hash of json.RawMessage")
								break
							}
						}
					}
				}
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
	}
	// Top-level types and vars are visible everywhere; names declared in a
	// function are tracked only inside it.
	var funcs []*ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			funcs = append(funcs, fd)
		} else {
			collect(d)
		}
	}
	globals := raw
	for _, fd := range funcs {
		raw = map[string]bool{}
		for k := range globals {
			raw[k] = true
		}
		collect(fd)
		check(fd, fd.Name.Name)
	}
	return out
}

func TestRawMessageByteRuleSeesTheBugs(t *testing.T) {
	bad := `package agent
import ("bytes"; "crypto/sha256"; "encoding/json")
func f(before, edited []json.RawMessage) bool { return bytes.Equal(before[0], edited[0]) }
func g(msgs []json.RawMessage) { seen := map[string]int{}; for _, m := range msgs { seen[string(m)]++ } }
type S struct{ messages []json.RawMessage }
func h(s *S, o []byte) bool { for _, m := range s.messages { _ = map[string]int{}[string(m)] }; m := s.messages[0]; return bytes.Equal(m, o) }
func k(msgs []json.RawMessage) { _ = sha256.Sum256(msgs[0]); hh := sha256.New(); hh.Write(msgs[1]) }
func rawMarkOf(msgs []json.RawMessage) { _ = sha256.Sum256(msgs[0]) }
`
	if got := rawMessageByteUses(t, "bad.go", []byte(bad)); len(got) != 6 {
		t.Errorf("want 6 findings, got %v", got)
	}
	ok := `package agent
import ("bytes"; "encoding/json")
func f(a, b []byte, m json.RawMessage) bool { _ = canonicalJSON(m); return bytes.Equal(a, b) }
`
	if got := rawMessageByteUses(t, "ok.go", []byte(ok)); len(got) != 0 {
		t.Errorf("want none, got %v", got)
	}
}
