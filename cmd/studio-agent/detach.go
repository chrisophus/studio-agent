package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/chrisophus/studio-agent/internal/acpserver"
	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/share"
)

// keepProcess makes an acp agent outlive its client (acpserver.OnDetach).
// Once the client is gone its stdout and stderr pipes are broken: writing
// there must return an error, not kill the process with SIGPIPE, and a hang
// up of the terminal it came from must not end it either. Its stderr goes on
// in <home>/agents/<pid>.log.
func keepProcess() {
	// Notify, not Ignore: an ignored signal stays ignored in the commands
	// and jobs the agent starts, and a pipeline such as "yes | head" relies
	// on SIGPIPE. With the signals caught, Go returns EPIPE for a write to a
	// broken stdout or stderr instead of exiting.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGPIPE, syscall.SIGHUP)
	go func() {
		for range sigs {
		}
	}()
	path := detachLog(os.Getpid())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		slog.Warn("no log for the kept agent", "err", err)
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		slog.Warn("no log for the kept agent", "err", err)
		return
	}
	fmt.Fprintf(os.Stderr, "studio-agent: kept running; its log is now %s\n", path)
	if err := unix.Dup2(int(f.Fd()), 2); err != nil {
		slog.Warn("stderr stays on the client's pipe", "err", err)
	}
	f.Close()
}

// detachLog is where a kept agent's stderr goes.
func detachLog(pid int) string {
	return filepath.Join(agent.Home(), "agents", fmt.Sprintf("%d.log", pid))
}

// cmdAttach speaks ACP on stdin and stdout like acp, but to the agent kept
// running for the session if there is one: it passes the bytes between
// stdin/stdout and that agent's socket. With no such agent it is acp
// itself, and the client loads the session as usual. The acp flags apply
// only then.
func cmdAttach(ctx context.Context, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: studio-agent attach <session> [acp flags]")
	}
	id, err := sessionID(args[0])
	if err != nil {
		return err
	}
	rest := args[1:]
	h, ok := agent.ReadHolder(filepath.Join(agent.Home(), "sessions", id))
	if !ok {
		return cmdACP(ctx, rest)
	}
	c, err := net.Dial("unix", h.Socket)
	if err != nil {
		// It died between the look and the dial: serve the session here.
		slog.Warn("the kept agent did not answer; starting one", "pid", h.PID, "err", err)
		return cmdACP(ctx, rest)
	}
	return bridge(ctx, c, os.Stdin, os.Stdout)
}

// cmdShare is for clients that use one agent together: a phone and a
// laptop on one session, or a page that comes and goes. It speaks the
// sharing protocol (see internal/acpserver/share.go), not ACP, on stdin and
// stdout: the client reads a numbered log of the agent's ACP messages and of
// what every client sent, and sends its own through it.
//
// With a session an agent is kept running for, it connects to that agent.
// Otherwise it is the agent, kept running from the start: it goes on when
// this client leaves, and the next `share` of its session connects to it.
// The acp flags apply only then.
func cmdShare(ctx context.Context, args []string) error {
	// The clients of `share` take the agent to be kept, and need not ask.
	how := acpserver.Shared{Kept: true}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, err := sessionID(args[0])
		if err != nil {
			return err
		}
		how.Session = id
		args = args[1:]
		if h, ok := agent.ReadHolder(filepath.Join(agent.Home(), "sessions", id)); ok {
			sock := agent.SharedSocket(h.PID)
			if _, err := os.Stat(sock); err != nil {
				return fmt.Errorf("the agent running session %s (pid %d) has no socket to share it on: it is from an older studio-agent, or could not open one (its log, if it has one, is %s); `studio-agent stop %s` ends it", id, h.PID, detachLog(h.PID), id)
			}
			if c, err := net.Dial("unix", sock); err == nil {
				return bridge(ctx, c, os.Stdin, os.Stdout)
			} else {
				// It died between the look and the dial: serve the session here.
				slog.Warn("the kept agent did not answer; starting one", "pid", h.PID, "err", err)
			}
		}
	}
	cfg, err := acpConfig(args)
	if err != nil {
		return err
	}
	return acpserver.ServeShared(ctx, cfg, os.Stdin, os.Stdout, how)
}

// cmdShareACP is for a client that speaks plain ACP on stdin and stdout and
// is to use the agent together with others (the terminal app): it is share's
// adapter (share.Adapt). It joins the agent kept running for the session, or
// else is the agent itself, as share is, and the next client of the session
// joins it. The client's quitting ends the agent only if nobody else is
// joined and no client's prompt is unanswered; a client that asked to keep it leaves it running.
func cmdShareACP(ctx context.Context, args []string) error {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, err := sessionID(args[0])
		if err != nil {
			return err
		}
		args = args[1:]
		if h, ok := agent.ReadHolder(filepath.Join(agent.Home(), "sessions", id)); ok {
			sock := agent.SharedSocket(h.PID)
			if _, err := os.Stat(sock); err != nil {
				return fmt.Errorf("the agent running session %s (pid %d) has no socket to share it on: it is from an older studio-agent, or could not open one (its log, if it has one, is %s); `studio-agent stop %s` ends it", id, h.PID, detachLog(h.PID), id)
			}
			if c, err := net.Dial("unix", sock); err == nil {
				defer c.Close()
				return share.Adapt(ctx, os.Stdin, os.Stdout, halfCloser{c.(*net.UnixConn)}, c, h.PID, sock)
			} else {
				// It died between the look and the dial: serve the session here.
				slog.Warn("the kept agent did not answer; starting one", "pid", h.PID, "err", err)
			}
		}
	}
	cfg, err := acpConfig(args)
	if err != nil {
		return err
	}
	// The agent is this process, and its first sharing client the adapter, on
	// a pipe pair. Its log, begun at start for stderr, is not left behind when
	// nothing was written to it.
	defer removeEmptyLog(detachLog(os.Getpid()))
	toAgentR, toAgentW := io.Pipe()
	fromAgentR, fromAgentW := io.Pipe()
	served := make(chan error, 1)
	go func() {
		// The terminal app opens its session itself.
		err := acpserver.ServeShared(ctx, cfg, toAgentR, fromAgentW, acpserver.Shared{})
		_ = fromAgentW.CloseWithError(err)
		_ = toAgentR.Close()
		served <- err
	}()
	pid := os.Getpid()
	err = share.Adapt(ctx, os.Stdin, os.Stdout, toAgentW, fromAgentR, pid, agent.SharedSocket(pid))
	// The client sees the end; the agent goes on, unless it has ended.
	_ = os.Stdout.Close()
	if serr := <-served; serr != nil {
		return serr
	}
	return err
}

// removeEmptyLog removes the log file at path if it holds nothing.
func removeEmptyLog(path string) {
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() && fi.Size() == 0 {
		_ = os.Remove(path)
	}
}

// halfCloser closes only the writing half of its connection: the agent
// reads that as the client leaving, and still answers a bye.
type halfCloser struct{ *net.UnixConn }

func (h halfCloser) Close() error { return h.CloseWrite() }

// bridge passes in to c and c to out until c ends. At end of in, c's
// writing half is closed, which the agent reads as the client leaving.
func bridge(ctx context.Context, c net.Conn, in io.Reader, out io.Writer) error {
	go func() {
		_, _ = io.Copy(c, in)
		if uc, ok := c.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		} else {
			_ = c.Close()
		}
	}()
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, c)
		done <- err
	}()
	select {
	case err := <-done:
		c.Close()
		return err
	case <-ctx.Done():
		c.Close()
		<-done
		return nil
	}
}

// sessionID is the session an argument names: its id, or (as -resume takes
// it) the path of its directory.
func sessionID(arg string) (string, error) {
	id := arg
	if strings.ContainsRune(id, filepath.Separator) {
		id = filepath.Base(filepath.Clean(id))
	}
	if id == "" || id != filepath.Base(id) || strings.HasPrefix(id, ".") {
		return "", fmt.Errorf("bad session id %q", arg)
	}
	return id, nil
}

// stopWait is how long stop waits for the agent to end.
var stopWait = 30 * time.Second

// cmdStop ends the agent still running a session (one a client left
// running): SIGTERM, on which it cancels its turns, stops its jobs and
// closes its sessions, as when its last client quits. It does not connect
// to the agent's socket, since a connection there is an attach and would
// take the agent from a client attached to it.
func cmdStop(args []string) error {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: studio-agent stop <session>")
	}
	id, err := sessionID(args[0])
	if err != nil {
		return err
	}
	h, ok := agent.ReadHolder(filepath.Join(agent.Home(), "sessions", id))
	if !ok {
		return fmt.Errorf("no agent is running session %s", id)
	}
	// A crashed agent leaves agent.json behind and its pid may be reused.
	if out, err := exec.Command("ps", "-p", strconv.Itoa(h.PID), "-o", "command=").Output(); err == nil && !strings.Contains(string(out), "studio-agent") {
		return fmt.Errorf("pid %d is not a studio-agent (a stale %s/agent.json?); not signalling it", h.PID, id)
	}
	if err := syscall.Kill(h.PID, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop the agent (pid %d): %w", h.PID, err)
	}
	for deadline := time.Now().Add(stopWait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := syscall.Kill(h.PID, 0); err == syscall.ESRCH {
			fmt.Printf("stopped the agent running session %s (pid %d)\n", id, h.PID)
			return nil
		}
	}
	return fmt.Errorf("the agent (pid %d) is still running %s after it was asked to stop; kill %d ends it at once", h.PID, stopWait, h.PID)
}
