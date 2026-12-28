package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// maxTypedPending is how many typed commands wait for the model's next turn;
// with more, the oldest are dropped (each one's output is capped as a model
// command's is).
const maxTypedPending = 10

// typedRan is a command the person ran themselves, waiting to be shown to the
// model.
type typedRan struct {
	command, output string
	exit            int
}

// TypedResult is how a command the person typed ended.
type TypedResult struct {
	Output  string
	Exit    int
	Seconds float64
}

// RunTyped runs a command the person typed (the terminal's "!" line), with no
// model call. It goes through the path of the model's commands, so the sandbox,
// the environment, the output cap and the backgrounding rules are the same;
// only the confirm gate is skipped, since the person wrote the command. The
// caller makes sure no prompt is running. The model reads the command and its
// output with the next prompt (see typedNote). ev's ToolStart, ToolOutput and
// ToolEnd report it as they do a model command.
func (s *Session) RunTyped(ctx context.Context, command string, ev Events) TypedResult {
	id := fmt.Sprintf("typed-%d", time.Now().UnixNano())
	timeoutS := s.cfg.DefaultTimeoutS
	if ev.ToolStart != nil {
		ev.ToolStart(id, command, timeoutS)
	}
	var progress func(string)
	if ev.ToolOutput != nil {
		progress = func(out string) { ev.ToolOutput(id, out) }
	}
	log := filepath.Join(s.Dir, "out", id+".log")
	fg := newFgCmd()
	s.addFg(fg)
	// The clock starts here: there is no gate, so no wait is in it.
	t0 := time.Now()
	bx, boxErr := s.sandboxBox()
	var out string
	var exit int
	var run bashRun
	if boxErr != nil {
		out, exit = "[harness] the sandbox could not be set up safely: "+boxErr.Error(), -1
	} else {
		out, exit, run = runBash(ctx, command, s.Meta.Cwd, agentDir(), bx, timeoutS, s.env(), log, progress, fg, s.adoptJob)
		bx.close()
	}
	took := time.Since(t0)
	s.delFg(fg)
	s.commandEvent(command, took, exit, run, "person")
	if ev.ToolEnd != nil {
		ev.ToolEnd(id, out, exit, took)
	}
	s.typedMu.Lock()
	s.typed = append(s.typed, typedRan{command, out, exit})
	if n := len(s.typed) - maxTypedPending; n > 0 {
		s.typed = s.typed[n:]
	}
	s.typedMu.Unlock()
	return TypedResult{Output: out, Exit: exit, Seconds: took.Seconds()}
}

// typedNote is the commands the person ran since the model's last turn, for
// the next prompt, or "".
func (s *Session) typedNote() string {
	s.typedMu.Lock()
	ran := s.typed
	s.typed = nil
	s.typedMu.Unlock()
	if len(ran) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[harness] The user ran these commands themselves in their terminal (you did not):\n")
	for _, r := range ran {
		fmt.Fprintf(&b, "$ %s\n%s\n", r.command, strings.TrimRight(r.output, "\n"))
	}
	return b.String()
}
