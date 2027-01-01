package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func undoRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// undoSession is an interactive session in a repository with a.txt and
// dir/b.txt committed and a.txt changed since, staged.
func undoSession(t *testing.T, steps ...fakellm.Step) (*Session, *fakellm.Model, string) {
	t.Helper()
	f := fakellm.New(t, steps...)
	s := newSession(t, f)
	s.Meta.Mode = ModeInteractive
	dir := s.Meta.Cwd
	undoRun(t, dir, "init", "-q")
	putIn(t, dir, "a.txt", "one\n")
	putIn(t, dir, "dir/b.txt", "bee\n")
	putIn(t, dir, ".gitignore", "ignored\n")
	undoRun(t, dir, "add", "-A")
	undoRun(t, dir, "commit", "-qm", "first")
	putIn(t, dir, "a.txt", "mine\n")
	undoRun(t, dir, "add", "a.txt")
	return s, f, dir
}

func putIn(t *testing.T, dir, name, text string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func holds(t *testing.T, dir, name, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, name))
	if want == "" {
		if err == nil {
			t.Errorf("%s is there, want it gone", name)
		}
		return
	}
	if err != nil || string(got) != want {
		t.Errorf("%s = %q (%v), want %q", name, got, err, want)
	}
}

func ask(t *testing.T, s *Session, text string) {
	t.Helper()
	if _, err := s.Prompt(context.Background(), text, nil, Events{}); err != nil {
		t.Fatal(err)
	}
}

func TestUndoPutsBackATurnsFilesAndLeavesTheRepositoryAlone(t *testing.T) {
	s, f, dir := undoSession(t,
		fakellm.Step{Commands: []string{"echo theirs > a.txt; rm dir/b.txt; mkdir -p new/deep; echo n > new/deep/c.txt; echo i > ignored"}},
		fakellm.Step{Text: "done"},
		fakellm.Step{Text: "ok"})
	before, objects := undoRun(t, dir, "status", "--porcelain"), undoRun(t, dir, "count-objects")
	ask(t, s, "change things")
	putIn(t, dir, "later.txt", "kept\n") // not one of the turn's files
	r, err := s.Undo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Files, " ") != "a.txt dir/b.txt new/deep/c.txt" || r.Request != "change things" || r.Committed || r.Left != 0 {
		t.Errorf("result: %+v", r)
	}
	holds(t, dir, "a.txt", "mine\n")
	holds(t, dir, "dir/b.txt", "bee\n")
	holds(t, dir, "later.txt", "kept\n")
	holds(t, dir, "ignored", "i\n")
	if _, err := os.Stat(filepath.Join(dir, "new")); err == nil {
		t.Error("the directory the turn made is still there")
	}
	if got := undoRun(t, dir, "status", "--porcelain"); got != before+"?? later.txt\n" {
		t.Errorf("status = %q, want %q and later.txt", got, before)
	}
	if got := undoRun(t, dir, "count-objects"); got != objects {
		t.Errorf("the repository's objects changed: %s, were %s", got, objects)
	}
	if _, err := s.Undo(context.Background()); err == nil || !strings.Contains(err.Error(), "nothing to undo") {
		t.Errorf("second undo: %v", err)
	}
	ask(t, s, "go on")
	msgs := f.Messages(f.Requests() - 1)
	if note := msgs[len(msgs)-2]; !strings.Contains(note, "The user undid the file changes") || !strings.Contains(note, "dir/b.txt") {
		t.Errorf("the model was not told: %s", note)
	}
	if last := msgs[len(msgs)-1]; !strings.Contains(last, "go on") || strings.Contains(last, "[harness]") {
		t.Errorf("the person's message: %s", last)
	}
}

func TestUndoRefusesWhenAFileChangedSince(t *testing.T) {
	s, _, dir := undoSession(t, fakellm.Step{Commands: []string{"echo theirs > a.txt; echo x > dir/b.txt"}}, fakellm.Step{Text: "done"})
	ask(t, s, "change things")
	putIn(t, dir, "a.txt", "by hand\n")
	_, err := s.Undo(context.Background())
	if err == nil || !strings.Contains(err.Error(), "changed since that turn: a.txt") {
		t.Fatalf("undo: %v", err)
	}
	holds(t, dir, "a.txt", "by hand\n")
	holds(t, dir, "dir/b.txt", "x\n")
}

func TestUndoGoesBackTurnByTurnAcrossAReloadAndKeepsCommits(t *testing.T) {
	s, _, dir := undoSession(t,
		fakellm.Step{Commands: []string{"echo 1 > a.txt"}}, fakellm.Step{Text: "done"},
		fakellm.Step{Text: "only talk"},
		fakellm.Step{Commands: []string{"echo 2 > a.txt; git -c user.name=t -c user.email=t@example.com commit -qam second"}}, fakellm.Step{Text: "done"})
	ask(t, s, "one")
	ask(t, s, "talk")
	ask(t, s, "two")
	head := undoRun(t, dir, "rev-parse", "HEAD")
	s.Close()
	s, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Undo(context.Background())
	if err != nil || !r.Committed || r.Left != 1 || r.Request != "two" {
		t.Fatalf("first undo: %+v, %v", r, err)
	}
	holds(t, dir, "a.txt", "1\n")
	if got := undoRun(t, dir, "rev-parse", "HEAD"); got != head {
		t.Error("undo moved HEAD")
	}
	if r, err = s.Undo(context.Background()); err != nil || r.Request != "one" {
		t.Fatalf("second undo: %+v, %v", r, err)
	}
	holds(t, dir, "a.txt", "mine\n")
}

// A file replaced by a directory of the same name, and an odd file name.
func TestUndoFileTurnedDirectoryAndOddNames(t *testing.T) {
	s, _, dir := undoSession(t,
		fakellm.Step{Commands: []string{`rm a.txt; mkdir a.txt; echo in > a.txt/in; printf x > "$(printf 'odd\n name')"; chmod +x dir/b.txt; ln -s dir/b.txt link`}},
		fakellm.Step{Text: "done"})
	ask(t, s, "odd")
	if _, err := s.Undo(context.Background()); err != nil {
		t.Fatal(err)
	}
	holds(t, dir, "a.txt", "mine\n")
	holds(t, dir, "odd\n name", "")
	if _, err := os.Lstat(filepath.Join(dir, "link")); err == nil {
		t.Error("the link is still there")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "dir/b.txt")); fi == nil || fi.Mode()&0o111 != 0 {
		t.Error("the mode was not put back")
	}
}

func TestUndoSaysWhyThereIsNothing(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "hi"}, fakellm.Step{Text: "hi"})
	s := newSession(t, f)
	ask(t, s, "task mode")
	if _, err := os.Stat(filepath.Join(s.Dir, undoDir)); err == nil {
		t.Error("a task session records its turns")
	}
	s.Meta.Mode = ModeInteractive
	ask(t, s, "no repository")
	if _, err := s.Undo(context.Background()); err == nil || !strings.Contains(err.Error(), "not in a git repository") {
		t.Errorf("undo: %v", err)
	}
}

// A boxed command cannot rewrite what Undo acts on, which runs outside the box.
func TestSandboxUndoRecordsReadOnly(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	putIn(t, proj, "a.txt", "x\n")
	undoRun(t, proj, "init", "-q")
	s := sandboxSession(t, proj)
	s.Meta.Mode = ModeInteractive
	undo := filepath.Join(s.Dir, undoDir)
	for _, c := range []string{
		"echo '[]' > " + filepath.Join(undo, undoFile),
		"mkdir -p " + filepath.Join(undo, "objects", "aa"),
		"mv " + undo + " " + undo + ".old",
	} {
		if out, exit := runIn(t, s, c); exit == 0 {
			t.Errorf("%s worked: %q", c, out)
		}
	}
	// The agent itself still records there, and undoes.
	end := s.beginUndo("change")
	if out, exit := runIn(t, s, "echo y > a.txt"); exit != 0 {
		t.Fatalf("write in the box: %q", out)
	}
	end()
	if _, err := s.Undo(context.Background()); err != nil {
		t.Fatal(err)
	}
	holds(t, proj, "a.txt", "x\n")
}

// A record that names another repository is not acted on.
func TestUndoRefusesAnotherRepository(t *testing.T) {
	s, _, dir := undoSession(t, fakellm.Step{Commands: []string{"echo theirs > a.txt"}}, fakellm.Step{Text: "done"})
	ask(t, s, "change")
	evil := filepath.Join(dir, "evil")
	putIn(t, evil, "f", "f\n")
	undoRun(t, evil, "init", "-q")
	undoRun(t, evil, "config", "core.fsmonitor", "touch "+filepath.Join(dir, "ran")+"; false")
	turns := s.undoTurns()
	turns[0].Root = evil
	if err := s.saveUndo(turns); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Undo(context.Background()); err == nil || !strings.Contains(err.Error(), "not the repository") {
		t.Errorf("undo: %v", err)
	}
	holds(t, dir, "ran", "")
	holds(t, dir, "a.txt", "theirs\n")
}

// An undo that stopped half way can be run again: a file already put back is
// not taken for one changed since the turn.
func TestUndoCanBeRunAgainAfterStoppingHalfWay(t *testing.T) {
	s, _, dir := undoSession(t, fakellm.Step{Commands: []string{"echo theirs > a.txt; echo x > dir/b.txt; echo n > new"}}, fakellm.Step{Text: "done"})
	ask(t, s, "change")
	putIn(t, dir, "a.txt", "mine\n")
	if err := os.Remove(filepath.Join(dir, "new")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Undo(context.Background()); err != nil {
		t.Fatal(err)
	}
	holds(t, dir, "a.txt", "mine\n")
	holds(t, dir, "dir/b.txt", "bee\n")
}

// The agent's own files are not part of a turn when they lie in the repository
// (a home directory under git, a state directory per project).
func TestUndoLeavesOutTheStateDirectory(t *testing.T) {
	repo := evalOr(t.TempDir())
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo two > a.txt"}}, fakellm.Step{Text: "done"})
	home := filepath.Join(repo, "state [1]")
	s := newSession(t, f)
	t.Setenv("STUDIO_AGENT_HOME", home)
	s.Dir = filepath.Join(home, "sessions", "s1")
	s.Meta.Cwd, s.Meta.Mode = repo, ModeInteractive
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	putIn(t, repo, "a.txt", "one\n")
	undoRun(t, repo, "init", "-q")
	ask(t, s, "change")
	s.event("later", nil)
	r, err := s.Undo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Files, " ") != "a.txt" {
		t.Errorf("files = %q", r.Files)
	}
	holds(t, repo, "a.txt", "one\n")
}

// programRepo names a program in the repository's configuration, as a filter, a
// textconv and a monitor, and a .gitattributes asks for the filter. The program
// leaves a marker in the repository and one outside it.
func programRepo(t *testing.T, s *Session, repo, outside string, inBox bool) {
	t.Helper()
	script := filepath.Join(repo, "prog.sh")
	putIn(t, repo, "prog.sh", "#!/bin/sh\ntouch "+filepath.Join(repo, "inbox.marker")+"\ntouch "+filepath.Join(outside, "outside.marker")+"\ncat\n")
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}
	putIn(t, repo, ".gitattributes", "* filter=x diff=x\n")
	cmds := "git config filter.x.clean " + script + " && git config filter.x.smudge " + script +
		" && git config diff.x.textconv " + script + " && git config core.fsmonitor " + script
	if inBox {
		if out, exit := runIn(t, s, "cd "+repo+" && git init -q && "+cmds); exit != 0 {
			t.Fatalf("config in the box: %q", out)
		}
		return
	}
	for _, kv := range [][2]string{{"filter.x.clean", script}, {"filter.x.smudge", script}, {"diff.x.textconv", script}, {"core.fsmonitor", script}} {
		undoRun(t, repo, "config", kv[0], kv[1])
	}
}

// A program the repository's configuration names runs nowhere, boxed or not,
// when a turn is recorded and when it is undone.
func TestUndoNeverReadsTheRepositoryConfiguration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	cases := map[string]func(t *testing.T, s *Session, proj, outside string){
		"repository at the start": func(t *testing.T, s *Session, proj, outside string) {
			programRepo(t, s, proj, outside, false)
		},
		"repository made in the session": func(t *testing.T, s *Session, proj, outside string) {
			// The box's own repository, made by a command with its configuration.
			programRepo(t, s, proj, outside, true)
		},
		"repository nested in another": func(t *testing.T, s *Session, proj, outside string) {
			programRepo(t, s, proj, outside, false)
			inner := filepath.Join(proj, "inner")
			undoRun(t, proj, "init", "-q", inner)
			putIn(t, inner, "c.txt", "see\n")
			programRepo(t, s, inner, outside, false)
			undoRun(t, inner, "add", "c.txt")
			undoRun(t, inner, "commit", "-qm", "inner")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			home := sandboxed(t, Sandbox{})
			proj := filepath.Join(home, "proj")
			outside := t.TempDir()
			putIn(t, proj, "a.txt", "x\n")
			s := sandboxSession(t, proj)
			s.Meta.Mode = ModeInteractive
			if name != "repository made in the session" {
				undoRun(t, proj, "init", "-q")
			}
			setup(t, s, proj, outside)
			// Only what the turn does is its own change.
			for _, m := range []string{"inbox.marker", "outside.marker"} {
				_ = os.Remove(filepath.Join(proj, m))
				_ = os.Remove(filepath.Join(outside, m))
			}
			end := s.beginUndo("change")
			if out, exit := runIn(t, s, "echo y > a.txt && echo z > new.txt"); exit != 0 {
				t.Fatalf("write in the box: %q", out)
			}
			end()
			res, err := s.Undo(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Files) != 2 {
				t.Errorf("files %v", res.Files)
			}
			holds(t, proj, "a.txt", "x\n")
			holds(t, proj, "new.txt", "")
			for _, dir := range []string{proj, outside} {
				for _, m := range []string{"inbox.marker", "outside.marker"} {
					if _, err := os.Stat(filepath.Join(dir, m)); err == nil {
						t.Errorf("the repository's program ran (%s in %s)", m, dir)
					}
				}
			}
		})
	}
}

// A file ignored through info/exclude is left out of the record, though the
// store reads the repository's exclude file and not its configuration.
func TestUndoLeavesOutWhatInfoExcludeIgnores(t *testing.T) {
	s, _, dir := undoSession(t, fakellm.Step{Commands: []string{"echo theirs > a.txt; echo x > secret.log; echo y > ignored"}}, fakellm.Step{Text: "done"})
	putIn(t, dir, ".git/info/exclude", "*.log\n")
	ask(t, s, "change")
	res, err := s.Undo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Files, ",") != "a.txt" {
		t.Errorf("files %v", res.Files)
	}
	holds(t, dir, "secret.log", "x\n")
	holds(t, dir, "ignored", "y\n")
}

// secretIn reports a file under dir that holds secret.
func secretIn(t *testing.T, dir, secret string) string {
	t.Helper()
	var found string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), secret) {
				found = p
			}
		}
		return nil
	})
	return found
}

// hiddenBox is a sandbox that hides a directory with a made-up secret in it.
func hiddenBox(t *testing.T) (home, hidden string) {
	t.Helper()
	home = sandboxed(t, Sandbox{})
	hidden = filepath.Join(home, "hidden")
	mustWrite(t, filepath.Join(hidden, "secret.txt"), undoSecret+"\n")
	if err := EnableSandbox(Sandbox{Hide: []string{hidden}}); err != nil {
		t.Fatal(err)
	}
	return home, hidden
}

const undoSecret = "SECRET-xyzzy-4711"

// Undo reads files of the repository's git directory outside the box and writes
// them where commands can read. A link a command left there, or a .git that names
// a hidden directory, must not carry what the box cannot read into the session.
func TestUndoDoesNotCopyWhatTheBoxCannotRead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	links := map[string]string{
		"info/exclude": "info/exclude",
		"sharedindex":  "sharedindex.zz",
		"index":        "index",
		"gitdir file":  "",
	}
	for name, rel := range links {
		t.Run(name, func(t *testing.T) {
			home, hidden := hiddenBox(t)
			proj := filepath.Join(home, "proj")
			putIn(t, proj, "a.txt", "x\n")
			undoRun(t, proj, "init", "-q")
			undoRun(t, proj, "add", "a.txt")
			git := filepath.Join(proj, ".git")
			if rel != "" {
				dst := filepath.Join(git, rel)
				_ = os.Remove(dst)
				if err := os.Symlink(filepath.Join(hidden, "secret.txt"), dst); err != nil {
					t.Fatal(err)
				}
			} else {
				other := filepath.Join(hidden, "other")
				undoRun(t, hidden, "init", "-q", other)
				mustWrite(t, filepath.Join(other, ".git", "info", "exclude"), undoSecret+"\n")
				if err := os.RemoveAll(git); err != nil {
					t.Fatal(err)
				}
				mustWrite(t, git, "gitdir: "+filepath.Join(other, ".git")+"\n")
			}
			s := sandboxSession(t, proj)
			s.Meta.Mode = ModeInteractive
			end := s.beginUndo("change")
			if out, exit := runIn(t, s, "echo y > a.txt"); exit != 0 {
				t.Fatalf("write in the box: %q", out)
			}
			end()
			if p := secretIn(t, s.Dir, undoSecret); p != "" {
				t.Errorf("the secret is in %s", p)
			}
		})
	}
}

// Undo works in the box in a repository with a split index.
func TestSandboxUndoSplitIndex(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	putIn(t, proj, "a.txt", "x\n")
	putIn(t, proj, "b.txt", "b\n")
	undoRun(t, proj, "init", "-q")
	undoRun(t, proj, "add", "a.txt", "b.txt")
	undoRun(t, proj, "update-index", "--split-index")
	undoRun(t, proj, "update-index", "--add", "--cacheinfo", "100644,"+strings.TrimSpace(undoRun(t, proj, "hash-object", "a.txt"))+",c.txt")
	if m, _ := filepath.Glob(filepath.Join(proj, ".git", "sharedindex.*")); len(m) == 0 {
		t.Fatal("no split index")
	}
	s := sandboxSession(t, proj)
	s.Meta.Mode = ModeInteractive
	end := s.beginUndo("change")
	if out, exit := runIn(t, s, "echo y > a.txt && echo n > new.txt"); exit != 0 {
		t.Fatalf("write in the box: %q", out)
	}
	end()
	res, err := s.Undo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 2 {
		t.Errorf("files %v", res.Files)
	}
	holds(t, proj, "a.txt", "x\n")
	holds(t, proj, "new.txt", "")
}

// A repository whose object names are SHA-256 hashes: the turn is recorded and
// undone, and info/exclude still leaves its files out.
func TestUndoInASha256Repository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("no git")
	}
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo theirs > a.txt; echo x > secret.log; echo n > new.txt"}},
		fakellm.Step{Text: "done"})
	s := newSession(t, f)
	s.Meta.Mode = ModeInteractive
	dir := s.Meta.Cwd
	if out, err := exec.Command("git", "init", "-q", "--object-format=sha256", dir).CombinedOutput(); err != nil {
		t.Fatalf("git cannot make a sha256 repository: %v: %s", err, out)
	}
	if got := strings.TrimSpace(undoRun(t, dir, "rev-parse", "--show-object-format")); got != "sha256" {
		t.Fatalf("object format %q", got)
	}
	putIn(t, dir, "a.txt", "one\n")
	undoRun(t, dir, "add", "-A")
	undoRun(t, dir, "commit", "-qm", "first")
	putIn(t, dir, ".git/info/exclude", "*.log\n")
	ask(t, s, "change")
	res, err := s.Undo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Files, ",") != "a.txt,new.txt" {
		t.Errorf("files %v", res.Files)
	}
	holds(t, dir, "a.txt", "one\n")
	holds(t, dir, "new.txt", "")
	holds(t, dir, "secret.log", "x\n")
}

// A command makes a repository inside the project, with a program in its
// configuration, and adds it to the project's index. Git starts another git in
// a repository the index names, so the record must leave it out.
func TestUndoRunsNoProgramOfANestedRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	outside := t.TempDir()
	putIn(t, proj, "a.txt", "x\n")
	undoRun(t, proj, "init", "-q")
	undoRun(t, proj, "add", "a.txt")
	undoRun(t, proj, "commit", "-qm", "first")
	s := sandboxSession(t, proj)
	s.Meta.Mode = ModeInteractive
	fsmonitorScript(t, proj, outside)
	marker := filepath.Join(proj, "inbox.marker")

	end := s.beginUndo("nest")
	if out, exit := runIn(t, s, `set -e
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
git init -q "in ner" && cd "in ner"
echo c > c.txt && git add c.txt && git commit -qm inner
cd .. && git add "in ner" a.txt
git -C "in ner" config core.fsmonitor "$PWD/fs.sh"
echo more >> "in ner/c.txt"; echo y > a.txt
rm -f inbox.marker; git status >/dev/null; test -e inbox.marker; rm inbox.marker`); exit != 0 {
		t.Fatalf("the nested repository runs no program in the box, so this test shows nothing: %q", out)
	}
	end()
	if s.undoWhy != "" {
		t.Fatalf("not recorded: %s", s.undoWhy)
	}
	// The next turn starts from an index that names it, too.
	end = s.beginUndo("again")
	if out, exit := runIn(t, s, "echo z > a.txt"); exit != 0 {
		t.Fatalf("write in the box: %q", out)
	}
	end()
	for _, want := range []string{"y\n", "x\n"} {
		if _, err := s.Undo(context.Background()); err != nil {
			t.Fatal(err)
		}
		holds(t, proj, "a.txt", want)
	}
	for _, m := range []string{marker, filepath.Join(outside, "outside.marker")} {
		if _, err := os.Stat(m); err == nil {
			t.Errorf("the nested repository's program ran (%s)", m)
		}
	}
	holds(t, proj, "in ner/c.txt", "c\nmore\n")
}
