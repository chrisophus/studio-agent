// Command solve makes the package-move task's change: it type-checks the
// package core of the repository in its argument, moves the files of the
// record types (rec_*.go) to model and those of the configuration types
// (cfg_*.go) to config, and rewrites the rest to match:
//
//   - every use of a moved type, constructor or default is qualified;
//   - every unexported field and method of a moved type is exported, in its
//     declaration and at every use;
//   - a method of a moved type that uses something that stays in core
//     becomes a function in core (moved_methods.go) that takes the value as
//     its first argument, and its calls follow;
//   - the command's uses are qualified and its imports follow.
//
// Types named in PKGMOVE_LEAVE (comma-separated) are left where they are.
// It relies on the exported names it makes not existing yet, and on moved
// code not calling a method that becomes a function.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

const module = "example.com/books"

type edit struct {
	lo, hi int
	text   string
	seq    int
}

// file is one source file of core with the edits made to it.
type file struct {
	path  string
	src   []byte
	ast   *ast.File
	dest  string // "model", "config", or "core"
	edits []edit
	uses  map[string]bool // packages qualified in the part that stays
	reach []*reachDecl
}

// reachDecl is a method that becomes a function in core.
type reachDecl struct {
	decl   *ast.FuncDecl
	lo, hi int
	name   string
	text   string
}

type mover struct {
	fset    *token.FileSet
	info    *types.Info
	files   []*file
	moved   map[types.Object]string // moved types and functions to their package
	renamed map[types.Object]bool   // unexported fields and methods that are exported
	reach   map[types.Object]string // methods that become functions, to the function's name
	seq     int
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: solve workdir")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "solve:", err)
		os.Exit(1)
	}
}

func run(work string) error {
	m := &mover{fset: token.NewFileSet(), moved: map[types.Object]string{}, renamed: map[types.Object]bool{}, reach: map[types.Object]string{}}
	leave := map[string]bool{}
	for _, n := range strings.Split(os.Getenv("PKGMOVE_LEAVE"), ",") {
		leave[n] = true
	}
	paths, err := filepath.Glob(filepath.Join(work, "core", "*.go"))
	if err != nil {
		return err
	}
	var asts []*ast.File
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(m.fset, p, src, parser.ParseComments)
		if err != nil {
			return err
		}
		fl := &file{path: p, src: src, ast: f, dest: "core", uses: map[string]bool{}}
		base := filepath.Base(p)
		switch {
		case strings.HasSuffix(base, "_test.go"):
		case strings.HasPrefix(base, "rec_"):
			fl.dest = "model"
		case strings.HasPrefix(base, "cfg_"):
			fl.dest = "config"
		}
		m.files = append(m.files, fl)
		asts = append(asts, f)
	}
	m.info = &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}, Types: map[ast.Expr]types.TypeAndValue{}}
	conf := types.Config{Importer: importer.ForCompiler(m.fset, "source", nil)}
	pkg, err := conf.Check(module+"/core", m.fset, asts, m.info)
	if err != nil {
		return err
	}
	m.collect(pkg, leave)
	m.findReach(pkg)
	for _, f := range m.files {
		m.rewrite(f)
	}
	if err := m.write(work); err != nil {
		return err
	}
	return m.rewriteCommand(filepath.Join(work, "cmd", "books", "main.go"))
}

// collect finds the moved types and functions, and the unexported fields and
// methods of the moved types.
func (m *mover) collect(pkg *types.Package, leave map[string]bool) {
	for _, f := range m.files {
		if f.dest == "core" {
			continue
		}
		var left bool
		for _, d := range f.ast.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
				for _, s := range g.Specs {
					left = left || leave[s.(*ast.TypeSpec).Name.Name]
				}
			}
		}
		if left {
			f.dest = "core"
			continue
		}
		for _, d := range f.ast.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok {
						obj := m.info.Defs[ts.Name]
						m.moved[obj] = f.dest
						if st, ok := obj.Type().Underlying().(*types.Struct); ok {
							for i := 0; i < st.NumFields(); i++ {
								if fld := st.Field(i); !fld.Exported() {
									m.renamed[fld] = true
								}
							}
						}
						named := obj.Type().(*types.Named)
						for i := 0; i < named.NumMethods(); i++ {
							if me := named.Method(i); !me.Exported() {
								m.renamed[me] = true
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Recv == nil {
					m.moved[m.info.Defs[d.Name]] = f.dest
				}
			}
		}
	}
}

// findReach finds the methods of the moved types that use something that
// stays in core.
func (m *mover) findReach(pkg *types.Package) {
	stays := func(obj types.Object) bool {
		if obj == nil || obj.Pkg() != pkg {
			return false
		}
		if _, ok := m.moved[obj]; ok || m.renamed[obj] {
			return false
		}
		switch o := obj.(type) {
		case *types.Var:
			if !o.IsField() {
				return o.Parent() == pkg.Scope()
			}
			return !m.ownedByMoved(o)
		case *types.Func:
			if recv := o.Type().(*types.Signature).Recv(); recv != nil {
				return !m.movedType(recv.Type())
			}
			return o.Parent() == pkg.Scope()
		case *types.TypeName, *types.Const:
			return o.Parent() == pkg.Scope()
		}
		return false
	}
	for _, f := range m.files {
		if f.dest == "core" {
			continue
		}
		for _, d := range f.ast.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv == nil {
				continue
			}
			uses := false
			ast.Inspect(fd, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && stays(m.info.Uses[id]) {
					uses = true
				}
				return true
			})
			if !uses {
				continue
			}
			lo, hi := m.off(fd.Pos()), m.off(fd.End())
			if fd.Doc != nil {
				lo = m.off(fd.Doc.Pos())
			}
			rt := recvTypeName(fd)
			name := fd.Name.Name + rt
			m.reach[m.info.Defs[fd.Name]] = name
			f.reach = append(f.reach, &reachDecl{decl: fd, lo: lo, hi: hi, name: name})
		}
	}
}

func (m *mover) ownedByMoved(fld *types.Var) bool {
	for obj := range m.moved {
		if tn, ok := obj.(*types.TypeName); ok {
			if st, ok := tn.Type().Underlying().(*types.Struct); ok {
				for i := 0; i < st.NumFields(); i++ {
					if st.Field(i) == fld {
						return true
					}
				}
			}
		}
	}
	return false
}

func (m *mover) movedType(t types.Type) bool {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := t.(*types.Named)
	if !ok {
		return false
	}
	_, ok = m.moved[n.Obj()]
	return ok
}

func recvTypeName(fd *ast.FuncDecl) string {
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	return t.(*ast.Ident).Name
}

func (m *mover) off(p token.Pos) int { return m.fset.Position(p).Offset }

func (m *mover) add(f *file, lo, hi int, text string) {
	m.seq++
	f.edits = append(f.edits, edit{lo, hi, text, m.seq})
}

func export(name string) string {
	r := []rune(name)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// rewrite collects the edits of one file.
func (m *mover) rewrite(f *file) {
	inReach := func(off int) bool {
		for _, r := range f.reach {
			if off >= r.lo && off < r.hi {
				return true
			}
		}
		return false
	}
	// The package clause of a moved file.
	if f.dest != "core" {
		m.add(f, m.off(f.ast.Name.Pos()), m.off(f.ast.Name.End()), f.dest)
	}
	// Methods that become functions: the header.
	skip := map[*ast.Ident]bool{}
	for _, r := range f.reach {
		fd := r.decl
		recv := fd.Recv.List[0]
		star := ""
		if _, ok := recv.Type.(*ast.StarExpr); ok {
			star = "*"
		}
		skip[fd.Name] = true
		t := recv.Type
		if s, ok := t.(*ast.StarExpr); ok {
			t = s.X
		}
		skip[t.(*ast.Ident)] = true
		param := recv.Names[0].Name + " " + star + f.dest + "." + recvTypeName(fd)
		if fd.Type.Params.NumFields() > 0 {
			param += ", "
		}
		m.add(f, m.off(fd.Recv.Opening), m.off(fd.Type.Params.Opening), r.name)
		m.add(f, m.off(fd.Type.Params.Opening)+1, m.off(fd.Type.Params.Opening)+1, param)
	}
	ast.Inspect(f.ast, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if skip[n] {
				return true
			}
			obj := m.info.Uses[n]
			isUse := obj != nil
			if obj == nil {
				obj = m.info.Defs[n]
			}
			if obj == nil {
				return true
			}
			lo, hi := m.off(n.Pos()), m.off(n.End())
			if m.renamed[obj] {
				m.add(f, lo, hi, export(n.Name))
			}
			if pkg, ok := m.moved[obj]; ok && isUse {
				dest := f.dest
				if inReach(lo) {
					dest = "core"
				}
				if dest != pkg {
					m.add(f, lo, hi, pkg+"."+n.Name)
					f.uses[pkg] = true
				}
			}
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			s := m.info.Selections[sel]
			if s == nil {
				return true
			}
			name, ok := m.reach[s.Obj()]
			if !ok {
				return true
			}
			args := ", "
			if len(n.Args) == 0 {
				args = ""
			}
			m.add(f, m.off(sel.X.Pos()), m.off(sel.X.Pos()), name+"(")
			_, isPtr := m.info.Types[sel.X].Type.Underlying().(*types.Pointer)
			wantPtr := s.Obj().Type().(*types.Signature).Recv().Type()
			_, wantsPtr := wantPtr.(*types.Pointer)
			switch {
			case wantsPtr && !isPtr:
				m.add(f, m.off(sel.X.Pos()), m.off(sel.X.Pos()), "&")
			case !wantsPtr && isPtr:
				m.add(f, m.off(sel.X.Pos()), m.off(sel.X.Pos()), "*")
			}
			m.add(f, m.off(sel.X.End()), m.off(n.Lparen)+1, args)
		}
		return true
	})
}

// apply returns src[lo:hi] with the edits inside that range made.
func apply(src []byte, edits []edit, lo, hi int) []byte {
	sort.SliceStable(edits, func(i, j int) bool {
		a, b := edits[i], edits[j]
		if a.lo != b.lo {
			return a.lo < b.lo
		}
		if (a.hi == a.lo) != (b.hi == b.lo) {
			return a.hi == a.lo
		}
		return a.seq < b.seq
	})
	var out bytes.Buffer
	cur := lo
	for _, e := range edits {
		if e.lo < lo || e.hi > hi {
			continue
		}
		if e.lo < cur {
			panic(fmt.Sprintf("overlapping edits at %d", e.lo))
		}
		out.Write(src[cur:e.lo])
		out.WriteString(e.text)
		cur = e.hi
	}
	out.Write(src[cur:hi])
	return out.Bytes()
}

// write puts the changed files in place.
func (m *mover) write(work string) error {
	var reach []*reachDecl
	imports := map[string]string{} // path to the import spec's text
	for _, f := range m.files {
		// The part that stays, and the methods that leave.
		var text []byte
		cur := 0
		sort.Slice(f.reach, func(i, j int) bool { return f.reach[i].lo < f.reach[j].lo })
		for _, r := range f.reach {
			text = append(text, apply(f.src, f.edits, cur, r.lo)...)
			r.text = string(apply(f.src, f.edits, r.lo, r.hi))
			cur = r.hi
			reach = append(reach, r)
			ast.Inspect(r.decl, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if pn, ok := m.info.Uses[id].(*types.PkgName); ok {
						spec := strconv.Quote(pn.Imported().Path())
						if pn.Name() != pn.Imported().Name() {
							spec = pn.Name() + " " + spec
						}
						imports[pn.Imported().Path()] = spec
					}
				}
				return true
			})
		}
		text = append(text, apply(f.src, f.edits, cur, len(f.src))...)
		var err error
		for _, pkg := range []string{"config", "model"} {
			if f.uses[pkg] {
				if text, err = addImport(text, module+"/"+pkg); err != nil {
					return err
				}
			}
		}
		if f.dest != "core" {
			if text, err = dropUnusedImports(text); err != nil {
				return fmt.Errorf("%s: %w", f.path, err)
			}
		}
		if text, err = format.Source(text); err != nil {
			return fmt.Errorf("%s: %w", f.path, err)
		}
		out := f.path
		if f.dest != "core" {
			out = filepath.Join(work, f.dest, filepath.Base(f.path))
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			if err := os.Remove(f.path); err != nil {
				return err
			}
		}
		if err := os.WriteFile(out, text, 0o644); err != nil {
			return err
		}
	}
	return writeReach(filepath.Join(work, "core", "moved_methods.go"), reach, imports)
}

// writeReach writes the methods that became functions.
func writeReach(path string, reach []*reachDecl, imports map[string]string) error {
	if len(reach) == 0 {
		return nil
	}
	sort.Slice(reach, func(i, j int) bool { return reach[i].name < reach[j].name })
	imports[module+"/model"] = strconv.Quote(module + "/model")
	imports[module+"/config"] = strconv.Quote(module + "/config")
	var specs []string
	for _, s := range imports {
		specs = append(specs, s)
	}
	sort.Strings(specs)
	var b bytes.Buffer
	b.WriteString("package core\n\n// Methods of the types of model and config that use what stays in core.\n\nimport (\n")
	for _, s := range specs {
		b.WriteString("\t" + s + "\n")
	}
	b.WriteString(")\n")
	for _, r := range reach {
		b.WriteString("\n" + r.text + "\n")
	}
	text, err := dropUnusedImports(b.Bytes())
	if err != nil {
		return err
	}
	if text, err = format.Source(text); err != nil {
		return err
	}
	return os.WriteFile(path, text, 0o644)
}

// addImport adds an import of path to a file.
func addImport(src []byte, path string) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	spec := strconv.Quote(path)
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			continue
		}
		var out []byte
		if g.Lparen.IsValid() {
			out = append(out, src[:off(g.Lparen)+1]...)
			out = append(out, "\n\t"+spec...)
			return append(out, src[off(g.Lparen)+1:]...), nil
		}
		out = append(out, src[:off(g.Pos())]...)
		out = append(out, "import (\n\t"+strings.TrimPrefix(string(src[off(g.Pos()):off(g.End())]), "import ")+"\n\t"+spec+"\n)"...)
		return append(out, src[off(g.End()):]...), nil
	}
	end := off(f.Name.End())
	return append(append(append([]byte(nil), src[:end]...), "\n\nimport "+spec...), src[end:]...), nil
}

// dropUnusedImports removes the imports whose names no selector uses.
func dropUnusedImports(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
		return true
	})
	off := func(p token.Pos) int { return fset.Position(p).Offset }
	var cuts []edit
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			continue
		}
		var unused []*ast.ImportSpec
		for _, s := range g.Specs {
			is := s.(*ast.ImportSpec)
			p, _ := strconv.Unquote(is.Path.Value)
			name := p[strings.LastIndex(p, "/")+1:]
			if is.Name != nil {
				name = is.Name.Name
			}
			if !used[name] {
				unused = append(unused, is)
			}
		}
		if len(unused) == len(g.Specs) {
			cuts = append(cuts, edit{lo: off(g.Pos()), hi: off(g.End())})
			continue
		}
		for _, is := range unused {
			cuts = append(cuts, edit{lo: off(is.Pos()), hi: off(is.End())})
		}
	}
	return apply(src, cuts, 0, len(src)), nil
}

// rewriteCommand qualifies the command's uses of moved names.
func (m *mover) rewriteCommand(path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return err
	}
	byName := map[string]string{}
	for obj, pkg := range m.moved {
		byName[obj.Name()] = pkg
	}
	var edits []edit
	uses := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok && id.Name == "core" {
				if pkg, ok := byName[s.Sel.Name]; ok {
					edits = append(edits, edit{lo: fset.Position(id.Pos()).Offset, hi: fset.Position(id.End()).Offset, text: pkg})
					uses[pkg] = true
				}
			}
		}
		return true
	})
	out := apply(src, edits, 0, len(src))
	for _, pkg := range []string{"config", "model"} {
		if uses[pkg] {
			if out, err = addImport(out, module+"/"+pkg); err != nil {
				return err
			}
		}
	}
	if out, err = format.Source(out); err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}
