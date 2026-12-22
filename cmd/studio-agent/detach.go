package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/chrisophus/studio-agent/internal/agent"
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
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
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
