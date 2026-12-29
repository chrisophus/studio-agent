// Command studio-agent-tui is a terminal client for studio-agent. It starts
// `studio-agent share-acp` and talks to it over the Agent Client Protocol, as any
// other driver does; it shares no code with the agent but the protocol.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/version"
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

// capped keeps the start of what the agent writes to stderr, to show if it
// dies. The agent's stderr and the connection's log both write to it.
type capped struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buf.Len() < 8192 {
		c.buf.Write(p)
	}
	return len(p), nil
}

func (c *capped) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Len()
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// agentStderr is what the agent wrote to stderr, for the error lines that say
// it failed. done closes when the agent's stderr has been read to its end.
type agentStderr struct {
	buf     *tailBuf
	done    chan struct{}
	logPath string
	// ownLog is the file the agent keeps its stderr in once it is kept (see
	// acpserver.OnDetach), "" when not known. A failure after the start is
	// written there, not here.
	ownLog string
}

// tailBuf keeps the end of what is written to it, up to 8192 bytes.
type tailBuf struct {
	mu      sync.Mutex
	b       []byte
	dropped bool
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 8192 {
		t.b = append([]byte(nil), t.b[len(t.b)-8192:]...)
		t.dropped = true
	}
	return len(p), nil
}

// text is the kept end, without a first line that may be cut in the middle,
// and whether anything before it was lost.
func (t *tailBuf) text() (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := string(t.b)
	if t.dropped {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			s = s[i+1:]
		}
	}
	return s, t.dropped
}

// wait waits for the agent's stderr to be read to its end, for at most d. It
// is to be called before cmd.Wait, which closes the pipe.
func (a *agentStderr) wait(d time.Duration) {
	select {
	case <-a.done:
	case <-time.After(d):
	}
}

// detail is the last lines of the agent's stderr, to put after an error; ""
// if it wrote nothing. gone closes when the connection to the agent has ended:
// then the rest of its stderr is waited for, briefly, as it may still be in
// flight. If the text is cut, the log file is named.
func (a *agentStderr) detail(gone <-chan struct{}) string {
	select {
	case <-gone:
		select {
		case <-a.done:
		case <-time.After(2 * time.Second):
		}
	case <-time.After(300 * time.Millisecond):
	}
	text, dropped := a.buf.text()
	out := stderrTail(text, a.logPath, 8)
	if dropped && out != "" && !strings.Contains(out, "(cut;") && a.logPath != "" {
		out += "\n(cut; the whole of it is in " + a.logPath + ")"
	}
	select {
	case <-gone:
		// The agent's stderr moves to its own log early; what it wrote there
		// is not in the text above.
		if fi, err := os.Stat(a.ownLog); a.ownLog != "" && err == nil && fi.Size() > 0 {
			if out != "" {
				out += "\n"
			}
			out += "(the agent's own log: " + a.ownLog + ")"
		}
	default:
	}
	return out
}

// stderrTail is the last n lines of text, with the log path if lines were cut.
func stderrTail(text, logPath string, n int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
		text = strings.Join(lines, "\n")
		if logPath != "" {
			text += "\n(cut; the whole of it is in " + logPath + ")"
		}
		return text
	}
	return strings.Join(lines, "\n")
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "studio-agent-tui:", err)
		os.Exit(1)
	}
}

func run() error {
	// Before the flags: other arguments go to studio-agent acp.
	if len(os.Args) > 1 && os.Args[1] == "version" {
		return version.Command("studio-agent-tui", os.Args[2:], os.Stdout)
	}
	dir := flag.String("C", ".", "the directory to work in")
	resume := flag.String("resume", "", "the id of a session to continue, or the path of its directory")
	list := flag.Bool("list", false, "print the sessions (id, last change, title), newest first, and exit")
	tier := flag.String("tier", "", "the tier that runs the loop (default: the config's)")
	yolo := flag.Bool("yolo", false, "run every command without asking, destructive ones too; for new sessions, which keep it when resumed (not with -resume)")
	bin := flag.String("agent", "", "the studio-agent binary (default: the one beside this program, else on PATH)")
	var mcp mcpFlag
	flag.Var(&mcp, "mcp", "an MCP server for the session, as JSON in the config file's mcp_servers shape (an object or a list); may be repeated, and wins over the config's of the same name")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: studio-agent-tui [-C dir] [-resume id] [-tier tier] [-yolo] [-mcp json] [-agent path] [-- studio-agent acp flags, such as --sandbox]\n       studio-agent-tui version [-json]")
		flag.PrintDefaults()
	}
	flag.Parse()
	cwdSet := false
	flag.Visit(func(f *flag.Flag) { cwdSet = cwdSet || f.Name == "C" })
	if *yolo && *resume != "" {
		return errors.New("-yolo is for new sessions: a resumed session keeps the setting it started with")
	}
	cwd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	path, err := agentBinary(*bin)
	if err != nil {
		return fmt.Errorf("studio-agent was not found: %w (install it, or name it with -agent)", err)
	}

	// The agent is shared with other clients (a page of the web client on
	// the same session): share-acp is plain ACP here, over the agent's
	// sharing socket. A session to resume may still be held by an agent kept
	// running; share-acp joins it, and is the agent itself otherwise. -list
	// needs no agent of its own.
	agentArgs := append([]string{"share-acp"}, flag.Args()...)
	if *resume != "" {
		agentArgs = append([]string{"share-acp", *resume}, flag.Args()...)
	}
	if *list {
		agentArgs = append([]string{"acp"}, flag.Args()...)
	}
	cmd := exec.Command(path, agentArgs...)
	stderr := &capped{}
	var errSink io.Writer = stderr
	// The agent's stderr is also kept in a file, the last run's, so a failure
	// that leaves nothing on screen can still be read afterwards.
	logPath := agentLogFile()
	if logPath != "" && !*list { // -list must not empty the last run's log
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err == nil {
			if lf, err := os.Create(logPath); err == nil {
				defer lf.Close()
				errSink = io.MultiWriter(stderr, lf)
			}
		}
	}
	// Read through a pipe, so that the end of the agent's stderr is known.
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	tail := &tailBuf{}
	errSink = io.MultiWriter(errSink, tail)
	agentErr := &agentStderr{buf: tail, done: make(chan struct{}), logPath: logPath}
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
	if !*list {
		// The agent that is this child keeps its stderr in <home>/agents/<pid>.log.
		agentErr.ownLog = filepath.Join(agent.Home(), "agents", fmt.Sprintf("%d.log", cmd.Process.Pid))
	}
	go func() {
		_, _ = io.Copy(errSink, errPipe)
		close(agentErr.done)
	}()
	cl := &client{send: func(tea.Msg) {}, left: make(chan struct{})}
	connection := acp.NewClientSideConnection(cl, in, out)
	// The connection logs to stderr, which would paint over the screen
	// ("connection closed" when another client takes the agent over);
	// warnings go with the agent's stderr, shown if the TUI fails.
	connection.SetLogger(slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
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
		agentErr.wait(2 * time.Second)
		_ = cmd.Wait()
		return err
	}
	darkBackground() // asked before the program takes over the keyboard
	m := newModel(connection, options{cwd: cwd, cwdSet: cwdSet, resume: *resume, tier: *tier, yolo: *yolo, mcp: mcp.servers, historyFile: defaultHistoryFile(),
		agentErr: func() string { return agentErr.detail(connection.Done()) }})
	guard := &mouseGuard{}
	m.guard = guard
	m.reporter = newStatusReporter(os.Stdout)
	if m.reporter != nil {
		// What to run to continue the session: the same flags, but -resume.
		// -yolo is left out: the session keeps it.
		flags := []string{"-C", cwd}
		if *tier != "" {
			flags = append(flags, "-tier", *tier)
		}
		for _, s := range mcp.servers {
			b, _ := json.Marshal(s)
			flags = append(flags, "-mcp", string(b))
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
	p := tea.NewProgram(m, tea.WithFilter(guard.filter))
	cl.send = p.Send
	go func() {
		<-connection.Done()
		p.Send(agentGoneMsg{})
	}()

	_, runErr := p.Run()
	// However it ended, and before the wait for the agent below.
	m.reporter.leave()
	// Closing its input is leaving. The agent is shared: it ends only if no
	// other client is there and no client's prompt is unanswered, and says which; one asked to
	// keep running (k in the quit box) goes on. When the child is that agent
	// itself it is let go; when it is the adapter of a client of another
	// agent, it ends with the connection.
	m.hangUp(in)
	var still leftNote     // the agent still runs, for other clients
	settled := m.kept != 0 // known: the child ended, or was told to keep running
	if m.kept == 0 {
		still, settled = awaitLeft(cl.left, func() leftNote { return cl.note }, connection.Done(), leftGrace, leftWait)
	}
	if fateOfChild(m.kept, still, settled, cmd.Process.Pid) == childRelease {
		// An agent for other clients, or no word on whether it is shared: never kill it.
		_ = cmd.Process.Release()
	} else {
		done := make(chan error, 1)
		go func() {
			// Wait closes the stderr pipe: let it be read to its end first.
			agentErr.wait(2 * time.Second)
			done <- cmd.Wait()
		}()
		select {
		case <-done:
		case <-time.After(killAfter):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	switch {
	case m.sid != "" && m.kept != 0:
		fmt.Fprintf(os.Stderr, "session: %s, still running (pid %d): -resume %s joins it, `studio-agent stop %s` ends it\n", m.sid, m.kept, m.sid, m.sid)
	case m.sid != "" && still.pid != 0 && still.running:
		fmt.Fprintf(os.Stderr, "session: %s, the agent (pid %d) finishes what still runs and then ends: -resume %s joins it until then, `studio-agent stop %s` ends it now\n", m.sid, still.pid, m.sid, m.sid)
	case m.sid != "" && still.pid != 0:
		fmt.Fprintf(os.Stderr, "session: %s, still running for %d other client(s) (pid %d), which keeps it: -resume %s joins it, `studio-agent stop %s` ends it\n", m.sid, still.viewers, still.pid, m.sid, m.sid)
	case m.sid != "":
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
