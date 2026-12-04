package acpserver

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// The agent edits files through its shell, so an ACP client sees a command
// and never the change. When the session's directory is in a git repository,
// the server compares the working tree before and after each command and
// adds the changes to the command's final update as diff blocks. Nothing here
// reaches the model.

const (
	// maxDiffFiles and maxDiffBytes bound what one command reports; past
	// either, the paths are listed and the text left out.
	maxDiffFiles = 20
	maxDiffBytes = 200 * 1000
	// snapshotBudget bounds the file content read before a command.
	snapshotBudget = 8 << 20
	gitTimeout     = 15 * time.Second
	// noDiffEnv switches the comparison off when it is set. The studio sets
	// it: it has its own Changes report.
	noDiffEnv = "STUDIO_AGENT_NO_DIFF"
)

// fileState is one path as it is on disk. big is a file too large to keep or
// show; it is compared by size and modification time only.
type fileState struct {
	exists bool
	big    bool
	size   int64
	mod    time.Time
	data   []byte
}

func (f fileState) binary() bool { return bytes.IndexByte(f.data, 0) >= 0 }

// readState reads path, keeping its content when it is small enough and
// *budget allows. Anything but a regular file counts as absent.
func readState(path string, budget *int64) fileState {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return fileState{}
	}
	st := fileState{exists: true, size: fi.Size(), mod: fi.ModTime()}
	if st.size > maxDiffBytes || st.size > *budget {
		st.big = true
		return st
	}
	data, err := os.ReadFile(path)
	if err != nil {
		st.big = true
		return st
	}
	*budget -= int64(len(data))
	st.data = data
	return st
}

// same reports whether two states hold the same file.
func same(a, b fileState) bool {
	if a.exists != b.exists {
		return false
	}
	if !a.exists {
		return true
	}
	if a.big || b.big {
		return a.size == b.size && a.mod.Equal(b.mod)
	}
	return bytes.Equal(a.data, b.data)
}

// snapshot is the tree before a command: which files git called changed, and
// what they held.
type snapshot struct {
	root  string
	dirty map[string]fileState
}

// diffs finds each repository's root once per working directory.
type diffs struct {
	roots sync.Map // cwd -> root, "" when there is no repository
}

func git(root string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root, "-c", "core.quotePath=false"}, args...)...)
	// A status must not take the index lock a command may want.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	return cmd.Output()
}

func (d *diffs) root(cwd string) string {
	if v, ok := d.roots.Load(cwd); ok {
		return v.(string)
	}
	root := ""
	if out, err := git(cwd, "rev-parse", "--show-toplevel"); err == nil {
		root = strings.TrimRight(string(out), "\r\n")
	}
	d.roots.Store(cwd, root)
	return root
}

// status lists the paths git calls changed or untracked, with their
// two-letter status. Ignored files are not listed.
func status(root string) (map[string]string, error) {
	out, err := git(root, "status", "--porcelain", "-z", "-uall")
	if err != nil {
		return nil, err
	}
	paths := map[string]string{}
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		code := e[:2]
		paths[e[3:]] = code
		if (code[0] == 'R' || code[0] == 'C') && i+1 < len(entries) {
			// A rename lists the old path next; it is gone from the tree.
			i++
			paths[entries[i]] = " D"
		}
	}
	return paths, nil
}

// before takes the snapshot for a command about to run in cwd, or nil when
// the directory is not in a repository or the comparison is off.
func (d *diffs) before(cwd string) *snapshot {
	if _, off := os.LookupEnv(noDiffEnv); off {
		return nil
	}
	root := d.root(cwd)
	if root == "" {
		return nil
	}
	paths, err := status(root)
	if err != nil {
		return nil
	}
	budget := int64(snapshotBudget)
	snap := &snapshot{root: root, dirty: map[string]fileState{}}
	for _, p := range sortedKeys(paths) {
		snap.dirty[p] = readState(filepath.Join(root, p), &budget)
	}
	return snap
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// headSide is a tracked file as the last commit has it.
type headSide struct {
	old    string
	binary bool
}

type change struct {
	path     string
	old, new fileState
	oldText  string
	binary   bool
	tooBig   bool
}

// after compares the tree with the snapshot and returns what to add to the
// command's final update: a diff block per changed file and, when something
// was left out, a text block naming it.
func (s *snapshot) after() []acp.ToolCallContent {
	if s == nil {
		return nil
	}
	now, err := status(s.root)
	if err != nil {
		return nil
	}
	set := map[string]string{}
	for p := range s.dirty {
		set[p] = ""
	}
	for p, code := range now {
		set[p] = code
	}
	var head map[string]headSide // read when a file clean before needs it
	var changes []change
	for _, p := range sortedKeys(set) {
		budget := int64(snapshotBudget)
		cur := readState(filepath.Join(s.root, p), &budget)
		c := change{path: p, new: cur}
		if prev, ok := s.dirty[p]; ok {
			c.old = prev
			c.oldText = string(prev.data)
		} else if set[p] != "??" {
			// Clean before: what it held is what the last commit has.
			if head == nil {
				head = readHead(s.root)
			}
			h, ok := head[p]
			if !ok {
				continue
			}
			c.old = fileState{exists: true, data: []byte(h.old)}
			c.oldText = h.old
			if h.binary {
				c.binary = true
			}
		}
		if same(c.old, c.new) {
			continue
		}
		c.binary = c.binary || c.old.binary() || c.new.binary()
		c.tooBig = c.old.big || c.new.big
		changes = append(changes, c)
	}

	var blocks []acp.ToolCallContent
	var binary, left []string
	files, size := 0, 0
	for _, c := range changes {
		switch {
		case c.binary:
			binary = append(binary, c.path)
			continue
		case c.tooBig || files >= maxDiffFiles || size+len(c.old.data)+len(c.new.data) > maxDiffBytes:
			left = append(left, c.path)
			continue
		}
		files++
		size += len(c.old.data) + len(c.new.data)
		abs := filepath.Join(s.root, c.path)
		if c.old.exists {
			blocks = append(blocks, acp.ToolDiffContent(abs, string(c.new.data), c.oldText))
		} else {
			blocks = append(blocks, acp.ToolDiffContent(abs, string(c.new.data)))
		}
	}
	var notes []string
	if len(binary) > 0 {
		notes = append(notes, "Binary files changed (not shown): "+strings.Join(binary, ", "))
	}
	if len(left) > 0 {
		notes = append(notes, fmt.Sprintf("Diff left out (more than %d files or %d kB of text, or a file too large to show): %s",
			maxDiffFiles, maxDiffBytes/1000, strings.Join(left, ", ")))
	}
	if len(notes) > 0 {
		blocks = append(blocks, acp.ToolContent(acp.TextBlock(strings.Join(notes, "\n"))))
	}
	return blocks
}

// readHead reads what the last commit held of every tracked file that now
// differs from it, in one git call. With full-file context, each file's old
// text is its context and removed lines.
func readHead(root string) map[string]headSide {
	out, err := git(root, "diff", "HEAD", "--no-color", "--no-ext-diff", "--no-renames", "--unified=2000000000")
	if err != nil {
		return nil
	}
	res := map[string]headSide{}
	var cur string
	var side headSide
	var old []string
	inHunk, valid, lastWasOld := false, false, false
	flush := func() {
		if valid {
			side.old = strings.Join(old, "")
			res[cur] = side
		}
		side, old, inHunk, valid = headSide{}, nil, false, false
	}
	for _, line := range strings.SplitAfter(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flush()
			cur, valid = diffPath(strings.TrimRight(line[len("diff --git "):], "\n"))
		case !valid:
		case !inHunk && strings.HasPrefix(line, "Binary files "):
			side.binary = true
		case !inHunk && strings.HasPrefix(line, "@@"):
			inHunk = true
		case !inHunk:
		case strings.HasPrefix(line, "\\"):
			// "No newline at end of file" refers to the line before it.
			if n := len(old); n > 0 && lastWasOld {
				old[n-1] = strings.TrimSuffix(old[n-1], "\n")
			}
		case strings.HasPrefix(line, "-"), strings.HasPrefix(line, " "):
			old = append(old, line[1:])
			lastWasOld = true
		case strings.HasPrefix(line, "+"):
			lastWasOld = false
		}
	}
	flush()
	return res
}

// diffPath takes the path out of the rest of a "diff --git a/P b/P" line.
// Without renames both sides name the same path.
func diffPath(rest string) (string, bool) {
	if strings.HasPrefix(rest, `"`) {
		i := strings.Index(rest, `" "`)
		if i < 0 {
			return "", false
		}
		p, err := strconv.Unquote(rest[:i+1])
		if err != nil || !strings.HasPrefix(p, "a/") {
			return "", false
		}
		return p[2:], true
	}
	if len(rest) < 5 || len(rest)%2 == 0 {
		return "", false
	}
	half := (len(rest) - 1) / 2
	if !strings.HasPrefix(rest, "a/") || rest[half] != ' ' || rest[half+1:half+3] != "b/" {
		return "", false
	}
	return rest[2:half], true
}
