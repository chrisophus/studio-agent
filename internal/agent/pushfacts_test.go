package agent

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// pushRepo is a repository on branch feature whose remote has the given
// branches. With head set, the remote's HEAD is known to be that branch.
func pushRepo(t *testing.T, remote, head string, branches ...string) string {
	t.Helper()
	root := t.TempDir()
	bare, dir := filepath.Join(root, "remote.git"), filepath.Join(root, "work")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q", "--bare", bare)
	git("init", "-q", dir)
	git("-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "one")
	git("-C", dir, "remote", "add", remote, bare)
	for _, b := range branches {
		git("-C", dir, "push", "-q", remote, "HEAD:refs/heads/"+b)
	}
	git("-C", dir, "fetch", "-q", remote)
	if head != "" {
		git("-C", dir, "remote", "set-head", remote, head)
	} else {
		// A newer git sets it by itself on a fetch.
		_ = exec.Command("git", "-C", dir, "remote", "set-head", remote, "--delete").Run()
	}
	git("-C", dir, "checkout", "-q", "-B", "feature")
	return dir
}

// The facts about a force push come from the repository itself: nothing is
// stubbed here, as nothing is when the gate asks (see confirm_ask.go).
func TestForcePushFactsReadTheRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	for _, tc := range []struct {
		name, remote, head string
		branches           []string
		command, want      string
	}{
		{"the remote's HEAD", "origin", "trunk", []string{"main", "trunk"}, "git push --force origin trunk", "trunk is the default branch"},
		{"main beside another HEAD", "origin", "trunk", []string{"main", "trunk"}, "git push --force origin main", "main is not the default branch (trunk)"},
		{"only main", "origin", "", []string{"main"}, "git push -f origin main", "main is the default branch"},
		{"only master", "origin", "", []string{"master"}, "git push -f origin master", "master is the default branch"},
		{"a named remote", "fork", "dev", []string{"dev", "main"}, "git push --force fork dev", "dev is the default branch"},
		{"no refspec", "origin", "", []string{"main"}, "git push --force", "feature is not the default branch (main)"},
		{"HEAD", "origin", "", []string{"main"}, "git push --force origin HEAD", "feature is not the default branch (main)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, fakellm.New(t))
			dir := pushRepo(t, tc.remote, tc.head, tc.branches...)
			got := strings.Join(commandFacts(tc.command, factsEnv{cwd: dir, sessionDir: s.Dir, session: s}), "\n")
			if !strings.Contains(got, tc.want) {
				t.Errorf("%s: facts = %q, want %q", tc.command, got, tc.want)
			}
		})
	}
}

// A message left queued by a cancelled prompt and then taken back stays gone
// when the session is loaded again, and nothing else in meta.json changes.
func TestUnsteerWhileIdleStaysGone(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"sleep 5"}})
	s := newSession(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := s.Prompt(ctx, "go", nil, Events{
		ToolStart: func(string, string, int) {
			s.SteerID("a-1", "take this back", nil)
			s.SteerID("a-2", "keep this", nil)
			cancel()
		},
	}); err != nil {
		t.Fatal(err)
	}
	before, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if n := before.steerPending(); n != 2 {
		t.Fatalf("%d messages were saved, want 2", n)
	}
	if !s.Unsteer("a-1") {
		t.Fatal("the message could not be taken back")
	}
	after, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if n := after.steerPending(); n != 1 || after.steers[0].text != "keep this" {
		t.Errorf("queued after a reload: %+v", after.steers)
	}
	if after.Meta.Turn != before.Meta.Turn || after.Meta.Tier != before.Meta.Tier || after.Meta.System != before.Meta.System || after.Meta.Cwd != before.Meta.Cwd {
		t.Error("taking a message back changed more than the queue")
	}
}

// A server reads the tier and the effort while a turn moves the session: the
// race detector sees any write that is not under the lock.
func TestTierAndEffortCanBeReadDuringATurn(t *testing.T) {
	s := newSession(t, fakellm.New(t))
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if s.Tier() == "" || s.Effort() == "" {
					t.Error("no tier or effort")
					return
				}
			}
		}
	}()
	for _, e := range []string{"low", "high", EffortDefault} {
		if err := s.setTier("strong", Setup{NoHelpers: true}); err != nil {
			t.Error(err)
		}
		if err := s.SetEffort(e); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	<-done
}

// The gate walks shell a model wrote: no text may crash it.
func FuzzConfirmGate(f *testing.F) {
	for _, c := range []string{
		"rm -rf /tmp/x && mkdir y", "echo a > b; cat <<E | sh\nrm -rf /\nE", `bash -c 'eval "rm -r $HOME"'`, `sh -c "sh -c 'rm x'"`,
		"git push --force origin +main:main", "psql <<< 'drop table a'", "cd a && mv b c >& d", "$(", "a=(1 2); ${a[0]}", "\\", "",
	} {
		f.Add(c)
	}
	s := &Session{Dir: f.TempDir()}
	cwd := f.TempDir()
	env := factsEnv{cwd: cwd, sessionDir: s.Dir,
		defaultBranch: func(string, string) string { return "main" }, currentBranch: func(string) string { return "feature" }}
	f.Fuzz(func(_ *testing.T, command string) {
		s.flagBuiltin(command, cwd)
		commandFacts(command, env)
		commandMakes(command, cwd)
	})
}
