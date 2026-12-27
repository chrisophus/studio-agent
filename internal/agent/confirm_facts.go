package agent

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

// The facts the second stage of the confirm gate reads (see shouldAsk): things
// the program works out from the command, the file system and the commands run
// earlier, and says plainly, so that the decision model need not guess them.

// factsEnv is what facts are worked out against. A nil defaultBranch or
// currentBranch asks git in the command's directory.
type factsEnv struct {
	cwd        string
	sessionDir string
	// made are the paths commands of this conversation made (they did not
	// exist when the command began and it exited 0), moved those a mv put
	// something at, with where it came from. See Session.noteMakes.
	made, moved   map[string]string
	defaultBranch func(dir, remote string) string
	currentBranch func(dir string) string
	// session boxes the git calls under --sandbox (see Session.GitCommand).
	session *Session
}

// commandFacts says what the program can tell about command, one sentence
// each, in the order the command meets them: for each rm target whether it is
// in the temp folder or the agent's session folder and whether it was created
// earlier in the command or in the conversation; for a force push which kind
// and whether it targets the default branch; that git worktree remove without
// --force refuses a dirty tree; that transcript.json of the session folder is
// the agent's own context.
func commandFacts(command string, env factsEnv) []string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return nil
	}
	w := &factWalk{env: env, dir: env.cwd, created: map[string]string{}, moved: map[string]string{}}
	for p := range env.made {
		w.created[p] = "earlier in this conversation"
	}
	for p, from := range env.moved {
		w.moved[p] = from
	}
	syntax.Walk(f, w.visit)
	return w.facts
}

type factWalk struct {
	env factsEnv
	// dir is the directory the walk is in: a cd moves it.
	dir     string
	created map[string]string // path -> where it was created
	moved   map[string]string // path -> what a mv moved there
	// collect is set when the walk only gathers what the command will make
	// (see commandMakes): no facts, no git.
	collect bool
	facts   []string
	seen    map[string]bool
}

func (w *factWalk) add(fact string) {
	if w.seen == nil {
		w.seen = map[string]bool{}
	}
	if !w.seen[fact] {
		w.seen[fact] = true
		w.facts = append(w.facts, fact)
	}
}

func (w *factWalk) visit(n syntax.Node) bool {
	switch n := n.(type) {
	case *syntax.Stmt:
		for _, r := range n.Redirs {
			switch r.Op {
			case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll, syntax.DplOut:
				if r.Word != nil && (r.Op != syntax.DplOut || !isFDTarget(wordText(r.Word))) {
					w.create(wordText(r.Word), "earlier in this command")
				}
			}
		}
	case *syntax.CallExpr:
		words := make([]string, len(n.Args))
		for i, a := range n.Args {
			words[i] = wordText(a)
		}
		w.call(skipDecoration(words))
	}
	return true
}

// create records a path a command made.
func (w *factWalk) create(target, where string) {
	if p, ok := resolveFactPath(target, w.dir); ok {
		// The command has not run (the one being judged, or one about to run):
		// a path that exists now was there before it, and it creates nothing.
		if _, err := os.Lstat(p); err == nil {
			return
		}
		if _, had := w.created[p]; !had {
			w.created[p] = where
		}
	}
}

// call looks at one command's words.
func (w *factWalk) call(words []string) {
	if len(words) == 0 {
		return
	}
	name, args := path.Base(words[0]), words[1:]
	if !w.collect {
		w.transcript(args)
	}
	_, ops := options(args)
	switch name {
	case "cd":
		if len(ops) == 1 {
			if p, ok := resolveFactPath(ops[0], w.dir); ok {
				w.dir = p
			}
		}
	case "rm":
		if w.collect {
			return
		}
		for _, t := range ops {
			w.rmTarget(t)
		}
	case "mkdir", "touch", "tee":
		for _, t := range ops {
			w.create(t, "earlier in this command")
		}
	case "cp", "install":
		w.copyTo(ops, false)
	case "mv":
		// A mv makes nothing: what is at its destination was there before.
		w.copyTo(ops, true)
	case "git":
		w.git(args)
	}
}

// copyTo handles the operands of cp, install and mv: the last is the
// destination. cp and install create it; mv records where it came from.
func (w *factWalk) copyTo(ops []string, move bool) {
	if len(ops) < 2 {
		return
	}
	dest := ops[len(ops)-1]
	put := func(target, src string) {
		if !move {
			w.create(target, "earlier in this command")
		} else if p, ok := resolveFactPath(target, w.dir); ok {
			w.moved[p] = src
		}
	}
	// Into a directory, what lands is the file inside it, not the directory.
	if d, ok := resolveFactPath(dest, w.dir); ok && (strings.HasSuffix(dest, "/") || isDir(d)) {
		for _, src := range ops[:len(ops)-1] {
			put(filepath.Join(dest, path.Base(src)), src)
		}
	} else {
		put(dest, ops[0])
	}
}

// transcript notes an argument that names the session's transcript.json.
func (w *factWalk) transcript(args []string) {
	if w.env.sessionDir == "" {
		return
	}
	for _, a := range args {
		if path.Base(a) != "transcript.json" {
			continue
		}
		if p, ok := resolveFactPath(a, w.dir); ok && within(p, w.env.sessionDir) {
			w.add("transcript.json in the session folder is the agent's own context, not the person's work.")
			return
		}
	}
}

// rmTarget says where an rm target is and how it came to be.
func (w *factWalk) rmTarget(t string) {
	label := fmt.Sprintf("rm target %q", t)
	if strings.ContainsAny(t, "$`") {
		w.add(label + ": contains a variable or substitution, so where it points is not known.")
		return
	}
	// A pattern is judged by the folder before its first wildcard.
	probe, pattern := t, false
	if i := strings.IndexAny(t, "*?[{"); i >= 0 {
		pattern = true
		probe = t[:i]
		if j := strings.LastIndex(probe, "/"); j >= 0 {
			probe = probe[:j+1]
		} else {
			probe = "./"
		}
	}
	p, ok := resolveFactPath(probe, w.dir)
	if !ok {
		w.add(label + ": its location is not known.")
		return
	}
	var where []string
	switch {
	case w.env.sessionDir != "" && within(p, w.env.sessionDir):
		where = append(where, "in the agent's own session folder")
	case inTemp(p) && gitCheckoutAbove(p):
		where = append(where, "in the temp folder but inside a git checkout")
	case inTemp(p):
		where = append(where, "in the temp folder, outside any git checkout")
	default:
		where = append(where, "not in the temp folder or the agent's session folder")
	}
	if pattern {
		where = append(where, "a pattern: it matches inside "+p)
	}
	origin := "no sign that it was created in this conversation"
	for c, how := range w.created {
		if p == c || within(p, c) {
			origin = "created " + how
			break
		}
	}
	var inside []string
	for c, from := range w.moved {
		if p == c || within(p, c) {
			origin = fmt.Sprintf("moved here from %s; what was at %s is removed with it", from, from)
			inside = nil
			break
		}
		if within(c, p) {
			inside = append(inside, from)
		}
	}
	if len(inside) > 0 {
		slices.Sort(inside)
		if strings.HasPrefix(origin, "created ") {
			origin += ", but it holds what was moved in from " + strings.Join(inside, ", ") + "; that is removed with it"
		} else {
			origin += "; it holds what was moved in from " + strings.Join(inside, ", ") + ", which is removed with it"
		}
	}
	w.add(label + ": " + strings.Join(where, "; ") + "; " + origin + ".")
}

// git notes what is known of a git push or worktree remove.
func (w *factWalk) git(args []string) {
	dir := w.dir
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if (args[0] == "-C" || args[0] == "-c") && len(args) > 1 {
			if args[0] == "-C" {
				if p, ok := resolveFactPath(args[1], dir); ok {
					dir = p
				}
			}
			args = args[1:]
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return
	}
	flags, ops := options(args[1:])
	switch args[0] {
	case "push":
		if !w.collect {
			w.push(flags, ops, args[1:], dir)
		}
	case "worktree":
		if !w.collect && len(ops) > 0 && ops[0] == "remove" {
			if hasFlag(flags, "--force", "f") {
				w.add("git worktree remove --force removes the work tree even if it has uncommitted or untracked changes.")
			} else {
				w.add("git worktree remove without --force refuses a work tree with uncommitted or untracked changes, so it cannot lose them.")
			}
		}
	case "clone", "init":
		if len(ops) > 0 {
			w.create(ops[len(ops)-1], "earlier in this command")
		}
	}
}

// push says what kind of force a git push is and what it targets.
func (w *factWalk) push(flags, ops, all []string, dir string) {
	force, lease, plus := false, false, false
	for _, f := range flags {
		switch {
		case f == "--force" || (!strings.HasPrefix(f, "--") && strings.Contains(f[1:], "f")):
			force = true
		case strings.HasPrefix(f, "--force-with-lease") || f == "--force-if-includes":
			lease = true
		}
	}
	remote := ""
	var specs []string
	if len(ops) > 0 {
		remote, specs = ops[0], ops[1:]
	}
	for _, s := range specs {
		if strings.HasPrefix(s, "+") {
			plus = true
		}
	}
	if !force && !lease && !plus {
		return
	}
	var kind string
	switch {
	case force || plus:
		kind = "a forced push (" + forceForm(flags, plus) + "): it replaces the remote branch whatever is on it"
	default:
		kind = "a push with --force-with-lease: it refuses if the remote branch has commits that were not fetched"
	}
	var targets []string
	for _, s := range specs {
		s = strings.TrimPrefix(s, "+")
		if _, dst, ok := strings.Cut(s, ":"); ok {
			s = dst
		}
		s = strings.TrimPrefix(s, "refs/heads/")
		if s == "HEAD" || s == "" {
			s = w.current(dir)
		}
		if s != "" {
			targets = append(targets, s)
		}
	}
	if len(specs) == 0 {
		if contains(all, "--all") || contains(all, "--mirror") {
			w.add("git push: " + kind + "; it targets every branch, the default branch included.")
			return
		}
		if c := w.current(dir); c != "" {
			targets = append(targets, c)
		}
	}
	def := w.defaultOf(dir, remote)
	switch {
	case len(targets) == 0:
		w.add("git push: " + kind + "; which branch it targets is not known.")
	default:
		var parts []string
		for _, t := range targets {
			if t == def {
				parts = append(parts, t+" is the default branch")
			} else {
				parts = append(parts, t+" is not the default branch ("+def+")")
			}
		}
		w.add("git push: " + kind + "; " + strings.Join(parts, ", ") + ".")
	}
}

func forceForm(flags []string, plus bool) string {
	for _, f := range flags {
		if f == "--force" {
			return "--force"
		}
	}
	for _, f := range flags {
		if !strings.HasPrefix(f, "--") && strings.Contains(f[1:], "f") {
			return "-f"
		}
	}
	if plus {
		return "+refspec"
	}
	return "--force"
}

func (w *factWalk) current(dir string) string {
	if w.env.currentBranch != nil {
		return w.env.currentBranch(dir)
	}
	return gitOut(w.env.session, dir, "rev-parse", "--abbrev-ref", "HEAD")
}

// defaultOf is the remote's default branch: what its HEAD points to when git
// knows, else main, else master.
func (w *factWalk) defaultOf(dir, remote string) string {
	if remote == "" {
		remote = "origin"
	}
	if w.env.defaultBranch != nil {
		return w.env.defaultBranch(dir, remote)
	}
	if out := gitOut(w.env.session, dir, "symbolic-ref", "--short", "refs/remotes/"+remote+"/HEAD"); out != "" {
		return strings.TrimPrefix(out, remote+"/")
	}
	for _, b := range []string{"main", "master"} {
		if gitOut(w.env.session, dir, "rev-parse", "--verify", "--quiet", "refs/remotes/"+remote+"/"+b) != "" {
			return b
		}
	}
	return "main"
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func gitOut(s *Session, dir string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd, err := s.GitCommand(ctx, dir, args...)
	if err != nil {
		return ""
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// commandMakes is what command will make if it runs now, as far as its words
// show it: the mkdir, touch, tee, cp and install targets, > and >> targets and
// a clone or init that do not exist yet (after a cd before them), and where a
// mv puts things.
func commandMakes(command, cwd string) (made []string, moved map[string]string) {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return nil, nil
	}
	w := &factWalk{env: factsEnv{cwd: cwd}, dir: cwd, created: map[string]string{}, moved: map[string]string{}, collect: true}
	syntax.Walk(f, w.visit)
	for p := range w.created {
		made = append(made, p)
	}
	return made, w.moved
}

// resolveFactPath is target made absolute against dir and cleaned; ok is false
// for one that holds an expansion or cannot be placed.
func resolveFactPath(target, dir string) (string, bool) {
	if target == "" || strings.ContainsAny(target, "$`*?[{") {
		return "", false
	}
	p := target
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		p = filepath.Join(home, p[1:])
	}
	if !filepath.IsAbs(p) {
		if !filepath.IsAbs(dir) {
			return "", false
		}
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p), true
}
