package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"
)

// "@" and part of a name completes a file of the session's directory. What
// goes into the message is the plain path: the agent reads the file itself.

// filesMethod asks the agent for the files; it runs git in the session's box.
const filesMethod = "_studio-agent/files"

const (
	// maxFiles bounds the files listed, maxFileMatches the ones offered.
	maxFiles       = 50_000
	maxFileMatches = 200
	// filesFresh is how long a list is used before it is made again.
	filesFresh = 10 * time.Second
)

// fileList is the files of the session's directory, listed when "@" is typed.
type fileList struct {
	dir     string
	at      time.Time
	loading bool
	paths   []string
	lower   []string // paths in lower case, to match
	// typed and found are the last match: the list is drawn often.
	typed string
	found []acp.AvailableCommand
}

type filesMsg struct {
	dir   string
	paths []string
}

// workDir is the directory the session works in.
func (m *model) workDir() string {
	if m.sessionCwd != "" {
		return m.sessionCwd
	}
	return m.opts.cwd
}

// fileTyped is what is typed after an "@" that starts the word the cursor is
// at the end of, at the end of the message.
func (m *model) fileTyped() (string, bool) {
	v := m.input.Value()
	i := strings.LastIndexAny(v, " \t\n") + 1
	if !strings.HasPrefix(v[i:], "@") {
		return "", false
	}
	lines := strings.Split(v, "\n")
	if m.input.Line() != len(lines)-1 || m.inputColumn() < len([]rune(lines[len(lines)-1])) {
		return "", false
	}
	return v[i+1:], true
}

// loadFiles lists the files when an "@" is being typed and the list is
// missing or old.
func (m *model) loadFiles() tea.Cmd {
	dir, sid := m.workDir(), m.sid
	if _, ok := m.fileTyped(); !ok || sid == "" || m.files.loading || (m.files.dir == dir && time.Since(m.files.at) < filesFresh) {
		return nil
	}
	m.files.loading = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var r struct {
			Files []string `json:"files"`
		}
		raw, err := m.conn.CallExtension(ctx, filesMethod, map[string]any{"sessionId": sid})
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err != nil {
			r.Files = walkFiles(dir)
		}
		return filesMsg{dir, r.Files}
	}
}

func (m *model) filesLoaded(msg filesMsg) {
	m.files = fileList{dir: msg.dir, at: time.Now(), paths: msg.paths}
	for _, p := range msg.paths {
		m.files.lower = append(m.files.lower, strings.ToLower(p))
	}
	m.layout()
}

// walkFiles is the files under dir but the hidden ones, for when the agent has
// no list: dir is not in a repository, or the agent does not know the method.
// It runs no git: with --sandbox, commands can write the repository's
// configuration, and a program it names would run outside the box.
func walkFiles(dir string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var paths []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case ctx.Err() != nil || len(paths) >= maxFiles:
			return filepath.SkipAll
		case err != nil || p == dir:
			return nil
		case strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return filepath.SkipDir
			}
		case !d.IsDir():
			if rel, err := filepath.Rel(dir, p); err == nil {
				paths = append(paths, rel)
			}
		}
		return nil
	})
	return paths
}

// fileCompletions are the files that match typed: by the start of the file's
// name first, then anywhere in the name, then anywhere in the path; shorter
// paths first.
func (m *model) fileCompletions(typed string) []acp.AvailableCommand {
	f := &m.files
	if f.dir != m.workDir() {
		return nil
	}
	if f.found != nil && f.typed == typed {
		return f.found
	}
	want := strings.ToLower(typed)
	var ranked [3][]string
	for i, p := range f.lower {
		name := p[strings.LastIndex(p, "/")+1:]
		switch {
		case strings.HasPrefix(name, want):
			ranked[0] = append(ranked[0], f.paths[i])
		case strings.Contains(name, want):
			ranked[1] = append(ranked[1], f.paths[i])
		case strings.Contains(p, want):
			ranked[2] = append(ranked[2], f.paths[i])
		}
	}
	f.typed, f.found = typed, []acp.AvailableCommand{}
	for _, ps := range ranked {
		sort.SliceStable(ps, func(i, j int) bool { return len(ps[i]) < len(ps[j]) })
		for _, p := range ps {
			if len(f.found) < maxFileMatches {
				f.found = append(f.found, acp.AvailableCommand{Name: p})
			}
		}
	}
	return f.found
}

// complete puts the chosen completion in the input: a file's path in place of
// the "@" word, or a command.
func (m *model) complete(name string) {
	typed, file := m.fileTyped()
	if !file {
		m.input.SetValue("/" + name)
		return
	}
	if strings.ContainsAny(name, " \t") {
		name = `"` + name + `"`
	}
	m.input.SetValue(strings.TrimSuffix(m.input.Value(), "@"+typed) + name + " ")
}
