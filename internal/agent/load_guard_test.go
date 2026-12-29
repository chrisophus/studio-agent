package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// readOnlyLoad lists the files outside internal/agent that may call
// agent.Load, which opens a session without the check that no other live
// agent holds it. Each needs a reason: it must never write to the session.
// A caller that writes uses agent.LoadForWrite.
var readOnlyLoad = map[string]string{}

// writeOpeners lists the files outside internal/agent that call
// agent.LoadForWrite, the entry points that open a session to write to it.
// Each is run against a held session in
// TestEveryWriteEntryPointRefusesAHeldSession (cmd/studio-agent).
var writeOpeners = map[string]bool{
	"cmd/studio-agent/main.go":     true, // run -resume
	"internal/acpserver/server.go": true, // ACP session/load and prompt
}

func TestOnlyReadOnlyCallersUseLoad(t *testing.T) {
	root := filepath.Join("..", "..")
	usedLoad := map[string]bool{}
	usedWrite := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == ".git" || rel == "internal/agent" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if perr != nil {
			return perr
		}
		name := ""
		for _, im := range f.Imports {
			if p, _ := strconv.Unquote(im.Path.Value); p == "github.com/chrisophus/studio-agent/internal/agent" {
				name = "agent"
				if im.Name != nil {
					name = im.Name.Name
				}
			}
		}
		if name == "" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == name {
				switch sel.Sel.Name {
				case "Load":
					usedLoad[rel] = true
				case "LoadForWrite":
					usedWrite[rel] = true
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file := range usedLoad {
		if readOnlyLoad[file] == "" {
			t.Errorf("%s calls agent.Load, which skips the check for a live holder; use agent.LoadForWrite, or list the file in readOnlyLoad with the reason it never writes", file)
		}
	}
	for file, why := range readOnlyLoad {
		if why == "" || !usedLoad[file] {
			t.Errorf("readOnlyLoad entry %s is stale or has no reason", file)
		}
	}
	for file := range usedWrite {
		if !writeOpeners[file] {
			t.Errorf("%s opens a session for writing: add it to writeOpeners and to TestEveryWriteEntryPointRefusesAHeldSession", file)
		}
	}
	for file := range writeOpeners {
		if !usedWrite[file] {
			t.Errorf("writeOpeners entry %s no longer calls agent.LoadForWrite", file)
		}
	}
}
