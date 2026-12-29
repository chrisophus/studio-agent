package agent

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

const (
	// maxFiles bounds the files Files lists, and maxFilesBytes their size as
	// JSON: a client reads a reply of 10 MB at most.
	maxFiles      = 50_000
	maxFilesBytes = 4 << 20
)

// Files lists the files of the session's directory, relative to it: git's,
// tracked or not ignored. It is an error when git cannot say, as in a directory
// that is not in a repository.
func (s *Session) Files(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd, err := s.GitCommand(ctx, s.Meta.Cwd, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate")
	if err != nil {
		return nil, err
	}
	out, err := runUndoGit(ctx, cmd, nil, "ls-files")
	if err != nil {
		return nil, err
	}
	return cutFiles(string(out)), nil
}

// cutFiles splits git's NUL-separated paths, up to the bounds.
func cutFiles(out string) []string {
	files, size := []string{}, 0
	for p := range strings.SplitSeq(out, "\x00") {
		if p == "" {
			continue
		}
		q, _ := json.Marshal(p)
		if size += len(q) + 1; len(files) == maxFiles || size > maxFilesBytes {
			break
		}
		files = append(files, p)
	}
	return files
}
