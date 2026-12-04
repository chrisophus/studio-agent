// Command declcheck is the structural part of the package-move check: where
// the listed types are declared, and what the two new packages import.
//
//	declcheck root types.txt
//
// types.txt has one "dir Name" per line: Name is to be declared in the
// directory dir under root, as a type of its own (not an alias), and
// nowhere else. Neither of those directories may import the original
// package, example.com/books/core. It prints each problem on a line of its
// own and exits 1 if there are any.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const original = "example.com/books/core"

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: declcheck root types.txt")
		os.Exit(2)
	}
	problems, err := check(os.Args[1], os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "declcheck:", err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}

type decl struct {
	dir, file string
	alias     bool
}

func check(root, list string) ([]string, error) {
	b, err := os.ReadFile(list)
	if err != nil {
		return nil, err
	}
	want := map[string]string{} // type name to directory
	dirs := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		dir, name, ok := strings.Cut(line, " ")
		if !ok {
			return nil, fmt.Errorf("bad line %q", line)
		}
		want[name] = dir
		dirs[dir] = true
	}
	var problems []string
	found := map[string][]decl{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		dir := filepath.ToSlash(filepath.Dir(rel))
		if dirs[dir] {
			for _, imp := range f.Imports {
				if p, _ := strconv.Unquote(imp.Path.Value); p == original {
					problems = append(problems, fmt.Sprintf("%s imports the original package, %s", rel, original))
				}
			}
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err = parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, s := range g.Specs {
				ts := s.(*ast.TypeSpec)
				if _, ok := want[ts.Name.Name]; ok {
					found[ts.Name.Name] = append(found[ts.Name.Name], decl{dir, rel, ts.Assign.IsValid()})
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		in := 0
		for _, d := range found[n] {
			switch {
			case d.dir != want[n]:
				kind := "declared"
				if d.alias {
					kind = "declared as an alias"
				}
				problems = append(problems, fmt.Sprintf("%s is still %s in %s, and is to be only in %s", n, kind, d.file, want[n]))
			case d.alias:
				problems = append(problems, fmt.Sprintf("%s is an alias in %s, not a type", n, d.file))
			default:
				in++
			}
		}
		switch {
		case in == 0:
			problems = append(problems, fmt.Sprintf("%s is not declared in %s", n, want[n]))
		case in > 1:
			problems = append(problems, fmt.Sprintf("%s is declared %d times in %s", n, in, want[n]))
		}
	}
	return problems, nil
}
