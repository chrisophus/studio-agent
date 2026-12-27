package agent

import (
	"context"
	"fmt"
	"os/exec"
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
// (TestGitCallsUseTheHelper keeps it so), save the few listed there.
func (s *Session) GitCommand(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	argv := append([]string{"git", "-C", dir}, args...)
	if currentSandbox() == nil {
		return exec.CommandContext(ctx, argv[0], argv[1:]...), nil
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
	prefix := s.sandboxPrefix()
	if len(prefix) == 0 {
		return nil, fmt.Errorf("--sandbox: the box for git could not be built")
	}
	argv = append(prefix, argv...)
	return exec.CommandContext(ctx, argv[0], argv[1:]...), nil
}
