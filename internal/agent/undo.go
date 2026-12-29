package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Undo puts back the files a turn changed. An interactive session in a git
// repository has the work tree recorded as a git tree before and after each
// prompt. The trees are made with an index and an object store of the
// session's own (<session>/undo), so the repository's index, history and
// objects are not touched. Ignored files, files outside the repository and the
// insides of submodules are not recorded.

const (
	undoDir  = "undo"
	undoFile = "turns.json"
	// maxUndo is how many turns can be undone.
	maxUndo = 20
	// maxUndoUntracked bounds the untracked files a snapshot copies: past it
	// (a data set nobody ignored) the turn is not recorded.
	maxUndoUntracked = 50 << 20
	undoTimeout      = 15 * time.Second
	emptyTreeMode    = "000000"
	submoduleMode    = "160000"
)

// undoTurn is a turn that changed files: the work tree before and after it.
type undoTurn struct {
	Root    string `json:"root"`
	Before  string `json:"before"`
	After   string `json:"after"`
	Head    string `json:"head,omitempty"` // the commit before the turn
	HeadEnd string `json:"head_end,omitempty"`
	Request string `json:"request"`
}

// UndoResult is what Undo put back.
type UndoResult struct {
	// Files are the paths put back, relative to the repository's root.
	Files []string `json:"files"`
	// Request is the start of the message whose turn was undone.
	Request string `json:"request"`
	// Committed says the turn moved HEAD; its commits are left in place.
	Committed bool `json:"committed"`
	// Left is how many earlier turns can still be undone.
	Left int `json:"left"`
}

// repoGit runs git in dir to ask the repository for a fact (its root, where it
// keeps a file, HEAD). It goes through GitCommand: with --sandbox in the box,
// since the repository's configuration is read here. It is the only way undo
// reads the repository's configuration, and it runs no program.
func (s *Session) repoGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd, err := s.GitCommand(ctx, dir, args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
	return runUndoGit(ctx, cmd, nil, args[0])
}

func runUndoGit(ctx context.Context, cmd *exec.Cmd, stdin []byte, name string) ([]byte, error) {
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("git %s: %w", name, ctx.Err())
		}
		msg, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("git %s: %w: %s", name, err, msg)
	}
	return out, nil
}

// undoGitDir is the git directory of the undo store, in the session's undo
// directory, which commands cannot write. Every git call of the store uses it
// (GIT_DIR) with the repository's root as the work tree, so the repository's own
// `config` is never read: a program it names, or a filter a .gitattributes asks
// for, is not defined and does not run.
func (s *Session) undoGitDir() string { return filepath.Join(s.Dir, undoDir, "git") }

// ensureUndoGitDir makes the store's git directory. Its synthetic config takes
// the object format (sha1 or sha256) of the repository at root, which is asked
// through repoGit, since the store reads that repository's index and objects.
func (s *Session) ensureUndoGitDir(ctx context.Context, root string) error {
	dir := s.undoGitDir()
	for _, d := range []string{"refs", "info", "../objects"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return err
		}
	}
	cfg := "[core]\n\trepositoryformatversion = 0\n"
	if out, err := s.repoGit(ctx, root, "rev-parse", "--show-object-format"); err == nil && strings.TrimSpace(string(out)) == "sha256" {
		cfg = "[core]\n\trepositoryformatversion = 1\n[extensions]\n\tobjectFormat = sha256\n"
	}
	if old, err := readFileIn(s.Dir, filepath.Join(undoDir, "git", "config")); err != nil || string(old) != cfg {
		if err := writeFileIn(s.Dir, filepath.Join(undoDir, "git", "config"), []byte(cfg)); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return writeFileIn(s.Dir, filepath.Join(undoDir, "git", "HEAD"), []byte("ref: refs/heads/undo\n"))
	}
	return nil
}

// undoIndex is the index file of the store's calls.
func (s *Session) undoIndex() string { return filepath.Join(s.Dir, undoDir, "index") }

// undoGit runs git on the work tree root with the store's git directory. The
// repository's objects are read as an alternate.
func (s *Session) undoGit(ctx context.Context, root, objects string, stdin []byte, args ...string) ([]byte, error) {
	if err := s.ensureUndoGitDir(ctx, root); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	// What the caller's environment could use to point git elsewhere goes.
	own := map[string]bool{}
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM"} {
		own[k] = true
	}
	more := os.Getenv("GIT_ALTERNATE_OBJECT_DIRECTORIES")
	for _, kv := range s.gitEnv() {
		if name, _, _ := strings.Cut(kv, "="); !own[name] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	alt := objects
	if strings.ContainsRune(alt, os.PathListSeparator) {
		alt = strconv.Quote(alt) // git reads a quoted path whole
	}
	if more != "" {
		alt += string(os.PathListSeparator) + more
	}
	cmd.Env = append(cmd.Env,
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_DIR="+s.undoGitDir(),
		"GIT_WORK_TREE="+root,
		"GIT_INDEX_FILE="+s.undoIndex(),
		"GIT_OBJECT_DIRECTORY="+filepath.Join(s.Dir, undoDir, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+alt)
	return runUndoGit(ctx, cmd, stdin, args[0])
}

// gitPath is where the repository keeps name ("index", "objects").
func (s *Session) gitPath(ctx context.Context, root, name string) (string, error) {
	out, err := s.repoGit(ctx, root, "rev-parse", "--git-path", name)
	if err != nil {
		return "", err
	}
	p := strings.TrimRight(string(out), "\r\n")
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return p, nil
}

var errRepoFileMissing = errors.New("no such file")

// readRepoFile reads a file in the repository's git directory. Commands can
// write there and may have left a link, so with --sandbox it is read in the box:
// the agent gets what a command could read itself. It returns the file's
// modification time too. A file the box cannot read is an error; errors.Is
// errRepoFileMissing says nothing (not even a link) is there.
func (s *Session) readRepoFile(ctx context.Context, path string) ([]byte, time.Time, error) {
	if currentSandbox() == nil {
		fi, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, time.Time{}, errRepoFileMissing
		}
		if err != nil {
			return nil, time.Time{}, err
		}
		data, err := os.ReadFile(path)
		return data, fi.ModTime(), err
	}
	const script = `if [ ! -e "$1" ] && [ ! -L "$1" ]; then exit 3; fi
stat -L -c %.9Y -- "$1" || exit 4
cat -- "$1" || exit 4`
	cmd, err := s.boxCommand(ctx, []string{"sh", "-c", script, "sh", path})
	if err != nil {
		return nil, time.Time{}, err
	}
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 3 {
			return nil, time.Time{}, errRepoFileMissing
		}
		return nil, time.Time{}, fmt.Errorf("read %s in the box: %w", path, err)
	}
	line, data, _ := bytes.Cut(out, []byte("\n"))
	secs, frac, _ := strings.Cut(string(line), ".")
	sec, err1 := strconv.ParseInt(secs, 10, 64)
	ns, err2 := strconv.ParseInt((frac + "000000000")[:9], 10, 64)
	if err1 != nil || err2 != nil {
		return nil, time.Time{}, fmt.Errorf("read %s in the box: no modification time", path)
	}
	return data, time.Unix(sec, ns), nil
}

// sharedIndexes lists the sharedindex.* files of a git directory, in the box
// with --sandbox, so a link to a directory the box cannot see lists nothing.
func (s *Session) sharedIndexes(ctx context.Context, dir string) []string {
	if currentSandbox() == nil {
		files, _ := filepath.Glob(filepath.Join(dir, "sharedindex.*"))
		return files
	}
	const script = `for f in "$1"/sharedindex.*; do if [ -e "$f" ] || [ -L "$f" ]; then printf '%s\0' "$f"; fi; done`
	cmd, err := s.boxCommand(ctx, []string{"sh", "-c", script, "sh", dir})
	if err != nil {
		return nil
	}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files
}

// copyExclude gives the store the repository's info/exclude, which git reads
// from the git directory it works in.
func (s *Session) copyExclude(ctx context.Context, root string) error {
	src, err := s.gitPath(ctx, root, "info/exclude")
	if err != nil {
		return err
	}
	dst := filepath.Join(s.undoGitDir(), "info", "exclude")
	data, _, err := s.readRepoFile(ctx, src)
	if err != nil {
		// A file the box cannot read counts as missing.
		err = os.Remove(dst)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return err
	}
	return writeFileIn(s.Dir, filepath.Join(undoDir, "git", "info", "exclude"), data)
}

// dropSubmodules takes the repositories inside this one out of the store's
// index. For each one an index names, "git add" starts "git status" in it, and
// that git reads the inner repository's own configuration, which a command can
// write: a program it names would run outside the box. "git add" puts them back
// as it finds them in the work tree, from their HEAD alone, so the tree still
// has them. The index is the agent's copy, so no command can add one meanwhile.
func (s *Session) dropSubmodules(ctx context.Context, root, objects string) error {
	out, err := s.undoGit(ctx, root, objects, nil, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	var paths bytes.Buffer
	for _, e := range strings.Split(string(out), "\x00") {
		if info, p, ok := strings.Cut(e, "\t"); ok && strings.HasPrefix(info, submoduleMode+" ") {
			paths.WriteString(p + "\x00")
		}
	}
	if paths.Len() == 0 {
		return nil
	}
	_, err = s.undoGit(ctx, root, objects, paths.Bytes(), "update-index", "--force-remove", "-z", "--stdin")
	return err
}

// snapTree records the work tree of root and returns the tree's id.
func (s *Session) snapTree(ctx context.Context, root string) (string, error) {
	// The agent's state directory may lie in the repository; its files change
	// all the time and are no part of a turn.
	paths := []string{"--", "."}
	if home := evalOr(Home()); within(home, root) {
		rel, err := filepath.Rel(root, home)
		if err != nil {
			return "", err
		}
		if rel == "." {
			return "", errors.New("the repository is the agent's own state directory")
		}
		paths = append(paths, ":(top,exclude,literal)"+filepath.ToSlash(rel))
	}
	objects, err := s.gitPath(ctx, root, "objects")
	if err != nil {
		return "", err
	}
	if err := s.ensureUndoGitDir(ctx, root); err != nil {
		return "", err
	}
	if err := s.copyExclude(ctx, root); err != nil {
		return "", err
	}
	// Starting from the repository's index, only files changed since it was
	// written are read. It keeps its time: git reads again any file as new as
	// the index, whose size and time alone cannot show a change.
	own, err := s.gitPath(ctx, root, "index")
	if err != nil {
		return "", err
	}
	index := s.undoIndex()
	_ = os.Remove(index)
	data, mod, err := s.readRepoFile(ctx, own)
	if err != nil && !errors.Is(err, errRepoFileMissing) {
		return "", err
	}
	if err == nil {
		if err := writeFileIn(s.Dir, filepath.Join(undoDir, "index"), data); err != nil {
			return "", err
		}
		if err := os.Chtimes(index, mod, mod); err != nil {
			return "", err
		}
		// A split index (core.splitIndex) names sharedindex.<sha> files that
		// git looks for beside the index, in the git directory.
		old, _ := filepath.Glob(filepath.Join(s.undoGitDir(), "sharedindex.*"))
		for _, f := range old {
			_ = os.Remove(f)
		}
		for _, f := range s.sharedIndexes(ctx, filepath.Dir(own)) {
			// A file the box cannot read counts as missing.
			data, _, err := s.readRepoFile(ctx, f)
			if err != nil {
				continue
			}
			if err := writeFileIn(s.Dir, filepath.Join(undoDir, "git", filepath.Base(f)), data); err != nil {
				return "", err
			}
		}
	}
	defer os.Remove(index)
	if err := s.dropSubmodules(ctx, root, objects); err != nil {
		return "", err
	}
	out, err := s.undoGit(ctx, root, objects, nil, append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, paths...)...)
	if err != nil {
		return "", err
	}
	var size int64
	for _, p := range strings.Split(string(out), "\x00") {
		if fi, err := os.Lstat(filepath.Join(root, p)); p != "" && err == nil && fi.Mode().IsRegular() {
			size += fi.Size()
		}
	}
	if size > maxUndoUntracked {
		return "", fmt.Errorf("the repository has %d MB of untracked files (the limit is %d MB)", size>>20, maxUndoUntracked>>20)
	}
	if _, err := s.undoGit(ctx, root, objects, nil, append([]string{"add", "-A"}, paths...)...); err != nil {
		return "", err
	}
	tree, err := s.undoGit(ctx, root, objects, nil, "write-tree")
	return strings.TrimSpace(string(tree)), err
}

func (s *Session) undoHead(ctx context.Context, root string) string {
	out, _ := s.repoGit(ctx, root, "rev-parse", "-q", "--verify", "HEAD")
	return strings.TrimSpace(string(out))
}

// beginUndo records the tree before a prompt and returns the function that
// records it after. A turn that cannot be recorded runs all the same; Undo
// then says why there is nothing to undo.
func (s *Session) beginUndo(request string) (end func()) {
	end = func() {}
	if s.Meta.Mode != ModeInteractive || s.Meta.Parent != "" || s.undoTooSlow {
		return end
	}
	s.undoWhy = ""
	if _, off := os.LookupEnv("STUDIO_AGENT_NO_DIFF"); off {
		s.undoWhy = "STUDIO_AGENT_NO_DIFF is set"
		return end
	}
	fail := func(err error) {
		s.undoWhy = err.Error()
		// Do not make every later turn wait as long for nothing.
		s.undoTooSlow = errors.Is(err, context.DeadlineExceeded)
		s.event("undo_not_recorded", map[string]any{"error": s.undoWhy})
	}
	ctx, cancel := context.WithTimeout(context.Background(), undoTimeout)
	defer cancel()
	out, err := s.repoGit(ctx, s.Meta.Cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		s.undoWhy = "the session's directory is not in a git repository"
		return end
	}
	t := undoTurn{Root: strings.TrimRight(string(out), "\r\n")}
	if t.Before, err = s.snapTree(ctx, t.Root); err != nil {
		fail(err)
		return end
	}
	t.Head = s.undoHead(ctx, t.Root)
	first, _, _ := strings.Cut(strings.TrimSpace(request), "\n")
	t.Request = CutBytes(first, 80)
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), undoTimeout)
		defer cancel()
		if t.After, err = s.snapTree(ctx, t.Root); err != nil {
			fail(err)
			return
		}
		if t.After == t.Before {
			return
		}
		t.HeadEnd = s.undoHead(ctx, t.Root)
		turns := append(s.undoTurns(), t)
		if n := len(turns) - maxUndo; n > 0 {
			turns = turns[n:]
		}
		if err := s.saveUndo(turns); err != nil {
			fail(err)
		}
	}
}

func (s *Session) undoTurns() []undoTurn {
	var turns []undoTurn
	if data, err := readFileIn(s.Dir, filepath.Join(undoDir, undoFile)); err == nil {
		_ = json.Unmarshal(data, &turns)
	}
	return turns
}

func (s *Session) saveUndo(turns []undoTurn) error {
	data, err := json.Marshal(turns)
	if err != nil {
		return err
	}
	return writeFileIn(s.Dir, filepath.Join(undoDir, undoFile), data)
}

// treeChange is a path that differs between two trees.
type treeChange struct {
	path             string
	oldMode, newMode string
}

func (s *Session) treeDiff(ctx context.Context, root, objects, from, to string) ([]treeChange, error) {
	out, err := s.undoGit(ctx, root, objects, nil, "diff-tree", "-r", "-z", "--raw", "--no-renames", from, to)
	if err != nil {
		return nil, err
	}
	var changes []treeChange
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		f := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(f) < 5 {
			return nil, fmt.Errorf("git diff-tree said %q", fields[i])
		}
		changes = append(changes, treeChange{path: fields[i+1], oldMode: f[0], newMode: f[1]})
	}
	return changes, nil
}

// Undo puts the files the last recorded turn changed back to what they held
// before it. It changes nothing when any of them has changed since, so that
// work done after the turn is never lost. Commits the turn made stay. The
// caller makes sure no prompt is running. The model is told with the next
// prompt.
func (s *Session) Undo(ctx context.Context) (UndoResult, error) {
	turns := s.undoTurns()
	if len(turns) == 0 {
		if s.undoWhy != "" {
			return UndoResult{}, fmt.Errorf("nothing to undo: %s", s.undoWhy)
		}
		return UndoResult{}, errors.New("nothing to undo: no turn of this session changed files in the repository")
	}
	t := turns[len(turns)-1]
	ctx, cancel := context.WithTimeout(ctx, 4*undoTimeout)
	defer cancel()
	// The record says where to write; it must be this session's repository.
	if out, err := s.repoGit(ctx, s.Meta.Cwd, "rev-parse", "--show-toplevel"); err != nil {
		return UndoResult{}, err
	} else if top := strings.TrimRight(string(out), "\r\n"); top != t.Root {
		return UndoResult{}, fmt.Errorf("not undone: the turn ran in %s, which is not the repository of the session's directory now", t.Root)
	}
	objects, err := s.gitPath(ctx, t.Root, "objects")
	if err != nil {
		return UndoResult{}, err
	}
	changes, err := s.treeDiff(ctx, t.Root, objects, t.Before, t.After)
	if err != nil {
		return UndoResult{}, err
	}
	now, err := s.snapTree(ctx, t.Root)
	if err != nil {
		return UndoResult{}, err
	}
	since, err := s.treeDiff(ctx, t.Root, objects, t.After, now)
	if err != nil {
		return UndoResult{}, err
	}
	left, err := s.treeDiff(ctx, t.Root, objects, t.Before, now)
	if err != nil {
		return UndoResult{}, err
	}
	// A path that holds what it did before the turn is undone already, by hand
	// or by an undo that stopped half way.
	differs := map[string]bool{}
	for _, c := range left {
		differs[c.path] = true
	}
	res := UndoResult{Files: []string{}, Request: t.Request, Committed: t.Head != t.HeadEnd, Left: len(turns) - 1}
	touched := map[string]bool{}
	var restore bytes.Buffer
	var remove []string
	for _, c := range changes {
		if c.oldMode == submoduleMode || c.newMode == submoduleMode {
			continue
		}
		touched[c.path] = true
		res.Files = append(res.Files, c.path)
		if c.oldMode == emptyTreeMode {
			remove = append(remove, c.path)
		} else {
			restore.WriteString(c.path + "\x00")
		}
	}
	var drift []string
	for _, c := range since {
		if touched[c.path] && differs[c.path] {
			drift = append(drift, c.path)
		}
	}
	if len(drift) > 0 {
		return UndoResult{}, fmt.Errorf("not undone: changed since that turn: %s", listPaths(drift))
	}

	// Files the turn added go first: one may stand where a directory was.
	// os.Root keeps the removals in the repository whatever links are in it.
	root, err := os.OpenRoot(t.Root)
	if err != nil {
		return UndoResult{}, err
	}
	defer root.Close()
	sort.Sort(sort.Reverse(sort.StringSlice(remove)))
	for _, p := range remove {
		if err := root.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return UndoResult{}, fmt.Errorf("undone only in part: %w", err)
		}
		// The directories it leaves empty go with it; git does not keep them.
		for d := filepath.Dir(p); d != "."; d = filepath.Dir(d) {
			if root.Remove(d) != nil {
				break
			}
		}
	}
	if restore.Len() > 0 {
		index := s.undoIndex()
		_ = os.Remove(index)
		defer os.Remove(index)
		if _, err := s.undoGit(ctx, t.Root, objects, nil, "read-tree", t.Before); err != nil {
			return UndoResult{}, fmt.Errorf("undone only in part: %w", err)
		}
		if _, err := s.undoGit(ctx, t.Root, objects, restore.Bytes(), "checkout-index", "-f", "-z", "--stdin"); err != nil {
			return UndoResult{}, fmt.Errorf("undone only in part: %w", err)
		}
	}
	if err := s.saveUndo(turns[:len(turns)-1]); err != nil {
		return UndoResult{}, err
	}
	s.event("undo", map[string]any{"files": len(res.Files), "committed": res.Committed})
	note := fmt.Sprintf("[harness] The user undid the file changes of the turn that began %q. These files are back to what they held before it: %s.", t.Request, listPaths(res.Files))
	if res.Committed {
		note += " Commits made in that turn are still in the history."
	}
	s.typedMu.Lock()
	s.undone = append(s.undone, note)
	s.typedMu.Unlock()
	return res, nil
}

// undoneNote is what the person undid since the model's last turn, for the
// next prompt, or "".
func (s *Session) undoneNote() string {
	s.typedMu.Lock()
	defer s.typedMu.Unlock()
	notes := s.undone
	s.undone = nil
	return strings.Join(notes, "\n")
}

func listPaths(paths []string) string {
	const most = 20
	if len(paths) > most {
		return fmt.Sprintf("%s and %d more", strings.Join(paths[:most], ", "), len(paths)-most)
	}
	return strings.Join(paths, ", ")
}
