package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// defaultSep is the line between the old text and the new on edit's stdin.
const defaultSep = "======="

// Exit codes of edit besides 0 and 1 (a usage or file error).
const (
	editNoMatch   = 2
	editManyMatch = 3
)

// cmdEdit replaces an exact text in a file. Stdin holds the old text, a line
// holding only the separator, then the new text. The newline that ends the
// line before the separator belongs to the old text, and everything after
// the separator line is the new text as given. It returns the exit code.
func cmdEdit(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "studio-agent edit: "+format+"\n", a...)
		return code
	}
	fs := flag.NewFlagSet("edit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	all := fs.Bool("all", false, "replace every occurrence (at least one) instead of exactly one")
	sep := fs.String("sep", defaultSep, "the line between the old text and the new")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: studio-agent edit <file> [-all] [-sep <marker>]  (stdin: old text, a separator line, new text)")
		fs.PrintDefaults()
	}
	// Flags may come before or after the file.
	var files []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return 1
		}
		if fs.NArg() == 0 {
			break
		}
		files = append(files, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(files) != 1 {
		fs.Usage()
		return 1
	}
	if *sep == "" || strings.Contains(*sep, "\n") {
		return fail(1, "-sep must be one non-empty line")
	}

	in, err := io.ReadAll(stdin)
	if err != nil {
		return fail(1, "reading stdin: %v", err)
	}
	oldText, newText, err := splitEdit(in, *sep)
	if err != nil {
		return fail(1, "%v", err)
	}

	path, err := filepath.EvalSymlinks(files[0])
	if err != nil {
		return fail(1, "%v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fail(1, "%v", err)
	}
	if !fi.Mode().IsRegular() {
		return fail(1, "%s is not a regular file", files[0])
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return fail(1, "%v", err)
	}

	var at []int // byte offsets of the matches, not overlapping
	for i := 0; ; {
		j := bytes.Index(content[i:], oldText)
		if j < 0 {
			break
		}
		at = append(at, i+j)
		i += j + len(oldText)
	}
	switch {
	case len(at) == 0:
		msg := fmt.Sprintf("the old text does not occur in %s; nothing changed", files[0])
		if n, line, ok := nearestLine(content, oldText); ok {
			msg += fmt.Sprintf("\nthe line most like the old text's first line is %d:\n%s", n, line)
		}
		return fail(editNoMatch, "%s", msg)
	case len(at) > 1 && !*all:
		lines := make([]string, len(at))
		for i, off := range at {
			lines[i] = fmt.Sprint(lineAt(content, off))
		}
		return fail(editManyMatch, "the old text occurs %d times in %s, at lines %s; nothing changed (give more of it to pick one, or pass -all)",
			len(at), files[0], strings.Join(lines, ", "))
	}

	out := bytes.ReplaceAll(content, oldText, newText)
	if err := writeInPlace(path, out, fi.Mode()); err != nil {
		return fail(1, "%v", err)
	}
	fmt.Fprintf(stdout, "%s: line %d, %d lines removed, %d added", files[0], lineAt(content, at[0]),
		len(at)*countLines(oldText), len(at)*countLines(newText))
	if len(at) > 1 {
		fmt.Fprintf(stdout, " (%d replacements)", len(at))
	}
	fmt.Fprintln(stdout)
	return 0
}

// splitEdit splits edit's stdin at the separator line, which must occur once.
func splitEdit(in []byte, sep string) (oldText, newText []byte, err error) {
	pos, start := -1, 0
	for start <= len(in) {
		end := bytes.IndexByte(in[start:], '\n')
		next := len(in) + 1
		if end >= 0 {
			end += start
			next = end + 1
		} else {
			end = len(in)
		}
		if string(in[start:end]) == sep {
			if pos >= 0 {
				return nil, nil, fmt.Errorf("the separator line %q occurs more than once on stdin; pass -sep <marker> to use another", sep)
			}
			pos = start
		}
		start = next
	}
	if pos < 0 {
		return nil, nil, fmt.Errorf("stdin has no separator line %q between the old text and the new", sep)
	}
	oldText = in[:pos]
	if rest := pos + len(sep) + 1; rest < len(in) {
		newText = in[rest:]
	}
	if len(oldText) == 0 {
		return nil, nil, errors.New("the old text, before the separator line, is empty")
	}
	return oldText, newText, nil
}

// lineAt is the 1-based line number of byte offset off.
func lineAt(content []byte, off int) int {
	return bytes.Count(content[:off], []byte("\n")) + 1
}

// countLines counts the lines of s, a last line without a newline included.
func countLines(s []byte) int {
	n := bytes.Count(s, []byte("\n"))
	if len(s) > 0 && s[len(s)-1] != '\n' {
		n++
	}
	return n
}

// nearestLine finds the file's line most like the old text's first line that
// is not blank, by edit distance. ok is false when the file or the old text
// has no line to compare.
func nearestLine(content, oldText []byte) (n int, line string, ok bool) {
	var first string
	for _, l := range strings.Split(string(oldText), "\n") {
		if strings.TrimSpace(l) != "" {
			first = l
			break
		}
	}
	if first == "" {
		return 0, "", false
	}
	best := -1
	for i, l := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if d := distance(first, l); best < 0 || d < best {
			best, n, line = d, i+1, l
		}
	}
	return n, line, best >= 0
}

// distance is the Levenshtein distance between a and b in bytes. Long lines
// are cut to keep a large file quick.
func distance(a, b string) int {
	const most = 400
	if len(a) > most {
		a = a[:most]
	}
	if len(b) > most {
		b = b[:most]
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// writeInPlace replaces path's content through a temporary file in the same
// directory and a rename, keeping the file's mode.
func writeInPlace(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".edit-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // a no-op once renamed
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
