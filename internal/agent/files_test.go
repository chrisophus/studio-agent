package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestFilesOfASubdirectoryLeaveOutTheIgnored(t *testing.T) {
	s, _, dir := undoSession(t)
	putIn(t, dir, "dir/new.txt", "n\n")
	putIn(t, dir, "dir/ignored", "i\n")
	s.Meta.Cwd = filepath.Join(dir, "dir")
	got, err := s.Files(context.Background())
	slices.Sort(got)
	if err != nil || strings.Join(got, ",") != "b.txt,new.txt" {
		t.Errorf("files %q, %v", got, err)
	}
	s.Meta.Cwd = t.TempDir()
	if got, err := s.Files(context.Background()); err == nil {
		t.Errorf("files %q outside a repository", got)
	}
}

func TestFilesAreBounded(t *testing.T) {
	var many strings.Builder
	for i := range maxFiles + 5 {
		many.WriteString(strconv.Itoa(i) + "\x00")
	}
	if n := len(cutFiles(many.String())); n != maxFiles {
		t.Errorf("%d files", n)
	}
	// Control characters take six bytes each in JSON.
	data, _ := json.Marshal(cutFiles(strings.Repeat(strings.Repeat("\x01", 200)+"\x00", 40_000)))
	if len(data) > maxFilesBytes+2 || len(data) < maxFilesBytes/2 {
		t.Errorf("%d bytes", len(data))
	}
}
