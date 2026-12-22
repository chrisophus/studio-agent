// Command studio-agent-tui is a terminal client for studio-agent. It starts
// `studio-agent acp` and talks to it over the Agent Client Protocol, as any
// other driver does; it shares no code with the agent but the protocol.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	acp "github.com/coder/acp-go-sdk"
)

// agentBinary finds studio-agent: the one beside this program, else on PATH.
func agentBinary(flagged string) (string, error) {
	if flagged != "" {
		return flagged, nil
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "studio-agent")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	return exec.LookPath("studio-agent")
}

// capped keeps the start of what the agent writes to stderr, to show if it dies.
type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if c.Len() < 8192 {
		c.Buffer.Write(p)
	}
	return len(p), nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "studio-agent-tui:", err)
		os.Exit(1)
	}
}

func run() error {
	dir := flag.String("C", ".", "the directory to work in")
	resume := flag.String("resume", "", "the id of a session to continue, or the path of its directory")
	list := flag.Bool("list", false, "print the sessions (id, last change, title), newest first, and exit")
	tier := flag.String("tier", "", "the tier that runs the loop (default: the config's)")
	bin := flag.String("agent", "", "the studio-agent binary (default: the one beside this program, else on PATH)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: studio-agent-tui [-C dir] [-resume id] [-tier tier] [-agent path] [-- studio-agent acp flags, such as --sandbox]")
		flag.PrintDefaults()
	}
	flag.Parse()
	cwdSet := false
	flag.Visit(func(f *flag.Flag) { cwdSet = cwdSet || f.Name == "C" })
	cwd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	path, err := agentBinary(*bin)
	if err != nil {
		return fmt.Errorf("studio-agent was not found: %w (install it, or name it with -agent)", err)
	}

	cmd := exec.Command(path, append([]string{"acp"}, flag.Args()...)...)
	// The agent has a session of its own: closing the terminal (a hang up
	// sent to the TUI's process group) must not end an agent asked to keep
	// running. The agent never reads the terminal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stderr := &capped{}
	cmd.Stderr = stderr
	// The agent's stderr is also kept in a file, the last run's, so a failure
	// that leaves nothing on screen can still be read afterwards.
	logPath := agentLogFile()
	if logPath != "" && !*list { // -list must not empty the last run's log
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err == nil {
			if lf, err := os.Create(logPath); err == nil {
				defer lf.Close()
				cmd.Stderr = io.MultiWriter(stderr, lf)
			}
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	cl := &client{send: func(tea.Msg) {}}
	connection := acp.NewClientSideConnection(cl, in, out)
	if *list {
		ctx := context.Background()
		_, err := connection.Initialize(ctx, acp.InitializeRequest{
			ProtocolVersion: acp.ProtocolVersionNumber,
			ClientInfo:      &acp.Implementation{Name: "studio-agent-tui", Version: "dev"},
		})
		if err == nil {
			err = listSessions(ctx, connection, os.Stdout)
		}
		in.Close()
		_ = cmd.Wait()
		return err
	}
	m := newModel(connection, options{cwd: cwd, cwdSet: cwdSet, resume: *resume, tier: *tier, historyFile: defaultHistoryFile()})
	guard := &mouseGuard{}
	m.guard = guard
	m.reporter = newStatusReporter(os.Stdout)
	if m.reporter != nil {
		// What to run to continue the session: the same flags, but -resume.
		flags := []string{"-C", cwd}
		if *tier != "" {
			flags = append(flags, "-tier", *tier)
		}
		if *bin != "" {
			flags = append(flags, "-agent", *bin)
		}
		if rest := flag.Args(); len(rest) > 0 {
			flags = append(flags, "--")
			flags = append(flags, rest...)
		}
		m.reporter.resume = newResumeInfo(flags, cwd)
	}
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion(), tea.WithReportFocus(), tea.WithFilter(guard.filter))
	cl.send = p.Send
	go func() {
		<-connection.Done()
		p.Send(agentGoneMsg{})
	}()

	_, runErr := p.Run()
	// Closing its input ends the agent, which closes its sessions first.
	in.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	if m.sid != "" {
		fmt.Fprintf(os.Stderr, "session: %s (continue with -resume %s)\n", m.sid, m.sid)
	}
	if runErr != nil {
		if stderr.Len() > 0 {
			fmt.Fprint(os.Stderr, stderr.String())
		}
		if logPath != "" {
			fmt.Fprintf(os.Stderr, "agent log: %s\n", logPath)
		}
		return runErr
	}
	if len(m.tr.entries) > 0 && stderr.Len() > 0 && m.agentDied() {
		fmt.Fprint(os.Stderr, stderr.String())
	}
	return nil
}

// agentLogFile is where the last run's agent stderr is kept; "" if unknown.
func agentLogFile() string {
	d, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "studio-agent", "tui-agent.log")
}
