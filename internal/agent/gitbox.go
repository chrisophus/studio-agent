package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// GitCommand is the one way the agent runs git for itself (a diff, a check's
// evidence, a fact for the confirm gate) in a repository the model's commands
// can write. With --sandbox the command runs in the session's box, so a
// program the repository's git configuration names runs there too; when the
// box cannot be built it is an error, never a run outside it. Without
// --sandbox it is plain git. dir is the directory git works in (-C dir). The
// caller sets the environment, the pipes and runs it. A nil session is only
// allowed without --sandbox.
//
// A directory the box does not hold (a repository above the working
// directory) is not there for git in the box: that call fails.
//
// Every git call of the agent and acpserver packages goes through here
// (TestGitCallsUseTheHelper keeps it so), save the few listed there. undo.go is
// one: its calls use a git directory of the agent's own and never read the
// repository's configuration; what it asks the repository goes through here.
func (s *Session) GitCommand(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	return s.boxCommand(ctx, append([]string{"git", "-C", dir}, args...))
}

// boxCommand is argv in the session's box with --sandbox, plain without it.
func (s *Session) boxCommand(ctx context.Context, argv []string) (*exec.Cmd, error) {
	if currentSandbox() == nil {
		return s.gitCmd(ctx, argv), nil
	}
	if s == nil {
		return nil, fmt.Errorf("--sandbox: no session to box git in")
	}
	if err := bwrapProbe(); err != nil {
		return nil, err
	}
	if err := checkSandboxCwd(s.Meta.Cwd); err != nil {
		return nil, err
	}
	bx, err := s.sandboxBox()
	if err != nil {
		return nil, err
	}
	if bx == nil {
		return nil, fmt.Errorf("--sandbox: the box for git could not be built")
	}
	cmd := s.gitCmd(ctx, append(bx.prefix(), argv...))
	// The opened fds stay alive through cmd.ExtraFiles until the command is
	// collected, then their finalizers close them.
	bx.attach(cmd)
	return cmd, nil
}

// gitEnv is the environment of the agent's own git: the agent's, without the
// model keys and the helper variables Session.env() also keeps from commands.
func (s *Session) gitEnv() []string {
	drop := map[string]bool{SocketEnv: true, SessionEnv: true, PreviousEnv: true, UnavailableEnv: true}
	if s != nil && s.cfg != nil {
		for _, k := range s.cfg.KeyEnvs() {
			drop[k] = true
		}
	}
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !drop[name] {
			env = append(env, kv)
		}
	}
	return env
}

func (s *Session) gitCmd(ctx context.Context, argv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = s.gitEnv()
	return cmd
}
