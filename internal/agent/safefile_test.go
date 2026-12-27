package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// A command in the box can write to the session directory, so it can plant a
// link where the agent, which writes outside the box, is about to write. Each
// test plants one for one kind of file and checks that the file it points at
// is not changed.

const outsideText = "outside: not for the agent to change"

// outsideFile is a file outside the session directory a link can point to.
func outsideFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(p, []byte(outsideText), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func unchanged(t *testing.T, p string) {
	t.Helper()
	if b, err := os.ReadFile(p); err != nil || string(b) != outsideText {
		t.Errorf("%s was changed: %q, %v", p, b, err)
	}
}

func plant(t *testing.T, s *Session, rel, target string) string {
	t.Helper()
	p := filepath.Join(s.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func isRegular(t *testing.T, p string) {
	t.Helper()
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("%s should be a regular file now: %v, %v", p, fi, err)
	}
}

func TestCommandLogIsNotWrittenThroughALink(t *testing.T) {
	out := outsideFile(t)
	s := newSession(t, fakellm.New(t))
	log := plant(t, s, filepath.Join("out", "0001-0.log"), out)
	text, exit, _ := runBash(context.Background(), "echo from-command", s.Meta.Cwd, "", nil, 10, os.Environ(), log, nil, nil, nil)
	unchanged(t, out)
	if exit != 0 || !strings.Contains(text, "from-command") {
		t.Errorf("exit %d, %q", exit, text)
	}
	isRegular(t, log)
}

func TestCommandLogDirectoryThatIsALinkIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := newSession(t, fakellm.New(t))
	plant(t, s, "out", dir)
	log := filepath.Join(s.Dir, "out", "0001-0.log")
	text, exit, _ := runBash(context.Background(), "echo hi", s.Meta.Cwd, "", nil, 10, os.Environ(), log, nil, nil, nil)
	if exit != -1 || !strings.Contains(text, "could not create the output file") {
		t.Errorf("exit %d, %q", exit, text)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the link's target changed: %v", entries)
	}
}

func TestCommandLogOnADirectoryIsAnError(t *testing.T) {
	s := newSession(t, fakellm.New(t))
	log := filepath.Join(s.Dir, "out", "0001-0.log")
	if err := os.MkdirAll(log, 0o700); err != nil {
		t.Fatal(err)
	}
	text, exit, _ := runBash(context.Background(), "echo hi", s.Meta.Cwd, "", nil, 10, os.Environ(), log, nil, nil, nil)
	if exit != -1 || !strings.Contains(text, "could not create the output file") {
		t.Errorf("exit %d, %q", exit, text)
	}
}

func TestJobLogIsNotWrittenThroughALink(t *testing.T) {
	out := outsideFile(t)
	s := jobSession(t, fakellm.NewDecisions(t, nil))
	log := plant(t, s, filepath.Join("jobs", "1.log"), out)
	j, err := s.startJob("web", "echo from-job", "", "")
	if err != nil {
		t.Fatal(err)
	}
	<-j.done
	<-j.drained
	unchanged(t, out)
	isRegular(t, log)
}

func TestMetaAndTranscriptAreNotWrittenThroughALink(t *testing.T) {
	out := outsideFile(t)
	s := newSession(t, fakellm.New(t))
	if err := os.Remove(filepath.Join(s.Dir, "meta.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.Dir, "transcript.json")); err != nil {
		t.Fatal(err)
	}
	meta := plant(t, s, "meta.json", out)
	transcript := plant(t, s, "transcript.json", out)
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	unchanged(t, out)
	isRegular(t, meta)
	isRegular(t, transcript)
	var m Meta
	if b, err := os.ReadFile(meta); err != nil || json.Unmarshal(b, &m) != nil {
		t.Errorf("meta.json: %v", err)
	}
}

func TestRefusedSaveIsAnErrorInTheSession(t *testing.T) {
	s := newSession(t, fakellm.New(t))
	meta := filepath.Join(s.Dir, "meta.json")
	if err := os.Remove(meta); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(meta, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.save(); err == nil {
		t.Fatal("save into a directory succeeded")
	}
	var found bool
	for _, e := range readEvents(t, s) {
		found = found || e.Type == "write_error"
	}
	if !found {
		t.Errorf("no write_error event: %s", types(readEvents(t, s)))
	}
}

func TestEventLogIsNotWrittenThroughALink(t *testing.T) {
	out := outsideFile(t)
	s := newSession(t, fakellm.New(t))
	if err := os.Remove(filepath.Join(s.Dir, EventsFile)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	plant(t, s, EventsFile, out)
	if err := appendLine(filepath.Join(s.Dir, EventsFile), "x\n"); err == nil {
		t.Error("append through a link did not fail")
	}
	s.event("note", nil)
	unchanged(t, out)
}

func TestEventLogIsNotWrittenThroughAHardLink(t *testing.T) {
	out := outsideFile(t)
	s := newSession(t, fakellm.New(t))
	p := filepath.Join(s.Dir, EventsFile)
	_ = os.Remove(p)
	if err := os.Link(out, p); err != nil {
		t.Fatal(err)
	}
	if err := appendLine(p, "x\n"); err == nil {
		t.Error("append to a hard link did not fail")
	}
	unchanged(t, out)
}

func TestLedgerIsNotWrittenThroughALink(t *testing.T) {
	out := outsideFile(t)
	s := newSession(t, fakellm.New(t))
	_ = os.Remove(filepath.Join(s.Dir, "ledger.jsonl"))
	plant(t, s, "ledger.jsonl", out)
	charge(s.Dir, "ask", "m", llm.Usage{}, 0, nil, nil)
	unchanged(t, out)
}

func TestEditBackupIsNotWrittenThroughALink(t *testing.T) {
	out := outsideFile(t)
	s := newSession(t, fakellm.New(t))
	rel := filepath.Join("edits", "0000.json")
	p := plant(t, s, rel, out)
	if got := s.saveBeforeEdit(nil); got != rel {
		t.Errorf("saved to %q", got)
	}
	unchanged(t, out)
	isRegular(t, p)
}

func TestWriteFileInRefusesADirectoryAndKeepsTheRestOfTheNameSpace(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileIn(dir, "d", []byte("x")); err == nil {
		t.Error("replaced a directory")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}

func TestHolderIsNotWrittenThroughALink(t *testing.T) {
	out := outsideFile(t)
	s := newSession(t, fakellm.New(t))
	plant(t, s, HolderFile+".tmp", out)
	plant(t, s, HolderFile, out)
	if err := WriteHolder(s.Dir, Holder{PID: 1, Socket: "x"}); err != nil {
		t.Fatal(err)
	}
	unchanged(t, out)
	isRegular(t, filepath.Join(s.Dir, HolderFile))
}

// A link to another directory inside the session directory stays within what
// os.Root allows, so only the check in subRoot refuses it.
func TestDirectoryThatIsALinkInsideTheSessionIsRefused(t *testing.T) {
	for _, name := range []string{"out", "jobs", "edits"} {
		t.Run(name, func(t *testing.T) {
			s := jobSession(t, fakellm.NewDecisions(t, nil))
			target := filepath.Join(s.Dir, "other")
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(s.Dir, name)); err != nil {
				t.Fatal(err)
			}
			plant(t, s, name, "other")
			var err error
			switch name {
			case "out":
				log := filepath.Join(s.Dir, "out", "0001-0.log")
				text, exit, _ := runBash(context.Background(), "echo hi", s.Meta.Cwd, "", nil, 10, os.Environ(), log, nil, nil, nil)
				if exit != -1 || !strings.Contains(text, "could not create the output file") {
					t.Errorf("exit %d, %q", exit, text)
				}
			case "jobs":
				_, err = s.startJob("web", "echo hi", "", "")
				if err == nil {
					t.Error("the job started")
				}
			case "edits":
				if got := s.saveBeforeEdit(nil); got != "" {
					t.Errorf("saved to %q", got)
				}
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Errorf("the link's target changed: %v", entries)
			}
		})
	}
}
