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
	if last := msgs[len(msgs)-1]; !strings.Contains(last, "The user undid the file changes") || !strings.Contains(last, "dir/b.txt") {
		t.Errorf("the model was not told: %s", last)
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
