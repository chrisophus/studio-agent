package acpserver

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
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
	sess  *agent.Session // boxes git under --sandbox
	root  string
	head  string // the commit HEAD named before the command
	dirty map[string]fileState
}

// diffs finds each repository's root once per working directory.
// A directory outside any repository is looked up again each time.
type diffs struct {
	roots sync.Map // cwd -> root
}

func git(sess *agent.Session, root string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd, err := sess.GitCommand(ctx, root, append([]string{"-c", "core.quotePath=false"}, args...)...)
	if err != nil {
		return nil, err
	}
	// A status must not take the index lock a command may want.
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
	return cmd.Output()
}

func (d *diffs) root(sess *agent.Session, cwd string) string {
	if v, ok := d.roots.Load(cwd); ok {
		return v.(string)
	}
	root := ""
	if out, err := git(sess, cwd, "rev-parse", "--show-toplevel"); err == nil {
		root = strings.TrimRight(string(out), "\r\n")
	}
	if root != "" {
		// A failed lookup is not kept: git may have been busy, or a command
		// may run git init.
		d.roots.Store(cwd, root)
	}
	return root
}

// treeStatus is what git reports: the commit HEAD names ("" in a repository
// with no commit) and the changed or untracked paths with their status code.
// Ignored files are not listed.
type treeStatus struct {
	head  string
	paths map[string]string
}

func status(sess *agent.Session, root string) (treeStatus, error) {
	out, err := git(sess, root, "status", "--porcelain=v2", "--branch", "-z", "-uall")
	if err != nil {
		return treeStatus{}, err
	}
	ts := treeStatus{paths: map[string]string{}}
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		switch {
		case strings.HasPrefix(e, "# branch.oid "):
			if oid := e[len("# branch.oid "):]; oid != "(initial)" {
				ts.head = oid
			}
		case strings.HasPrefix(e, "? "):
			ts.paths[e[2:]] = "??"
		case strings.HasPrefix(e, "1 "):
			if f := strings.SplitN(e, " ", 9); len(f) == 9 {
				ts.paths[f[8]] = f[1]
			}
		case strings.HasPrefix(e, "u "):
			if f := strings.SplitN(e, " ", 11); len(f) == 11 {
				ts.paths[f[10]] = f[1]
			}
		case strings.HasPrefix(e, "2 "):
			if f := strings.SplitN(e, " ", 10); len(f) == 10 {
				ts.paths[f[9]] = f[1]
			}
			// A rename lists the old path next; it is gone from the tree.
			if i+1 < len(entries) {
				i++
				ts.paths[entries[i]] = " D"
			}
		}
	}
	return ts, nil
}

// before takes the snapshot for a command about to run in cwd, or nil when
// the directory is not in a repository or the comparison is off.
func (d *diffs) before(sess *agent.Session, cwd string) *snapshot {
	if _, off := os.LookupEnv(noDiffEnv); off {
		return nil
	}
	root := d.root(sess, cwd)
	if root == "" {
		return nil
	}
	ts, err := status(sess, root)
	if err != nil {
		return nil
	}
	budget := int64(snapshotBudget)
	snap := &snapshot{sess: sess, root: root, head: ts.head, dirty: map[string]fileState{}}
	for _, p := range sortedKeys(ts.paths) {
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
	now, err := status(s.sess, s.root)
	if err != nil {
		return nil
	}
	set := map[string]string{}
	for p := range s.dirty {
		set[p] = ""
	}
	for p, code := range now.paths {
		set[p] = code
	}
	if s.head != "" && now.head != s.head {
		// The command moved HEAD (a commit, reset or checkout): files it
		// changed may be clean now, so name them from the two commits.
		if out, err := git(s.sess, s.root, "diff", "--name-only", "-z", "--no-renames", "--no-textconv", s.head, "HEAD"); err == nil {
			for _, p := range strings.Split(string(out), "\x00") {
				if _, ok := set[p]; !ok && p != "" {
					set[p] = ""
				}
			}
		}
	}
	// What a file clean before the command held is what the commit HEAD
	// named before the command has.
	var clean []string
	for p, code := range set {
		if _, ok := s.dirty[p]; !ok && code != "??" {
			clean = append(clean, p)
		}
	}
	var olds map[string]oldFile
	if len(clean) > 0 && s.head != "" {
		sort.Strings(clean)
		olds = readOld(s.sess, s.root, s.head, clean)
	}
	var changes []change
	// One budget for all the new text kept, so a command that writes
	// thousands of files cannot make the server hold them all.
	budget := int64(snapshotBudget)
	for _, p := range sortedKeys(set) {
		cur := readState(filepath.Join(s.root, p), &budget)
		c := change{path: p, new: cur}
		if prev, ok := s.dirty[p]; ok {
			c.old = prev
		} else if set[p] != "??" {
			o, ok := olds[p]
			if !ok {
				continue
			}
			c.old = o.state
		}
		c.oldText = string(c.old.data)
		if same(c.old, c.new) {
			budget += int64(len(cur.data)) // unchanged: not kept
			continue
		}
		c.binary = c.old.binary() || c.new.binary()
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

// oldFile is a path as a commit has it.
type oldFile struct {
	state fileState
}

// readOld reads paths as the commit has them, in one git call. A file larger
// than the limit is not read into memory: it comes back big, and is only
// listed.
func readOld(sess *agent.Session, root, commit string, paths []string) map[string]oldFile {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd, err := sess.GitCommand(ctx, root, "cat-file", "--batch")
	if err != nil {
		return nil
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
	var in strings.Builder
	for _, p := range paths {
		in.WriteString(commit + ":" + p + "\n")
	}
	cmd.Stdin = strings.NewReader(in.String())
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	if err := cmd.Start(); err != nil {
		return nil
	}
	res := map[string]oldFile{}
	r := bufio.NewReader(stdout)
	budget := int64(snapshotBudget)
	for _, p := range paths {
		header, err := r.ReadString('\n')
		if err != nil {
			break
		}
		header = strings.TrimRight(header, "\r\n")
		// A missing object echoes the input, which may hold spaces.
		if strings.HasSuffix(header, " missing") || strings.HasSuffix(header, " ambiguous") {
			res[p] = oldFile{} // not in that commit: it did not exist
			continue
		}
		// Otherwise: <oid> <type> <size>, with no spaces in it.
		f := strings.Fields(header)
		if len(f) != 3 {
			break
		}
		size, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			break
		}
		st := fileState{exists: true, size: size}
		if f[1] != "blob" || size > maxDiffBytes || size > budget {
			st.big = true
			if _, err := io.CopyN(io.Discard, r, size+1); err != nil {
				break
			}
			if f[1] != "blob" {
				continue // a submodule or the like: no text to compare
			}
		} else {
			buf := make([]byte, size+1) // the content and its newline
			if _, err := io.ReadFull(r, buf); err != nil {
				break
			}
			budget -= size
			st.data = buf[:size]
		}
		res[p] = oldFile{state: st}
	}
	// It was read to the end or is no longer wanted; how it ends does not matter.
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return res
}
