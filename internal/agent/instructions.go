package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/chrisophus/studio-agent/internal/config"
)

// NoInstructionsEnv turns off reading instruction files when it is set, to
// anything.
const NoInstructionsEnv = "STUDIO_AGENT_NO_INSTRUCTIONS"

// maxInstructionBytes caps the instruction files in the system prompt.
const maxInstructionBytes = 40 * 1000

// InstructionFile is an instruction file a session read, as meta.json and
// the "instructions" event record it.
type InstructionFile struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
	// Omitted is set for a file left out of the prompt by the size cap.
	Omitted bool `json:"omitted,omitempty"`
}

// readable returns the text of the first of names in dir that can be read.
func readable(dir string, names ...string) (path, text string, ok bool) {
	for _, n := range names {
		p := filepath.Join(dir, n)
		// Only a regular file: a symlink could point at a secret and a FIFO
		// would block the read.
		if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if b, err := os.ReadFile(p); err == nil {
			return p, string(b), true
		}
	}
	return "", "", false
}

// instructionCeiling, when set, is a directory the search for a repository
// does not go up to. Tests set it so that what lies above their temporary
// directory does not matter.
var instructionCeiling string

// repoRoot is the nearest directory at or above cwd that holds a .git, or cwd
// when there is none.
func repoRoot(cwd string) string {
	for dir := cwd; ; {
		if dir == instructionCeiling {
			return cwd
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir {
			return cwd
		}
		dir = up
	}
}

// instructionFiles reads the files that tell the agent about the person and
// the repository, farthest first: the person's own AGENTS.md beside the
// settings file, then each directory's AGENTS.md (or CLAUDE.md, when there is
// no AGENTS.md) from the repository root down to cwd. It returns the text for
// the system prompt and the list of files. Missing or unreadable files are
// skipped. Past the cap the nearest files stay whole and the rest are named
// in one line.
func instructionFiles(cwd string) (string, []InstructionFile) {
	if _, off := os.LookupEnv(NoInstructionsEnv); off {
		return "", nil
	}
	type file struct{ path, text string }
	var files []file
	if p := config.Path(); p != "" {
		if path, text, ok := readable(filepath.Dir(p), "AGENTS.md"); ok {
			files = append(files, file{path, text})
		}
	}
	var dirs []string
	root := repoRoot(cwd)
	for dir := cwd; ; dir = filepath.Dir(dir) {
		dirs = append([]string{dir}, dirs...)
		if dir == root || filepath.Dir(dir) == dir {
			break
		}
	}
	for _, dir := range dirs {
		if path, text, ok := readable(dir, "AGENTS.md", "CLAUDE.md"); ok {
			files = append(files, file{path, text})
		}
	}
	// Empty files say nothing.
	kept := files[:0]
	for _, f := range files {
		if strings.TrimSpace(f.text) != "" {
			kept = append(kept, f)
		}
	}
	files = kept
	if len(files) == 0 {
		return "", nil
	}

	// The nearest file alone may be over the cap: cut it rather than lose it.
	sizes := make([]int, len(files))
	for i := range files {
		sizes[i] = len(files[i].text)
		files[i].text = strings.TrimSpace(files[i].text)
	}
	if last := &files[len(files)-1]; len(last.text) > maxInstructionBytes {
		const note = "\n\n[Truncated: over the size limit.]"
		cut := maxInstructionBytes - len(note)
		for cut > 0 && !utf8.RuneStart(last.text[cut]) {
			cut--
		}
		last.text = last.text[:cut] + note
	}

	// Keep files from the nearest outward while they fit.
	first, total := len(files), 0
	for first > 0 && total+len(files[first-1].text) <= maxInstructionBytes {
		first--
		total += len(files[first].text)
	}
	var b strings.Builder
	var list []InstructionFile
	var dropped []string
	for i, f := range files {
		omitted := i < first
		list = append(list, InstructionFile{Path: f.path, Bytes: sizes[i], Omitted: omitted})
		if omitted {
			dropped = append(dropped, f.path)
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "Instructions from %s:\n\n%s", f.path, f.text)
	}
	if len(dropped) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "Instruction files not included, over the %d kB limit: %s", maxInstructionBytes/1000, strings.Join(dropped, ", "))
	}
	return b.String(), list
}
