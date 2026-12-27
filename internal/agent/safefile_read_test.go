package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The reads of a session's files follow the rule of the writes: a link, or a
// hard link, in a file's place never brings the content of a file outside the
// session directory to the agent. Each test plants one for one kind of file.

const secretText = "secret: not for the model to read\n"

// secretFile is a file outside the session directory.
func secretFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(p, []byte(secretText), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// replaceWith puts rel in the session directory in the place of what is there:
// a symlink to target, or a hard link to it.
func replaceWith(t *testing.T, s *Session, kind, rel, target string) string {
	t.Helper()
	p := filepath.Join(s.Dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(p)
	var err error
	if kind == "hardlink" {
		err = os.Link(target, p)
	} else {
		err = os.Symlink(target, p)
	}
	if err != nil {
		t.Fatalf("cannot make a %s: %v", kind, err)
	}
	return p
}

var linkKinds = []string{"symlink", "hardlink"}

func TestSafeReadRefusesLinksAndNonFiles(t *testing.T) {
	secret := secretFile(t)
	for _, kind := range linkKinds {
		t.Run(kind, func(t *testing.T) {
			s := newSession(t, fakellm.New(t))
			replaceWith(t, s, kind, "x.txt", secret)
			if b, err := readFileIn(s.Dir, "x.txt"); err == nil || strings.Contains(string(b), "secret") {
				t.Errorf("read %q, %v", b, err)
			}
		})
	}
	t.Run("directory link", func(t *testing.T) {
		s := newSession(t, fakellm.New(t))
		dir := filepath.Dir(secret)
		if err := os.Symlink(dir, filepath.Join(s.Dir, "d")); err != nil {
			t.Fatal(err)
		}
		if b, err := readFileIn(s.Dir, "d/secret.txt"); err == nil {
			t.Errorf("read %q", b)
		}
	})
	t.Run("directory", func(t *testing.T) {
		s := newSession(t, fakellm.New(t))
		if err := os.Mkdir(filepath.Join(s.Dir, "d"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := readFileIn(s.Dir, "d"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("err %v", err)
		}
	})
	t.Run("plain file", func(t *testing.T) {
		s := newSession(t, fakellm.New(t))
		if err := os.WriteFile(filepath.Join(s.Dir, "x.txt"), []byte("hi"), 0o600); err != nil {
			t.Fatal(err)
		}
		if b, err := readFileIn(s.Dir, "x.txt"); err != nil || string(b) != "hi" {
			t.Errorf("%q, %v", b, err)
		}
	})
}

func TestSessionFilesAreNotReadThroughALink(t *testing.T) {
	secret := secretFile(t)
	for _, kind := range linkKinds {
		t.Run(kind, func(t *testing.T) {
			s := newSession(t, fakellm.New(t))
			put := func(rel string) { replaceWith(t, s, kind, rel, secret) }

			put("meta.json")
			if _, err := Load(s.cfg, s.Dir); err == nil {
				t.Error("Load read meta.json through a link")
			}
			if _, err := Peek(s.Dir); err == nil {
				t.Error("Peek read meta.json through a link")
			}

			put("transcript.json")
			if _, _, err := s.readEdit(nil); err == nil || strings.Contains(err.Error(), "secret:") && !strings.Contains(err.Error(), "restored") {
				t.Errorf("readEdit: %v", err)
			}
			if got := firstUserText(s.Dir); got != "" {
				t.Errorf("firstUserText: %q", got)
			}

			put("ledger.jsonl")
			if LedgerCost(s.Dir) != 0 || LedgerTiers(s.Dir) != nil || LedgerCostUnknown(s.Dir) || ledgerJoined(s.Dir) {
				t.Error("the ledger was read through a link")
			}

			put(EventsFile)
			if ev, err := ReadEvents(s.Dir); err == nil || len(ev) != 0 {
				t.Errorf("ReadEvents: %v, %v", ev, err)
			}
			if LastSubNumber(s.Dir) != 0 || len(SubNumbers(s.Dir)) != 0 {
				t.Error("the event log was read through a link")
			}

			put(watchFile)
			if w := s.readWatch(); len(w) != 0 {
				t.Errorf("watch: %v", w)
			}

			put(HolderFile)
			if _, ok := readHolder(s.Dir); ok {
				t.Error("the holder file was read through a link")
			}
		})
	}
}

func TestForkDoesNotCopyThroughALink(t *testing.T) {
	secret := secretFile(t)
	for _, kind := range linkKinds {
		for _, rel := range []string{"ledger.jsonl", EventsFile, watchFile, "out/0001-0.log", "edits/1.diff", "jobs/1.log"} {
			t.Run(kind+"/"+rel, func(t *testing.T) {
				s := newSession(t, fakellm.New(t))
				replaceWith(t, s, kind, rel, secret)
				// A link in a tree is left out and a hard link refuses the
				// fork; either way nothing of the secret is in a fork's directory.
				f, _ := forkOf(s.cfg, s, false)
				if f == nil {
					return
				}
				_ = filepath.WalkDir(f.Dir, func(p string, d os.DirEntry, _ error) error {
					if d != nil && d.Type().IsRegular() {
						if b, _ := os.ReadFile(p); strings.Contains(string(b), "secret:") {
							t.Errorf("%s holds the secret", p)
						}
					}
					return nil
				})
			})
		}
	}
}

func TestForkLeavesOutALinkedFileInATree(t *testing.T) {
	secret := secretFile(t)
	s := newSession(t, fakellm.New(t))
	if err := os.MkdirAll(filepath.Join(s.Dir, "out"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "out", "a.log"), []byte("fine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(s.Dir, "out", "b.log")); err != nil {
		t.Fatal(err)
	}
	f, err := forkOf(s.cfg, s, false)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(f.Dir, "out", "a.log")); err != nil || string(b) != "fine\n" {
		t.Errorf("a.log: %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(f.Dir, "out", "b.log")); err == nil {
		t.Error("the linked file was copied")
	}
}

func TestForkDoesNotCopyThroughALinkedDirectory(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x.log"), []byte(secretText), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newSession(t, fakellm.New(t))
	if err := os.Symlink(outside, filepath.Join(s.Dir, "out")); err != nil {
		t.Fatal(err)
	}
	f, err := forkOf(s.cfg, s, false)
	if err == nil || f != nil {
		if f != nil {
			if _, serr := os.Stat(filepath.Join(f.Dir, "out", "x.log")); serr == nil {
				t.Error("the linked directory was copied")
			}
		}
	}
}

func TestCommandLogReplacedByALinkShowsNoOutsideContent(t *testing.T) {
	secret := secretFile(t)
	for _, kind := range linkKinds {
		t.Run(kind, func(t *testing.T) {
			s := newSession(t, fakellm.New(t))
			log := filepath.Join(s.Dir, "out", "0001-0.log")
			target := secret
			cmd := "rm -f " + log + " && ln -s " + target + " " + log + " && echo from-command"
			if kind == "hardlink" {
				cmd = "rm -f " + log + " && ln " + target + " " + log + " && echo from-command"
			}
			text, _, _ := runBash(context.Background(), cmd, s.Meta.Cwd, "", nil, 10, os.Environ(), log, nil, nil, nil)
			if strings.Contains(text, "secret:") {
				t.Errorf("outside content in the output: %q", text)
			}
			if !strings.Contains(text, "from-command") {
				t.Errorf("output lost: %q", text)
			}
		})
	}
}

func TestJobDetailShowsARefusedLogAsAnError(t *testing.T) {
	secret := secretFile(t)
	for _, kind := range linkKinds {
		t.Run(kind, func(t *testing.T) {
			s := jobSession(t, fakellm.NewDecisions(t, nil))
			j, err := s.startJob("web", "echo hi", "", "")
			if err != nil {
				t.Fatal(err)
			}
			<-j.done
			<-j.drained
			replaceWith(t, s, kind, filepath.Join("jobs", "1.log"), secret)
			ds := s.JobDetails(true)
			if len(ds) != 1 {
				t.Fatalf("jobs: %v", ds)
			}
			if strings.Contains(ds[0].Output, "secret:") {
				t.Errorf("outside content in the output: %q", ds[0].Output)
			}
			if !strings.Contains(ds[0].Output, "could not read") {
				t.Errorf("a refused read is not shown as an error: %q", ds[0].Output)
			}
		})
	}
}

func TestJobDetailShowsTheOutputOfAJob(t *testing.T) {
	s := jobSession(t, fakellm.NewDecisions(t, nil))
	j, err := s.startJob("web", "echo hello-from-job", "", "")
	if err != nil {
		t.Fatal(err)
	}
	<-j.done
	<-j.drained
	ds := s.JobDetails(true)
	if len(ds) != 1 || !strings.Contains(ds[0].Output, "hello-from-job") {
		t.Errorf("%+v", ds)
	}
}

func TestDevToolsPortIsNotReadThroughALink(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "port.txt")
	if err := os.WriteFile(secret, []byte("12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(secret, filepath.Join(dir, "DevToolsActivePort")); err != nil {
		t.Fatal(err)
	}
	died := make(chan struct{})
	close(died)
	if p, err := waitDevToolsPort(context.Background(), dir, died); err == nil {
		t.Errorf("port %d read through a link", p)
	}
}
