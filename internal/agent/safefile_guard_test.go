package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// unsafeWriters are the os functions that create, write or open a file by path,
// following a link. Session files go through safefile.go instead (reads
// through openIn and readFileIn).
var unsafeWriters = map[string]bool{
	"Create": true, "OpenFile": true, "WriteFile": true, "Rename": true, "CreateTemp": true, "Symlink": true, "Link": true,
	"Open": true, "ReadFile": true,
}

// notSessionFiles are the writers that may use os directly, each with why:
// none of them writes a file a sandboxed command can reach through a link.
var notSessionFiles = map[string]string{
	"safefile.go:":             "the helper itself",
	"agent.go:forkOf":          "fork: fills the new session's directory, which no command runs in yet",
	"agent.go:copyDir":         "fork: fills the new session's directory, which no command runs in yet (it reads the original through openRegular)",
	"instructions.go:readable": "reads AGENTS.md-style files from the project and the user's config, not the session directory",
	"mcp_oauth.go:loadTokens":  "OAuth tokens in the user's config directory, outside every session directory",
	"sandbox.go:gitLinkedDirs": "reads a repository's .git pointer file, not a session file",
	"skills.go:scanSkills":     "reads skill files from the user's and the project's skill directories, not the session directory",
	"undo.go:readRepoFile":     "reads a file in the repository's own git directory (with --sandbox it is read in the box), not the session directory",
	"sandbox.go:emptyFile":     "the agent's own home, outside every session directory",
	"mcp_oauth.go:saveTokens":  "OAuth tokens in the user's config directory, outside every session directory",
	"mcp_oauth.go:lockTokens":  "lock file beside the OAuth tokens, outside every session directory",
}

// TestSessionFilesGoThroughSafeFile fails when code in this package writes a
// file with os.Create, os.WriteFile and the like instead of the helpers in
// safefile.go. A writer that has a reason to stay is listed in notSessionFiles.
func TestSessionFilesGoThroughSafeFile(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	used := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "os" || !unsafeWriters[sel.Sel.Name] {
					return true
				}
				key := name + ":" + fn.Name.Name
				if _, ok := notSessionFiles[key]; ok || name == "safefile.go" {
					used[key] = true
					return true
				}
				t.Errorf("%s: %s calls os.%s; write session files with createFile, writeFileIn or appendFileIn and read them with openIn or readFileIn (safefile.go), or list the function in notSessionFiles with a reason",
					fset.Position(call.Pos()), key, sel.Sel.Name)
				return true
			})
		}
	}
	for key := range notSessionFiles {
		if !used[key] && !strings.HasSuffix(key, ":") {
			t.Errorf("notSessionFiles lists %s, which no longer writes with os; remove it", key)
		}
	}
}
