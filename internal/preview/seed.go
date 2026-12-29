package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// The example sessions are made by driving the agent the way the page does:
// `studio-agent share`, one agent for each session, with the confirmation gate
// on. The agent writes the sessions into $STUDIO_AGENT_HOME, which the caller
// has pointed at the preview's own directory.

// seedWait is how long one step of a session may take.
var seedWait = 60 * time.Second

// sessions is what state/sessions.json holds: the ids of the example
// sessions, by name.
type sessions map[string]string

func cmdSeed(args []string) error {
	fs := flag.NewFlagSet("seed", flag.ExitOnError)
	bin := fs.String("agent", "studio-agent", "the studio-agent binary")
	cwd := fs.String("cwd", ".", "the directory the sessions work in")
	state := fs.String("state", "", "a directory to keep the ids of the sessions in")
	_ = fs.Parse(args)
	if *state == "" {
		return errors.New("-state is required")
	}
	home := os.Getenv("STUDIO_AGENT_HOME")
	if home == "" {
		return errors.New("STUDIO_AGENT_HOME is not set: the sessions would go to the user's own home")
	}
	dir, err := filepath.Abs(*cwd)
	if err != nil {
		return err
	}
	file := filepath.Join(*state, "sessions.json")
	have := sessions{}
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &have)
	}
	save := func() error {
		b, _ := json.MarshalIndent(have, "", "  ")
		return os.WriteFile(file, append(b, '\n'), 0o644)
	}
	// The sessions that need no agent running are made once and kept.
	if have["long"] == "" {
		for _, s := range []struct {
			name    string
			prompts []string
		}{
			{"empty", nil},
			{"error", []string{promptError}},
			{"long", []string{promptLong}},
		} {
			id, err := makeSession(*bin, dir, s.prompts, false)
			if err != nil {
				return fmt.Errorf("the %s session: %w", s.name, err)
			}
			have[s.name] = id
		}
		if err := save(); err != nil {
			return err
		}
	}
	// A question waits in a running agent, and the agent ends with the slot: so
	// each start asks it again, in a new session that takes the old one's place.
	if old := have["pending"]; old != "" {
		_ = os.RemoveAll(filepath.Join(home, "sessions", old))
	}
	id, err := makeSession(*bin, dir, []string{promptPending}, true)
	if err != nil {
		return fmt.Errorf("the pending session: %w", err)
	}
	have["pending"] = id
	return save()
}

// hub is a connection to an agent's hub (see "Sharing one agent" in the
// README): one JSON object a line.
type hub struct {
	in  io.WriteCloser
	out *bufio.Reader
	n   int
	// abort ends the agent: a read that has no line to return is blocked
	// until the agent speaks or goes, so the deadline kills it.
	abort func()
}

type line struct {
	Msg json.RawMessage `json:"msg"`
}

type rpc struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// call sends one request and reads until its answer, which is a result or an
// error. stopAt, when not empty, also ends the wait at a request from the
// agent of that method, which is then returned with a nil result.
func (h *hub) call(method string, params any, stopAt string) (json.RawMessage, error) {
	h.n++
	id := fmt.Sprintf("seed-%d", h.n)
	b, _ := json.Marshal(map[string]any{"send": map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}})
	if _, err := h.in.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(seedWait)
	if h.abort != nil {
		t := time.AfterFunc(seedWait, h.abort)
		defer t.Stop()
	}
	for {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s: no answer within %s", method, seedWait)
		}
		raw, err := h.out.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("%s: the agent hung up: %w", method, err)
		}
		var l line
		if json.Unmarshal(raw, &l) != nil || l.Msg == nil {
			continue
		}
		var m rpc
		if json.Unmarshal(l.Msg, &m) != nil {
			continue
		}
		if stopAt != "" && m.Method == stopAt {
			return nil, nil
		}
		if string(m.ID) == `"`+id+`"` && m.Method == "" {
			if m.Error != nil {
				return nil, fmt.Errorf("%s: %s", method, m.Error)
			}
			return m.Result, nil
		}
	}
}

// makeSession starts an agent for a new session, sends the prompts in it, one
// after the other (none for an empty session), and leaves. With hold the agent is left running with its
// question unanswered, as it must be to show it; otherwise it is told to end
// when the turn has, and the session is saved.
//
// A turn that fails at the model is not a failure here: the session is what
// the page shows, whatever its last turn did.
func makeSession(bin, cwd string, prompts []string, hold bool) (string, error) {
	cmd := exec.Command(bin, "share")
	in, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	cmd.Stderr = os.Stderr
	// The agent outlives this program, as the web server's agents do.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	h := &hub{in: in, out: bufio.NewReaderSize(out, 64<<10),
		abort: func() { _ = cmd.Process.Kill() }}
	fail := func(err error) (string, error) {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		return "", err
	}
	if _, err := fmt.Fprintln(in, `{"hub":"","after":-1}`); err != nil {
		return fail(err)
	}
	if _, err := h.call("initialize", map[string]any{
		"protocolVersion":    1,
		"clientInfo":         map[string]any{"name": "studio-agent-web", "version": "dev"},
		"clientCapabilities": map[string]any{"_meta": map[string]any{"subSessions": true}},
	}, ""); err != nil {
		return fail(err)
	}
	res, err := h.call("session/new", map[string]any{
		"cwd": cwd, "mcpServers": []any{},
		"_meta": map[string]any{"confirm": "destructive", "mode": "interactive"},
	}, "")
	if err != nil {
		return fail(err)
	}
	var made struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res, &made); err != nil || made.SessionID == "" {
		return fail(fmt.Errorf("session/new gave no session: %s", res))
	}
	for _, prompt := range prompts {
		stopAt := ""
		if hold {
			stopAt = "session/request_permission"
		}
		_, err := h.call("session/prompt", map[string]any{
			"sessionId": made.SessionID,
			"prompt":    []any{map[string]any{"type": "text", "text": prompt}},
		}, stopAt)
		if err != nil && !hold {
			fmt.Fprintln(os.Stderr, "preview: the turn of", made.SessionID, "ended with", err)
		} else if err != nil {
			return fail(err)
		}
	}
	if hold {
		_ = in.Close() // a client that leaves leaves the agent running
		return made.SessionID, nil
	}
	// bye: the agent ends at once, with no other client joined.
	_, _ = fmt.Fprintln(in, `{"bye":true}`)
	_ = in.Close()
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	return made.SessionID, nil
}
