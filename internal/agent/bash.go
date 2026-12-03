package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// outputCap is how much of a command's output goes into the conversation. The
// whole output stays in a file the model can read.
const outputCap = 60_000

// MaxTimeoutS is the longest a single command may run.
const MaxTimeoutS = 86_400

// bashRun is what the event log records about a command beyond its exit code.
type bashRun struct {
	// OutputBytes is the size of the whole output; Cut says the model read
	// only its two ends.
	OutputBytes int64
	Cut         bool
	TimedOut    bool
	Cancelled   bool
}

// pathFirst is the script the login shell runs once its profile has: it puts
// $1, the agent's directory, first on PATH again, since the profile may have
// put the host's own directories in front, then runs $2, the model's command,
// unchanged. The shift leaves the command no positional parameters, and $0
// stays "bash", as with bash -lc command.
const pathFirst = `PATH=$1${PATH:+:$PATH}; eval "shift 2; $2"`

// bashArgs are the arguments of bash for command: bash -lc command, with
// first put on PATH before everything else after the profile has run.
func bashArgs(command, first string) []string {
	if first == "" {
		return []string{"-lc", command}
	}
	return []string{"-lc", pathFirst, "bash", first, command}
}

// runBash runs command with bash -lc in cwd, with first (when not empty) first
// on PATH after the login profile, and returns what the model reads: combined
// stdout and stderr, then the exit code.
func runBash(ctx context.Context, command, cwd, first string, timeoutS int, env []string, logPath string) (text string, exit int, run bashRun) {
	if timeoutS < 1 {
		timeoutS = 1
	}
	if timeoutS > MaxTimeoutS {
		timeoutS = MaxTimeoutS
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return "[harness] could not create the output directory: " + err.Error(), -1, run
	}
	log, err := os.Create(logPath)
	if err != nil {
		return "[harness] could not create the output file: " + err.Error(), -1, run
	}
	defer log.Close()

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "bash", bashArgs(command, first)...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.Stdin = nil
	// Its own process group, so a timeout or a stop also ends what it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()

	status := ""
	switch {
	case ctx.Err() != nil:
		status, exit = "[stopped: the turn was cancelled; the command was killed]", -1
		run.Cancelled = true
	case runCtx.Err() == context.DeadlineExceeded:
		status, exit = fmt.Sprintf("[timed out after %ds; the command was killed. Set timeout_s for longer work.]", timeoutS), -1
		run.TimedOut = true
	case runErr != nil:
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exit = ee.ExitCode()
			status = fmt.Sprintf("[exit code: %d]", exit)
		} else {
			status, exit = "[harness] could not run the command: "+runErr.Error(), -1
		}
	default:
		status = "[exit code: 0]"
	}

	out, size := readCapped(logPath)
	run.OutputBytes = size
	if size > int64(len(out)) {
		run.Cut = true
		half := outputCap / 2
		out = fmt.Sprintf("%s\n\n[… %d bytes left out; the whole output is in %s …]\n\n%s",
			out[:half], size-int64(outputCap), logPath, out[len(out)-half:])
	}
	if out != "" && out[len(out)-1] != '\n' {
		out += "\n"
	}
	return out + status, exit, run
}

// readCapped returns the file's text, or its first and last halves joined
// when it is larger than outputCap, and the file's full size.
func readCapped(path string) (string, int64) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", 0
	}
	size := st.Size()
	if size <= outputCap {
		b := make([]byte, size)
		n, _ := f.ReadAt(b, 0)
		return string(b[:n]), size
	}
	half := int64(outputCap / 2)
	b := make([]byte, outputCap)
	_, _ = f.ReadAt(b[:half], 0)
	_, _ = f.ReadAt(b[half:], size-half)
	return string(b), size
}
