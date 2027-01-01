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
	"unicode/utf8"
)

// outputCap is how much of a command's output goes into the conversation. The
// whole output stays in a file the model can read.
const outputCap = 60_000

// MaxTimeoutS is the longest a single command may run.
const MaxTimeoutS = 86_400

// bashRun is what the event log records about a command beyond its exit code.
// fgCmd is a foreground command that can be moved to the background.
type fgCmd struct {
	detach chan struct{}
	// keep, when set, is asked as the command reaches its timeout: true moves
	// it to the background, where a kill would throw away what it is waiting
	// for (see Session.foreground).
	keep func() bool
}

func newFgCmd() *fgCmd { return &fgCmd{detach: make(chan struct{}, 1)} }

// background asks the command to stop being waited for and become a job.
func (f *fgCmd) background() {
	select {
	case f.detach <- struct{}{}:
	default:
	}
}

// adoptFunc turns a running command into a job, returning what the model is
// told of it. timedOutS is the timeout the command reached, or 0 when the user
// moved it. An error (no free job slot) leaves the command a foreground one. On
// success the job owns log, the file the command writes to, and closes it when
// it has read it to the end.
type adoptFunc func(cmd *exec.Cmd, waitc <-chan error, command, logPath string, log *os.File, timedOutS int) (string, error)

type bashRun struct {
	// OutputBytes is the size of the whole output; Cut says the model read
	// only its two ends.
	OutputBytes int64
	Cut         bool
	TimedOut    bool
	// Backgrounded says the command was moved to a job and runs on: by the user
	// (ctrl-b), or at its timeout with a sub-agent at work in it.
	Backgrounded bool
	Cancelled    bool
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

// runBash runs command with bash -lc in cwd, behind prefix (bwrap and its
// arguments) when that is not empty, with first (when not empty) first
// on PATH after the login profile, and returns what the model reads: combined
// stdout and stderr, then the exit code.
//
// While it runs, progress (when not nil) is called with the output so far,
// capped as the final output is and without the status line, at most once per
// ProgressEvery and only when the output has grown. It is not called after
// runBash has returned.
func runBash(ctx context.Context, command, cwd, first string, b *box, timeoutS int, env []string, logPath string, progress func(string), fg *fgCmd, adopt adoptFunc) (text string, exit int, run bashRun) {
	if timeoutS < 1 {
		timeoutS = 1
	}
	if timeoutS > MaxTimeoutS {
		timeoutS = MaxTimeoutS
	}
	// A log lives one directory below the one the agent trusts (out/ in the session directory).
	log, err := createFile(filepath.Dir(filepath.Dir(logPath)), filepath.Join(filepath.Base(filepath.Dir(logPath)), filepath.Base(logPath)), 0o644)
	if err != nil {
		return "[harness] could not create the output file: " + err.Error(), -1, run
	}
	handedOver := false
	defer func() {
		if !handedOver {
			log.Close()
		}
	}()

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cancel()
	argv := append(b.prefix(), "bash")
	argv = append(argv, bashArgs(command, first)...)
	// Not CommandContext: its cancel would also end a command that is moved to
	// the background. The loop below does the killing, unless that happened.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.Stdout = log
	cmd.Stderr = log
	cmd.Stdin = nil
	// Its own process group, so a timeout or a stop also ends what it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	b.attach(cmd)
	stopProgress := watchOutput(log, logPath, progress)
	var runErr, notMoved error
	if runErr = cmd.Start(); runErr == nil {
		waitc := make(chan error, 1)
		go func() { waitc <- cmd.Wait() }()
		toJob := func(timedOutS int) (string, error) {
			// Read the output so far before the job gets the handle:
			// it closes the file once the command exits.
			out, size, rerr := readCapped(log)
			note, err := adopt(cmd, waitc, command, logPath, log, timedOutS)
			if err != nil {
				return "", err
			}
			handedOver = true
			stopProgress()
			run.Backgrounded = true
			run.OutputBytes = size
			if rerr != nil {
				out = readFailed(rerr)
			}
			out, run.Cut = capOutput(out, size, logPath)
			if out != "" && out[len(out)-1] != '\n' {
				out += "\n"
			}
			return out + note, nil
		}
		var detachC <-chan struct{}
		if fg != nil && adopt != nil {
			detachC = fg.detach
		}
		stopC := runCtx.Done()
		for waiting := true; waiting; {
			select {
			case runErr = <-waitc:
				waiting = false
			case <-detachC:
				if runCtx.Err() != nil {
					continue // stopC decides
				}
				if out, err := toJob(0); err == nil {
					return out, 0, run
				}
				// No job slot: keep waiting.
			case <-stopC:
				stopC = nil
				if ctx.Err() == nil && detachC != nil && fg.keep != nil && fg.keep() {
					out, err := toJob(timeoutS)
					if err == nil {
						return out, 0, run
					}
					notMoved = err
				}
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		}
	}
	stopProgress()

	status := ""
	switch {
	case ctx.Err() != nil:
		status, exit = "[stopped: the turn was cancelled; the command was killed]", -1
		run.Cancelled = true
	case runCtx.Err() == context.DeadlineExceeded:
		killed := "the command was killed"
		if notMoved != nil {
			killed += " with the sub-agent at work in it, which could not go on in the background: " + notMoved.Error()
		}
		status, exit = fmt.Sprintf("[timed out after %ds; %s. Set timeout_s for longer work.]", timeoutS, killed), -1
		run.TimedOut = true
	case runErr != nil:
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exit = ee.ExitCode()
			status = fmt.Sprintf("[exit code: %d]", exit)
		} else {
			// A missing directory fails the start with an error that names bash.
			if err := CheckCwd(cwd); err != nil {
				runErr = err
			}
			status, exit = "[harness] could not run the command: "+runErr.Error(), -1
		}
	default:
		status = "[exit code: 0]"
	}

	out, size, rerr := readCapped(log)
	run.OutputBytes = size
	if rerr != nil {
		out = readFailed(rerr)
	}
	out, run.Cut = capOutput(out, size, logPath)
	if out != "" && out[len(out)-1] != '\n' {
		out += "\n"
	}
	return out + status, exit, run
}

// capOutput is what the model reads of an output of size bytes whose first
// and last halves (or all of it, when it fits) are in out: the output itself,
// or the two ends around a note saying where the whole is.
func capOutput(out string, size int64, logPath string) (string, bool) {
	if size <= int64(len(out)) {
		return out, false
	}
	half := outputCap / 2
	return fmt.Sprintf("%s\n\n[… %d bytes left out; the whole output is in %s …]\n\n%s",
		out[:half], size-int64(outputCap), sessionRef(logPath), out[len(out)-half:]), true
}

// sessionRef names a file one directory below a session's own (out/, jobs/)
// through the environment, as the system prompt names the transcript. A path
// written out would have to be rewritten in every fork, which costs the fork
// its prompt cache and the reasoning after that message.
func sessionRef(path string) string {
	return "$" + SessionEnv + "/" + filepath.Base(filepath.Dir(path)) + "/" + filepath.Base(path)
}

// ProgressEvery is how often a running command's output so far is reported
// (a variable so that tests can shorten it).
var ProgressEvery = time.Second

// watchOutput reports the log file's text so far to progress every
// ProgressEvery while it keeps growing. The returned function stops it and
// waits until no report is in flight.
func watchOutput(log *os.File, logPath string, progress func(string)) (stop func()) {
	if progress == nil {
		return func() {}
	}
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		t := time.NewTicker(ProgressEvery)
		defer t.Stop()
		var last int64
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			out, size, err := readCapped(log)
			if err != nil {
				if last >= 0 {
					last = -1
					progress(readFailed(err))
				}
				continue
			}
			if size == last {
				continue
			}
			last = size
			out, _ = capOutput(out, size, logPath)
			// A write may have ended inside a character.
			progress(trimPartialRune(out))
		}
	}()
	return func() { close(done); <-finished }
}

// trimPartialRune drops a character cut off at the end of s, and nothing else:
// invalid bytes elsewhere stay.
func trimPartialRune(s string) string {
	for i := 1; i < utf8.UTFMax && i <= len(s); i++ {
		b := s[len(s)-i]
		if !utf8.RuneStart(b) {
			continue
		}
		if !utf8.FullRuneInString(s[len(s)-i:]) {
			return s[:len(s)-i]
		}
		break
	}
	return s
}

// readCapped reads from f, the log the agent made and still has open (not the
// path again, which a command could have replaced with a link). It returns the file's text, or its first and last halves joined
// when it is larger than outputCap, and the file's full size.
func readCapped(f *os.File) (string, int64, error) {
	st, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	size := st.Size()
	if size <= outputCap {
		b := make([]byte, size)
		n, _ := f.ReadAt(b, 0)
		return string(b[:n]), size, nil
	}
	half := int64(outputCap / 2)
	b := make([]byte, outputCap)
	_, _ = f.ReadAt(b[:half], 0)
	_, _ = f.ReadAt(b[half:], size-half)
	return string(b), size, nil
}

// readFailed is what the model reads in place of an output that could not be read.
func readFailed(err error) string {
	return "[harness] could not read the command's output: " + err.Error()
}
