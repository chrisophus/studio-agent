// Package acpserver lets another program drive the agent over the Agent
// Client Protocol (https://agentclientprotocol.com): JSON-RPC on stdin and
// stdout, one line per message.
package acpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/version"
)

type server struct {
	cfg *config.Config
	// cmu guards cur, listener and socket. cur is the client's connection,
	// nil while a kept agent has no client (see detach.go). listener is the
	// socket a client attaches on, open from the first detach on. lost is
	// closed when the client leaves without asking the agent to keep
	// running: the running prompts stop. changed is signalled when a client
	// attaches.
	cmu      sync.Mutex
	cur      *link
	listener net.Listener
	socket   string
	// shared is the socket clients that share the agent connect on, open
	// with listener; hmu makes one hub at a time (share.go).
	shared net.Listener
	// sharedPath is where shared was opened.
	sharedPath string
	// sharedInfo is the sharing socket's file, to tell it from a later one at the same path.
	sharedInfo os.FileInfo
	hmu        sync.Mutex
	// listenOnce opens the sockets, at the agent's first session; outlive
	// calls OnDetach, when the agent may first outlive its first client.
	listenOnce sync.Once
	outlive    sync.Once
	lost       chan struct{}
	lostOnce   sync.Once
	changed    chan struct{}
	// stop is closed when a sharing client left asking for the agent to end
	// with nobody else there (stopIfAlone).
	stop     chan struct{}
	stopOnce sync.Once
	// draining is set when the last client said bye while something ran: the
	// agent ends as soon as nothing runs, unless a client joins first.
	draining atomic.Bool
	// main is the session a client last made or opened and has not closed,
	// "" when there is none; with mu. A hub that is made opens it for its
	// clients (newHub). An agent started for a session has it from the start.
	main acp.SessionId
	// keptAsked is set when a client asked the agent to keep running; a client
	// that attaches after that is told, if a key is missing, that the agent
	// has its old environment (llm.SetKeptNote).
	keptAsked atomic.Bool
	// adopted holds the busy sessions a client loaded mid-turn: it hears
	// of the turn as a woken turn, and of its end (see LoadSession).
	adopted map[acp.SessionId]bool

	mu       sync.Mutex
	sessions map[acp.SessionId]*agent.Session
	busy     map[acp.SessionId]bool
	// cancels stop the running prompt of a session (see promptContext).
	cancels map[acp.SessionId]context.CancelFunc
	// loadWaits holds the sessions at work on something a load must wait
	// for although session/cancel can stop it (a compaction; see beginWork).
	loadWaits map[acp.SessionId]bool
	diffs     diffs
	// prompted holds the sessions whose commands were (re)sent for their first
	// prompt, or at load, in this process.
	prompted map[acp.SessionId]bool
	// ctx lives as long as Serve; the turns jobs start run under it.
	ctx context.Context
	// waking holds the sessions running a turn that a job started. The
	// driver does not know of it, so a prompt it sends meanwhile steers
	// that turn instead of being refused.
	waking map[acp.SessionId]bool
	// budgets is the spend limit of the session's last prompt a person sent;
	// a turn a job wakes continues that prompt's budget.
	budgets map[acp.SessionId]promptBudget
	// prompts counts the running Prompt calls; Serve waits for them.
	prompts sync.WaitGroup
	// subSessions is set when the driver asked for sub-agents as sessions.
	subSessions bool
	// subs are the sub-agents of each open session, oldest first, and subOf
	// finds one by its own id.
	subs  map[acp.SessionId][]*subInfo
	subOf map[acp.SessionId]*subInfo
	// subSeq is the last number given to an agent of each session; see
	// nextSubNumber.
	subSeq map[acp.SessionId]int
	// asides stop the running suggestion or recap of a session; a prompt
	// that starts on it does (see aside).
	asides map[asideKey]*context.CancelFunc
	// replies is how each session's last turn ended, for `send` (see peers.go);
	// sendWaits counts, per session blocked in `send`, the sessions it waits for.
	replies   map[acp.SessionId]reply
	sendWaits map[acp.SessionId]map[acp.SessionId]int
	// open holds the calls of running turns that have not ended.
	open openCalls
}

// newServer is a server with no client yet.
func newServer(ctx context.Context, cfg *config.Config) *server {
	llm.SetKeptNote("")
	return &server{ctx: ctx, cfg: cfg, sessions: map[acp.SessionId]*agent.Session{}, busy: map[acp.SessionId]bool{}, cancels: map[acp.SessionId]context.CancelFunc{}, loadWaits: map[acp.SessionId]bool{}, prompted: map[acp.SessionId]bool{}, waking: map[acp.SessionId]bool{}, budgets: map[acp.SessionId]promptBudget{}, subs: map[acp.SessionId][]*subInfo{}, subOf: map[acp.SessionId]*subInfo{}, subSeq: map[acp.SessionId]int{}, asides: map[asideKey]*context.CancelFunc{}, lost: make(chan struct{}), stop: make(chan struct{}), changed: make(chan struct{}, 1), adopted: map[acp.SessionId]bool{}, replies: map[acp.SessionId]reply{}, sendWaits: map[acp.SessionId]map[acp.SessionId]int{}}
}

// Serve speaks ACP on in and out until the client disconnects.
func Serve(ctx context.Context, cfg *config.Config, in io.Reader, out io.Writer) error {
	s := newServer(ctx, cfg)
	s.cmu.Lock()
	s.cur = s.newLink(ctx, in, out)
	s.cmu.Unlock()
	return s.run(ctx)
}

// run serves the clients until the agent should exit, then closes its
// sessions.
func (s *server) run(ctx context.Context) error {
	s.hold(ctx)
	s.mu.Lock()
	open := s.sessions
	s.sessions = map[acp.SessionId]*agent.Session{}
	s.mu.Unlock()
	ids := make([]acp.SessionId, 0, len(open))
	for id := range open {
		ids = append(ids, id)
	}
	s.unlisten(ids)
	// A prompt still running was cancelled with the connection; let it
	// finish writing before the sessions close.
	s.cancelAll()
	s.prompts.Wait()
	for _, sess := range open {
		sess.Close()
	}
	return nil
}

var (
	_ acp.Agent       = (*server)(nil)
	_ acp.AgentLoader = (*server)(nil)
)

func (s *server) Initialize(_ context.Context, p acp.InitializeRequest) (acp.InitializeResponse, error) {
	v := version.Get()
	var subs bool
	_ = json.Unmarshal(p.ClientCapabilities.Meta["subSessions"], &subs)
	s.mu.Lock()
	s.subSessions = subs
	s.mu.Unlock()
	agentMeta := map[string]any{"requestsPermission": s.cfg.Confirm == config.ConfirmDestructive, "steer": true, "context": true, "compact": true, "join": true, "undo": true, "unsteer": true, "suggest": s.cfg.Suggests(), "recap": true, "copyArchive": true, "commit": v.Commit, "modified": v.Modified}
	if subs {
		// The driver asked for sub-agents as sessions: say the method that lists them.
		agentMeta["subs"] = SubsMethod
	}
	return acp.InitializeResponse{
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: "studio-agent", Version: v.String()},
		AuthMethods:     []acp.AuthMethod{},
		AgentCapabilities: acp.AgentCapabilities{
			LoadSession:        true,
			McpCapabilities:    acp.McpCapabilities{Http: true},
			PromptCapabilities: acp.PromptCapabilities{Image: true, EmbeddedContext: true},
			SessionCapabilities: acp.SessionCapabilities{
				SystemPrompt: &acp.SessionSystemPromptCapabilities{},
				List:         &acp.SessionListCapabilities{},
				Close:        &acp.SessionCloseCapabilities{},
				Fork:         &acp.SessionForkCapabilities{},
			},
		},
		// Unless the config turns the gate on, the agent runs every command
		// without asking, so a driver need not wait for
		// session/request_permission.
		// "steer" tells a driver it may send a session/prompt with _meta.steer to a busy session
		// (Prompt). A build without the field may refuse such a prompt.
		// "unsteer": a steer sent with _meta.steerId can be taken back with
		// UnsteerMethod until SteeredMethod says the model has it.
		Meta: meta(agentMeta),
	}, nil
}

func (s *server) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (s *server) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, nil
}

// meta encodes values for a message's _meta field.
func meta(values map[string]any) acp.Meta {
	m := acp.Meta{}
	for k, v := range values {
		if b, err := json.Marshal(v); err == nil {
			m[k] = b
		}
	}
	return m
}

func invalid(format string, a ...any) error {
	return acp.NewRequestError(-32602, fmt.Sprintf(format, a...), nil)
}

// systemText reads the client's system prompt. Only appending text is
// supported: the agent's own short prompt always comes first.
func systemText(sp *acp.SystemPrompt) (string, error) {
	if sp == nil {
		return "", nil
	}
	if sp.Mode != acp.SystemPromptModeAppend {
		return "", invalid("systemPrompt mode %q is not supported; use append", sp.Mode)
	}
	var parts []string
	for _, b := range sp.Content {
		if b.Text == nil {
			return "", invalid("systemPrompt takes only text blocks")
		}
		parts = append(parts, b.Text.Text)
	}
	return strings.Join(parts, "\n\n"), nil
}

// NewSession makes a session, which is then the agent's main one (see main).
func (s *server) NewSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	r, err := s.newSession(ctx, p)
	return r, s.mainUnless(err, r.SessionId)
}

// mainUnless makes id the agent's main session when the call that made or
// opened it did not fail, and gives err back.
func (s *server) mainUnless(err error, id acp.SessionId) error {
	if err == nil {
		s.setMain(id)
	}
	return err
}

func (s *server) newSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	if !filepath.IsAbs(p.Cwd) {
		return acp.NewSessionResponse{}, invalid("cwd must be an absolute path")
	}
	if err := agent.CheckCwd(p.Cwd); err != nil {
		return acp.NewSessionResponse{}, invalid("%v", err)
	}
	system, err := systemText(p.SystemPrompt)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	var tier string
	_ = json.Unmarshal(p.Meta["tier"], &tier)
	var confirm string
	if raw, ok := p.Meta["confirm"]; ok && json.Unmarshal(raw, &confirm) != nil {
		return acp.NewSessionResponse{}, invalid("_meta.confirm must be a string")
	}
	mode := s.cfg.Mode
	if raw, ok := p.Meta["mode"]; ok {
		var m string
		if json.Unmarshal(raw, &m) != nil {
			return acp.NewSessionResponse{}, invalid("_meta.mode must be a string")
		}
		if m != "" {
			mode = m
		}
	}
	if !agent.ValidMode(mode) {
		return acp.NewSessionResponse{}, invalid("_meta.mode %q is not supported (want %q or %q)", mode, agent.ModeTask, agent.ModeInteractive)
	}
	previous, err := previousDir(p.Meta)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	sess, err := agent.New(s.cfg, agent.Options{Cwd: p.Cwd, Tier: tier, Instructions: system,
		Labels: agent.LabelsFromMeta(p.Meta), Confirm: confirm, Mode: mode, MCPServers: mcpServers(p.McpServers), Previous: previous})
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	id := acp.SessionId(sess.Meta.ID)
	s.mu.Lock()
	s.sessions[id] = sess
	s.mu.Unlock()
	s.held(id)
	s.attach(sess)
	go s.wakeOnJobs(id, sess)
	resp := map[string]any{"sessionDir": sess.Dir}
	if on, model := sess.Confirming(); on {
		resp["confirm"] = map[string]any{"mode": config.ConfirmDestructive, "decisionModel": model}
	}
	// The commands go out once the handler has returned, so the client hears
	// of the session after it has its id. The first prompt sends them again.
	returned := make(chan struct{})
	defer close(returned)
	go func() {
		<-returned
		s.sendCommands(context.Background(), id, sess)
	}()
	return acp.NewSessionResponse{SessionId: id, ConfigOptions: s.configOptions(sess), Meta: meta(resp)}, nil
}

// sendCommands tells the client which slash commands the session has: one per
// skill, manual-only ones included.
func (s *server) sendCommands(ctx context.Context, id acp.SessionId, sess *agent.Session) {
	cmds := []acp.AvailableCommand{}
	for _, sk := range sess.Skills() {
		cmds = append(cmds, acp.AvailableCommand{Name: sk.Name, Description: sk.Description,
			Input: &acp.AvailableCommandInput{Unstructured: &acp.UnstructuredCommandInput{Hint: "what to do with it"}}})
	}
	_ = s.update(ctx, acp.SessionNotification{SessionId: id,
		Update: acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{
			SessionUpdate: "available_commands_update", AvailableCommands: cmds}}})
}

// expandSkill turns a prompt that starts with /<skill> into an instruction to
// read that skill's SKILL.md; any other text is returned as typed.
func expandSkill(text string, skills []agent.Skill) string {
	if !strings.HasPrefix(text, "/") {
		return text
	}
	name, rest := text[1:], ""
	if i := strings.IndexAny(name, " \t\n"); i >= 0 {
		name, rest = name[:i], name[i:]
	}
	for _, sk := range skills {
		if sk.Name == name {
			out := fmt.Sprintf("Follow the skill %s: read %s first.", sk.Name, sk.Path)
			if rest = strings.TrimSpace(rest); rest != "" {
				out += " " + rest
			}
			return out
		}
	}
	return text
}

// nameValues is a list of the protocol's named values (a server's environment,
// its headers) in the agent's own shape.
func nameValues[T any](in []T, of func(T) (name, value string)) []config.NameValue {
	var nv []config.NameValue
	for _, v := range in {
		name, value := of(v)
		nv = append(nv, config.NameValue{Name: name, Value: value})
	}
	return nv
}

// mcpServers turns the servers a client sent into the agent's own shape. A
// transport the agent does not speak (sse, acp) is kept with its type, so that
// it is reported as not started instead of silently dropped.
func mcpServers(in []acp.McpServer) []config.MCPServer {
	var out []config.MCPServer
	pairs := func(env []acp.EnvVariable) []config.NameValue {
		return nameValues(env, func(e acp.EnvVariable) (string, string) { return e.Name, e.Value })
	}
	headers := func(hs []acp.HttpHeader) []config.NameValue {
		return nameValues(hs, func(h acp.HttpHeader) (string, string) { return h.Name, h.Value })
	}
	for _, m := range in {
		switch {
		case m.Stdio != nil:
			out = append(out, config.MCPServer{Name: m.Stdio.Name, Type: "stdio", Command: m.Stdio.Command, Args: m.Stdio.Args, Env: pairs(m.Stdio.Env)})
		case m.Http != nil:
			out = append(out, config.MCPServer{Name: m.Http.Name, Type: "http", URL: m.Http.Url, Headers: headers(m.Http.Headers)})
		case m.Sse != nil:
			out = append(out, config.MCPServer{Name: m.Sse.Name, Type: "sse", URL: m.Sse.Url})
		case m.Acp != nil:
			out = append(out, config.MCPServer{Name: m.Acp.Name, Type: "acp"})
		}
	}
	return out
}

// previousDir is the directory of the session _meta.previousSession names: a
// driver starting a fresh session for a later round of the same work names the
// session it leaves, so the new one can read from it. "" when the key is
// absent or empty; an id that is not a kept session is refused, so a driver
// never believes the agent has a history it lacks.
func previousDir(m acp.Meta) (string, error) {
	raw, ok := m["previousSession"]
	if !ok {
		return "", nil
	}
	var id string
	if json.Unmarshal(raw, &id) != nil {
		return "", invalid("_meta.previousSession must be a string")
	}
	if id == "" {
		return "", nil
	}
	dir, err := sessionDir(acp.SessionId(id))
	if err != nil {
		return "", invalid("_meta.previousSession: bad session id")
	}
	if _, err := os.Stat(filepath.Join(dir, "meta.json")); err != nil {
		return "", invalid("_meta.previousSession: no session %s", id)
	}
	return dir, nil
}

func sessionDir(id acp.SessionId) (string, error) {
	name := string(id)
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return "", invalid("bad session id")
	}
	return filepath.Join(agent.Home(), "sessions", name), nil
}

func (s *server) get(id acp.SessionId) (*agent.Session, error) {
	s.mu.Lock()
	sess, open := s.sessions[id]
	subSessions := s.subSessions
	s.mu.Unlock()
	if open {
		return sess, nil
	}
	// The disk scan for forks runs before the server-wide lock is taken.
	var forks []agent.SideThread
	if subSessions {
		forks = agent.OpenSideThreads(string(id))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess, ok := s.sessions[id]; ok {
		return sess, nil
	}
	dir, err := sessionDir(id)
	if err != nil {
		return nil, err
	}
	sess, err = agent.LoadForWrite(s.cfg, dir)
	var held *agent.HeldError
	if errors.As(err, &held) {
		return nil, invalid("%v", held)
	}
	if err != nil {
		return nil, invalid("no session %s: %v", id, err)
	}
	s.sessions[id] = sess
	s.held(id)
	go s.wakeOnJobs(id, sess)
	if s.subSessions {
		sess.SetSubHost(subHost{s})
		s.restoreForks(id, dir, forks)
		if info := s.subOf[id]; info != nil && info.fork {
			// A fork listed again after a restart, loaded to be driven.
			sess.RefuseUnasked()
		}
	}
	sess.SetPeers(peerHost{s})
	return sess, nil
}

// LoadSession reopens a session kept on disk and, as the protocol asks,
// replays the conversation to the client before answering.
// LoadSession opens a session, which is then the agent's main one (see main).
func (s *server) LoadSession(ctx context.Context, p acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	r, err := s.loadSession(ctx, p)
	return r, s.mainUnless(err, p.SessionId)
}

func (s *server) loadSession(ctx context.Context, p acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	sess, err := s.get(p.SessionId)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	// The conversation must not change while it is read: an idle session
	// is marked busy meanwhile. A session at work on a turn (a client that
	// left, or another client, started it) is replayed as it stands, and
	// the client hears of the turn as a woken one: a prompt it sends steers
	// it, and the turn's end is sent as woken_turn {running: false}. A
	// session busy with something other than a turn (a config change, a
	// compaction, a join, another load) has no turn whose end would be sent,
	// so the load waits for it: those are short.
	s.mu.Lock()
	for s.busy[p.SessionId] && (s.cancels[p.SessionId] == nil || s.loadWaits[p.SessionId]) {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return acp.LoadSessionResponse{}, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
		s.mu.Lock()
	}
	working := s.busy[p.SessionId]
	if working {
		s.adopted[p.SessionId] = true
		s.waking[p.SessionId] = true
	} else {
		s.busy[p.SessionId] = true
	}
	s.mu.Unlock()
	if !working {
		defer func() {
			s.mu.Lock()
			delete(s.busy, p.SessionId)
			s.mu.Unlock()
		}()
	}
	if len(p.McpServers) > 0 {
		sess.SetMCPServers(mcpServers(p.McpServers))
	}
	// A turn at work is adding to the conversation: the replay is of what
	// it last saved, and the rest reaches the client as the turn goes on.
	history := sess.History
	if working {
		history = sess.SavedHistory
	}
	parts := history()
	for _, u := range replay(parts) {
		if err := s.update(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
			return acp.LoadSessionResponse{}, err
		}
	}
	if working {
		// The turn saves a call only when it ends: the calls running now are
		// sent after the replay, so that their updates have a call to apply to.
		saved := map[string]bool{}
		for _, part := range parts {
			if part.Kind == llm.PartCall {
				saved[part.Call.ID] = true
			}
		}
		s.open.mu.Lock()
		s.open.forget(p.SessionId, saved)
		for _, u := range s.open.updates(p.SessionId) {
			if err := s.update(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u}); err != nil {
				s.open.mu.Unlock()
				return acp.LoadSessionResponse{}, err
			}
		}
		s.open.mu.Unlock()
	}
	s.sendCommands(ctx, p.SessionId, sess)
	s.mu.Lock()
	s.prompted[p.SessionId] = true
	// The turn may have ended during the replay.
	still := s.busy[p.SessionId] && s.adopted[p.SessionId]
	s.mu.Unlock()
	if still {
		s.notifyWoken(p.SessionId, true)
	}
	resp := acp.LoadSessionResponse{ConfigOptions: s.configOptions(sess)}
	if !working {
		// The cost and context size so far, which a client otherwise learns
		// only at the next model call. A turn at work sends its own.
		u := sess.Usage()
		resp.Meta = meta(map[string]any{"usage": map[string]any{"used": u.Context, "size": u.Limit, "costUSD": u.Cost, "costUnknown": u.CostUnknown}})
	}
	return resp, nil
}

// replay is the updates that show a stored conversation again: user and
// agent message chunks, thought chunks for reasoning with text and for the
// framework's notes, and each bash call with its output.
func replay(parts []llm.Part) []acp.SessionUpdate {
	var updates []acp.SessionUpdate
	for _, p := range parts {
		switch p.Kind {
		case llm.PartUser:
			for _, im := range p.Images {
				updates = append(updates, acp.UpdateUserMessage(acp.ImageBlock(im.Data, im.MediaType)))
			}
			if p.Text != "" {
				updates = append(updates, acp.UpdateUserMessageText(p.Text))
			}
		case llm.PartNote, llm.PartThought:
			updates = append(updates, acp.UpdateAgentThoughtText(p.Text))
		case llm.PartText:
			updates = append(updates, acp.UpdateAgentMessageText(p.Text))
		case llm.PartCall:
			input := map[string]any{"command": p.Call.Command}
			if p.Call.TimeoutS > 0 {
				input["timeout_s"] = p.Call.TimeoutS
			}
			command := p.Call.Command
			if p.Call.Bad != "" {
				command = p.Call.Bad
			}
			updates = append(updates, acp.StartToolCall(acp.ToolCallId(p.Call.ID), title(command),
				acp.WithStartKind(acp.ToolKindExecute),
				acp.WithStartStatus(acp.ToolCallStatusInProgress),
				acp.WithStartRawInput(input)))
		case llm.PartResult:
			status := acp.ToolCallStatusCompleted
			if exit, ok := exitCode(p.Text); p.Error || !ok || exit != 0 {
				status = acp.ToolCallStatusFailed
			}
			updates = append(updates, acp.UpdateToolCall(acp.ToolCallId(p.ID),
				acp.WithUpdateStatus(status),
				acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(p.Text))})))
		}
	}
	return updates
}

// exitCode reads the exit code from a stored command output: the last
// "[exit code: N]" line. A command that timed out, was stopped or could not
// run has none.
func exitCode(output string) (int, bool) {
	i := strings.LastIndex(output, "[exit code: ")
	if i < 0 {
		return 0, false
	}
	var exit int
	if _, err := fmt.Sscanf(output[i:], "[exit code: %d]", &exit); err != nil {
		return 0, false
	}
	return exit, true
}

// ResumeSession reopens a session without replaying it.
func (s *server) ResumeSession(_ context.Context, p acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	sess, err := s.get(p.SessionId)
	if err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	return acp.ResumeSessionResponse{ConfigOptions: s.configOptions(sess)}, nil
}

// UnstableForkSession copies a session. The studio forks before each turn so
// that it can drop the turn by carrying on from the copy. A session that is
// working on a prompt is forked from what it last saved (agent.ForkSaved),
// and goes on undisturbed; the reply's _meta then says forkedWhileBusy.
func (s *server) UnstableForkSession(_ context.Context, p acp.UnstableForkSessionRequest) (acp.UnstableForkSessionResponse, error) {
	dir, err := sessionDir(p.SessionId)
	if err != nil {
		return acp.UnstableForkSessionResponse{}, err
	}
	s.mu.Lock()
	busy, live := s.busy[p.SessionId], s.sessions[p.SessionId]
	s.mu.Unlock()
	// A side thread (the terminal client's /fork, or a fork made a sub-agent)
	// goes on beside the session; the studio's own forks replace it.
	side := metaFlag(p.Meta, "sideThread") || metaFlag(p.Meta, "asSub")
	var fork *agent.Session
	switch {
	case busy && live == nil:
		return acp.UnstableForkSessionResponse{}, invalid("session %s is working on a prompt; fork it between prompts", p.SessionId)
	case busy:
		if fork, err = agent.ForkSaved(s.cfg, live, side); errors.Is(err, agent.ErrMidCall) {
			return acp.UnstableForkSessionResponse{}, invalid("session %s is working on a prompt and %v; fork it when the prompt ends", p.SessionId, err)
		}
	default:
		fork, err = agent.Fork(s.cfg, dir, side)
	}
	if err != nil {
		return acp.UnstableForkSessionResponse{}, invalid("could not fork session %s: %v", p.SessionId, err)
	}
	if len(p.McpServers) > 0 {
		fork.SetMCPServers(mcpServers(p.McpServers))
	}
	id := acp.SessionId(fork.Meta.ID)
	s.mu.Lock()
	s.sessions[id] = fork
	s.mu.Unlock()
	s.held(id)
	s.attach(fork)
	go s.wakeOnJobs(id, fork)
	resp := map[string]any{"sessionDir": fork.Dir}
	if metaFlag(p.Meta, "asSub") {
		// The fork is a sub-agent of the session it was copied from: listed
		// with it, driven and charged like any other.
		var task string
		_ = json.Unmarshal(p.Meta["task"], &task)
		if n, ok := s.registerFork(p.SessionId, dir, fork, task); ok {
			resp["asSub"], resp["agentNumber"] = true, n
		}
	}
	if busy {
		resp["forkedWhileBusy"] = true
	}
	return acp.UnstableForkSessionResponse{SessionId: id, ConfigOptions: s.configOptions(fork), Meta: meta(resp)}, nil
}

// ListSessions reads each session's meta.json only (see agent.Peek), so a
// session whose tier has no key or whose cwd fails the sandbox check is
// listed too; LoadSession says why it cannot be opened. Newest change first.
func (s *server) ListSessions(_ context.Context, p acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	resp := acp.ListSessionsResponse{Sessions: []acp.SessionInfo{}}
	s.mu.Lock()
	hideSubs := s.subSessions
	s.mu.Unlock()
	root := filepath.Join(agent.Home(), "sessions")
	entries, _ := os.ReadDir(root)
	type item struct {
		info acp.SessionInfo
		at   time.Time
	}
	var items []item
	for _, e := range entries {
		sum, err := agent.Peek(filepath.Join(root, e.Name()))
		if err != nil || (hideSubs && sum.Meta.Parent != "") || (p.Cwd != nil && *p.Cwd != sum.Meta.Cwd) {
			continue
		}
		info := acp.SessionInfo{SessionId: acp.SessionId(sum.Meta.ID), Cwd: sum.Meta.Cwd}
		if sum.Title != "" {
			t := title(sum.Title)
			info.Title = &t
		}
		if !sum.Updated.IsZero() {
			u := sum.Updated.UTC().Format(time.RFC3339)
			info.UpdatedAt = &u
		}
		if h, ok := agent.ReadHolder(filepath.Join(root, e.Name())); ok {
			info.Meta = meta(map[string]any{"agent": map[string]int{"pid": h.PID}})
		}
		items = append(items, item{info, sum.Updated})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].at.After(items[j].at) })
	for _, it := range items {
		resp.Sessions = append(resp.Sessions, it.info)
	}
	return resp, nil
}

// idle cancels the session's running prompt, waits for it to end, and
// returns with the session marked busy so nothing starts on it; the caller
// calls the returned release when done.
func (s *server) idle(ctx context.Context, id acp.SessionId) (func(), error) {
	for {
		s.mu.Lock()
		if !s.busy[id] {
			s.busy[id] = true
			s.stopAsides(id)
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				delete(s.busy, id)
				s.mu.Unlock()
			}, nil
		}
		cancel := s.cancels[id]
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (s *server) CloseSession(ctx context.Context, p acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	release, err := s.idle(ctx, p.SessionId)
	if err != nil {
		return acp.CloseSessionResponse{}, err
	}
	defer release()
	s.mu.Lock()
	sess := s.sessions[p.SessionId]
	delete(s.sessions, p.SessionId)
	listed := s.subOf[p.SessionId]
	if s.main == p.SessionId {
		s.main = ""
	}
	s.mu.Unlock()
	if sess == nil && listed != nil && listed.fork {
		// Listed again after a restart and never opened: load it to record the close.
		var err error
		if sess, err = s.get(p.SessionId); err != nil {
			return acp.CloseSessionResponse{}, err
		}
	}
	if sess != nil {
		if (listed != nil && listed.fork) || (sess.Meta.ForkedFrom != "" && strings.HasPrefix(sess.Meta.Title, agent.ForkTitle)) {
			// Closed on purpose: a restarted agent does not list it again. This
			// covers an idle fork opened by /resume, which was never listed.
			_ = sess.EndSide(agent.SideClosed)
		}
		sess.Close()
		s.mu.Lock()
		if s.sessions[p.SessionId] == sess {
			delete(s.sessions, p.SessionId)
		}
		if _, open := s.sessions[p.SessionId]; !open {
			// Another agent may open it now, and a list no longer says it runs.
			agent.RemoveHolder(sess.Dir, os.Getpid())
		}
		s.mu.Unlock()
	}
	s.dropSubs(ctx, p.SessionId)
	s.forgetSub(p.SessionId)
	return acp.CloseSessionResponse{}, nil
}

func (s *server) DeleteSession(ctx context.Context, p acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	dir, err := sessionDir(p.SessionId)
	if err != nil {
		return acp.DeleteSessionResponse{}, err
	}
	release, err := s.idle(ctx, p.SessionId)
	if err != nil {
		return acp.DeleteSessionResponse{}, err
	}
	defer release()
	s.mu.Lock()
	sess := s.sessions[p.SessionId]
	delete(s.sessions, p.SessionId)
	s.mu.Unlock()
	if sess != nil {
		sess.Close()
	}
	s.dropSubs(ctx, p.SessionId)
	s.forgetSub(p.SessionId)
	return acp.DeleteSessionResponse{}, os.RemoveAll(dir)
}

func (s *server) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, nil
}

// Ids of the session config options.
const (
	optionModel  = "model"
	optionEffort = "effort"
)

// configOptions are the options a driver may set, with the session's values:
// the model, one value per configured tier, and the effort.
func (s *server) configOptions(sess *agent.Session) []acp.SessionConfigOption {
	tiers := s.cfg.TierNames()
	order := map[string]int{config.Strong: 0, config.Medium: 1, config.Cheap: 2}
	sort.SliceStable(tiers, func(i, j int) bool {
		a, aok := order[tiers[i]]
		b, bok := order[tiers[j]]
		if aok != bok {
			return aok
		}
		return aok && a < b
	})
	var models acp.SessionConfigSelectOptionsUngrouped
	for _, t := range tiers {
		models = append(models, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(t), Name: t + ": " + s.cfg.Tiers[t].Model})
	}
	// An auto session that has not picked its tier yet shows the medium one.
	cur := sess.Tier()
	if _, ok := s.cfg.Tiers[cur]; !ok && len(tiers) > 0 {
		cur = tiers[0]
		if _, ok := s.cfg.Tiers[config.Medium]; ok {
			cur = config.Medium
		}
	}
	var efforts acp.SessionConfigSelectOptionsUngrouped
	for _, e := range append([]string{agent.EffortDefault}, agent.Efforts...) {
		name := e
		if e == agent.EffortDefault {
			name = "default (the tier's own)"
		}
		efforts = append(efforts, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(e), Name: name})
	}
	category := acp.SessionConfigOptionCategory("model")
	thought := acp.SessionConfigOptionCategory("thought_level")
	model := acp.NewSessionConfigOptionSelect(acp.SessionConfigValueId(cur), acp.SessionConfigSelectOptions{Ungrouped: &models})
	model.Select.Id, model.Select.Name, model.Select.Category = optionModel, "Model", &category
	effort := acp.NewSessionConfigOptionSelect(acp.SessionConfigValueId(sess.Effort()), acp.SessionConfigSelectOptions{Ungrouped: &efforts})
	effort.Select.Id, effort.Select.Name, effort.Select.Category = optionEffort, "Effort", &thought
	return []acp.SessionConfigOption{model, effort}
}

// sendConfigOptions tells the client the session's current option values.
func (s *server) sendConfigOptions(ctx context.Context, id acp.SessionId, sess *agent.Session) {
	_ = s.update(ctx, acp.SessionNotification{SessionId: id,
		Update: acp.SessionUpdate{ConfigOptionUpdate: &acp.SessionConfigOptionUpdate{
			SessionUpdate: "config_option_update", ConfigOptions: s.configOptions(sess)}}})
}

// SetSessionConfigOption sets the session's model or effort between prompts.
func (s *server) SetSessionConfigOption(ctx context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	if p.ValueId == nil {
		return acp.SetSessionConfigOptionResponse{}, invalid("the config options of this agent take a value id")
	}
	r := p.ValueId
	if r.ConfigId != optionModel && r.ConfigId != optionEffort {
		return acp.SetSessionConfigOptionResponse{}, invalid("no config option %q (have %s, %s)", r.ConfigId, optionModel, optionEffort)
	}
	sess, err := s.get(r.SessionId)
	if err != nil {
		return acp.SetSessionConfigOptionResponse{}, err
	}
	// Held as work that session/cancel, a close or a delete stops: a model
	// change may trim the conversation, which is a model call. A cancelled
	// trim leaves the session as it was.
	wctx, release, err := s.beginWork(ctx, r.SessionId, "change it", true)
	if err != nil {
		return acp.SetSessionConfigOptionResponse{}, err
	}
	defer release()
	value := string(r.Value)
	var trimmed agent.CompactResult
	if r.ConfigId == optionModel {
		if _, ok := s.cfg.Tiers[value]; !ok {
			return acp.SetSessionConfigOptionResponse{}, invalid("no model %q for the model option", value)
		}
		trim := true
		if raw, ok := r.Meta["trim"]; ok {
			if json.Unmarshal(raw, &trim) != nil {
				return acp.SetSessionConfigOptionResponse{}, invalid("_meta.trim must be true or false")
			}
		}
		trimmed, err = sess.SetTier(wctx, value, trim)
	} else {
		err = sess.SetEffort(value)
	}
	if err != nil {
		return acp.SetSessionConfigOptionResponse{}, invalid("%v", err)
	}
	s.sendConfigOptions(ctx, r.SessionId, sess)
	if r.ConfigId == optionModel {
		s.sendUsage(ctx, r.SessionId, sess)
	}
	resp := acp.SetSessionConfigOptionResponse{ConfigOptions: s.configOptions(sess)}
	if r.ConfigId == optionModel {
		var t map[string]any
		switch {
		case trimmed.Err != nil:
			t = map[string]any{"error": trimmed.Err.Error()}
			if trimmed.Cost > 0 {
				t["costUSD"] = trimmed.Cost
			}
		case trimmed.Skipped != "":
			t = map[string]any{"skipped": trimmed.Skipped}
		case trimmed.By != "":
			t = map[string]any{"before": trimmed.Before, "after": trimmed.After, "by": trimmed.By, "costUSD": trimmed.Cost}
			if trimmed.Handoff != "" {
				t["handoff"] = trimmed.Handoff
			}
		}
		if t != nil {
			resp.Meta = meta(map[string]any{"trim": t})
		}
	}
	return resp, nil
}

// sendUsage sends a usage update for the session's current model.
func (s *server) sendUsage(ctx context.Context, id acp.SessionId, sess *agent.Session) {
	_ = s.update(ctx, acp.SessionNotification{SessionId: id, Update: usageUpdate(sess.Usage())})
}

// BackgroundMethod is the extension method a client sends (ctrl-b in the
// terminal client) to move the session's foreground commands to background
// jobs. Its params are {"sessionId": ...}; the reply is {"count": n}, the
// number of commands asked.
const BackgroundMethod = "_studio-agent/background"

// JobsMethod is the extension method a client sends to learn which jobs the
// session has running (the terminal client asks before it quits, since
// closing the session stops them). Params {"sessionId": ...}; the reply is
// {"jobs": ["job 1: make test", ...]}. With "details": true it also has
// "details": every job of the session, finished ones too, as agent.JobDetail;
// with "output": true as well, each with the end of its output.
const JobsMethod = "_studio-agent/jobs"

// JobStopMethod is the extension method a client sends when the user stops a
// job. Params {"sessionId": ..., "id": n}; the reply is {"stopped": n}. The
// model is told with the session's next prompt.
const JobStopMethod = "_studio-agent/job_stop"

// SubsMethod is the extension method that lists a session's sub-agents
// started in this process. Params {"sessionId": <parent>}.
const SubsMethod = "_studio-agent/subs"

// MCPMethod is the extension method a client sends to learn the session's MCP
// servers. Params {"sessionId": ..., "server": ...} (server optional); the
// reply is {"servers": [agent.MCPServerInfo, ...]}, with the tools of the one
// server when it is named. It starts nothing: servers start with the first
// prompt.
const MCPMethod = "_studio-agent/mcp"

// ContextMethod is the extension method a client sends to learn what the
// session's context holds. Params {"sessionId": ...}; the reply is
// agent.ContextInfo, with no model call.
const ContextMethod = "_studio-agent/context"

// CompactMethod is the extension method a client sends to compact the
// session's conversation now. Params {"sessionId": ..., "note": ...} (note
// optional); the reply is {"before", "after", "by", "costUSD"} and, when there
// was nothing before the kept turns, "skipped". It is refused while a prompt
// runs on the session. A usage update follows with the new size.
const CompactMethod = "_studio-agent/compact"

// CopyArchiveMethod fetches the text of pre-compaction and pre-edit snapshots
// for an open session. It neither changes the session nor calls the model.
const CopyArchiveMethod = "_studio-agent/copy_archive"

// RunMethod is the extension method a client sends to run a command the
// person typed (the terminal's "!" line) in the session's directory, with no
// model call. Params {"sessionId": ..., "command": ...}. The command runs as the
// model's do, in the sandbox when there is one, but skips the confirm gate, and
// shows as a tool call update like any command; the reply is {"output", "exit",
// "seconds"}. The model reads it with the session's next prompt. It is refused
// while a prompt runs on the session. A client that does not know it never
// sends it, and an agent that does not know it answers method not found.
const RunMethod = "_studio-agent/run"

// UndoMethod is the extension method a client sends to put back the files the
// session's last turn changed. Params {"sessionId": ...}; the reply is
// agent.UndoResult. It is refused while a prompt runs on the session or on
// another one open here in the same directory, and when a file has changed
// since the turn.
const UndoMethod = "_studio-agent/undo"

// FilesMethod is the extension method a client sends for the files of the
// session's directory, to complete a name. Params {"sessionId": ...}; the reply
// is {"files": [...]}, relative to the directory. It fails when git cannot
// answer (no repository there). A client must not run git there itself: a
// command can write the repository's configuration, which names programs.
const FilesMethod = "_studio-agent/files"

// SuggestMethod is the extension method a client sends, when a prompt has
// ended, for the message the user would likely type next. Params
// {"sessionId": ...}; the reply is {"text": ..., "costUSD": ...}, with text
// empty and "skipped" saying why when there is none (suggestions off, the
// cache cold, a prompt running). A prompt that starts on the session cancels
// the request, which then fails.
const SuggestMethod = "_studio-agent/suggest"

// StatusMethod is a notification to the client, {"sessionId", "status"},
// while a prompt runs: what the agent is doing between model calls that
// would otherwise look like a stall ("checking context", "compacting
// context"), and "" when that ends.
const StatusMethod = "_studio-agent/status"

// UnsteerMethod is the extension method a client sends to take back a steer
// it sent with _meta.steerId: {"sessionId": ..., "steerId": ...}. The reply
// is {"removed": bool}; false means the model has seen it already (or it
// never queued). SteeredMethod tells the client when a steer is past taking
// back: {"sessionId": ..., "steerIds": [...]}.
const (
	UnsteerMethod = "_studio-agent/unsteer"
	SteeredMethod = "_studio-agent/steered"
)

// notifySteered tells the client its steers are in the conversation.
func (s *server) notifySteered(id acp.SessionId, ids []string) {
	s.notify(SteeredMethod, map[string]any{"sessionId": id, "steerIds": ids})
}

// RecapMethod is the extension method a client sends for a sentence or two
// on what the session is doing, to show a person coming back to it. Params
// {"sessionId": ..., "force": bool}; the reply is as SuggestMethod's. With
// force (the person asked) it runs with recaps off or the cache cold.
const RecapMethod = "_studio-agent/recap"

// aside runs a suggestion or a recap for the session: prepared from the
// conversation while nothing else runs on it, and sent without holding the
// session.
func (s *server) aside(ctx context.Context, id acp.SessionId, kind string, prepare func() (*agent.SuggestCall, string)) (any, error) {
	s.mu.Lock()
	if s.busy[id] {
		s.mu.Unlock()
		return map[string]any{"text": "", "skipped": "busy"}, nil
	}
	call, skipped := prepare()
	if call == nil {
		s.mu.Unlock()
		return map[string]any{"text": "", "skipped": skipped}, nil
	}
	key := asideKey{id, kind}
	if stop := s.asides[key]; stop != nil {
		(*stop)()
	}
	sctx, cancel := context.WithCancel(ctx)
	mine := &cancel
	s.asides[key] = mine
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		// A newer request may have taken the slot.
		if s.asides[key] == mine {
			delete(s.asides, key)
		}
		s.mu.Unlock()
		cancel()
	}()
	text, cost, err := call.Run(sctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{"text": text, "costUSD": cost}, nil
}

// stopAsides cancels the session's running suggestion and recap. The caller
// holds s.mu.
func (s *server) stopAsides(id acp.SessionId) {
	for key, stop := range s.asides {
		if key.id == id {
			(*stop)()
			delete(s.asides, key)
		}
	}
}

// asideKey names a session's suggestion or recap.
type asideKey struct {
	id   acp.SessionId
	kind string
}

// runTyped runs a command the person typed on a session that is not working
// on a prompt. A cancel for the session (session/cancel) stops it.
func (s *server) runTyped(ctx context.Context, id acp.SessionId, sess *agent.Session, command string) (any, error) {
	if strings.TrimSpace(command) == "" {
		return nil, invalid("no command to run")
	}
	ctx, release, err := s.beginWork(ctx, id, "run commands", false)
	if err != nil {
		return nil, err
	}
	defer release()
	r := sess.RunTyped(ctx, command, s.eventsFor(ctx, id, sess, time.Time{}, false))
	return map[string]any{"output": r.Output, "exit": r.Exit, "seconds": r.Seconds}, nil
}

func (s *server) undo(ctx context.Context, id acp.SessionId, sess *agent.Session) (any, error) {
	s.mu.Lock()
	for other, o := range s.sessions {
		if s.busy[other] && (other == id || o.Meta.Cwd == sess.Meta.Cwd) {
			s.mu.Unlock()
			return nil, invalid("session %s is working in this directory; undo when it is done", other)
		}
	}
	s.busy[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.busy, id)
		s.mu.Unlock()
	}()
	r, err := sess.Undo(context.WithoutCancel(ctx))
	if err != nil {
		return nil, invalid("%v", err)
	}
	return r, nil
}

func (s *server) compactSession(ctx context.Context, id acp.SessionId, sess *agent.Session, note string) (any, error) {
	ctx, release, err := s.beginWork(ctx, id, "compact it", true)
	if err != nil {
		return nil, err
	}
	defer release()
	r := sess.Compact(ctx, note)
	if r.Err != nil {
		if r.Cost > 0 {
			return nil, fmt.Errorf("compaction failed (the attempt cost $%.4f): %w", r.Cost, r.Err)
		}
		return nil, fmt.Errorf("compaction failed: %w", r.Err)
	}
	out := map[string]any{"before": r.Before, "after": r.After}
	if r.Skipped != "" {
		out["skipped"] = r.Skipped
		return out, nil
	}
	out["by"], out["costUSD"] = r.By, r.Cost
	s.sendUsage(context.WithoutCancel(ctx), id, sess)
	return out, nil
}

// HandleExtensionMethod serves the agent's own extension methods.
func (s *server) HandleExtensionMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == DetachMethod {
		return s.detach()
	}
	if method != BackgroundMethod && method != JobsMethod && method != ContextMethod && method != CompactMethod && method != SubsMethod && method != JoinMethod && method != JobStopMethod && method != SuggestMethod && method != RecapMethod && method != UnsteerMethod && method != RunMethod && method != UndoMethod && method != FilesMethod && method != MCPMethod && method != CopyArchiveMethod {
		return nil, acp.NewMethodNotFound(method)
	}
	var p struct {
		SessionId acp.SessionId `json:"sessionId"`
		Parent    acp.SessionId `json:"parentSessionId"`
		Note      string        `json:"note"`
		Details   bool          `json:"details"`
		Output    bool          `json:"output"`
		ID        int           `json:"id"`
		Force     bool          `json:"force"`
		Command   string        `json:"command"`
		SteerID   string        `json:"steerId"`
		Server    string        `json:"server"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, invalid("bad params: %v", err)
	}
	s.mu.Lock()
	sess := s.sessions[p.SessionId]
	listed := s.subOf[p.SessionId]
	s.mu.Unlock()
	if sess == nil && method == JoinMethod && listed != nil && listed.fork {
		// A fork listed again after a restart is on disk until it is opened.
		var err error
		if sess, err = s.get(p.SessionId); err != nil {
			return nil, err
		}
	}
	if sess == nil {
		return nil, invalid("no open session %s", p.SessionId)
	}
	switch method {
	case SubsMethod:
		return map[string][]subJSON{"subs": s.listSubs(p.SessionId)}, nil
	case ContextMethod:
		return sess.Context(), nil
	case CopyArchiveMethod:
		snapshots, err := sess.CopyArchive()
		return struct {
			Snapshots  [][]agent.CopyBlock `json:"snapshots"`
			Incomplete bool                `json:"incomplete,omitempty"`
		}{snapshots, err != nil}, nil
	case MCPMethod:
		servers, err := sess.MCPStatus(ctx, p.Server)
		if err != nil {
			return nil, invalid("%v", err)
		}
		if servers == nil {
			servers = []agent.MCPServerInfo{}
		}
		return map[string][]agent.MCPServerInfo{"servers": servers}, nil
	case CompactMethod:
		return s.compactSession(ctx, p.SessionId, sess, p.Note)
	case SuggestMethod:
		return s.aside(ctx, p.SessionId, "suggest", sess.PrepareSuggest)
	case RecapMethod:
		return s.aside(ctx, p.SessionId, "recap", func() (*agent.SuggestCall, string) { return sess.PrepareRecap(p.Force) })
	case RunMethod:
		return s.runTyped(ctx, p.SessionId, sess, p.Command)
	case UndoMethod:
		return s.undo(ctx, p.SessionId, sess)
	case FilesMethod:
		files, err := sess.Files(ctx)
		if err != nil {
			return nil, invalid("%v", err)
		}
		return map[string][]string{"files": files}, nil
	case UnsteerMethod:
		return map[string]bool{"removed": sess.Unsteer(p.SteerID)}, nil
	case JoinMethod:
		return s.joinSession(ctx, p.SessionId, sess, p.Parent, p.Note)
	case JobStopMethod:
		if err := sess.StopJobByUser(p.ID); err != nil {
			return nil, invalid("%v", err)
		}
		return map[string]int{"stopped": p.ID}, nil
	}
	if method == JobsMethod {
		jobs := sess.RunningJobs()
		if jobs == nil {
			jobs = []string{}
		}
		if p.Details {
			return map[string]any{"jobs": jobs, "details": sess.JobDetails(p.Output)}, nil
		}
		return map[string][]string{"jobs": jobs}, nil
	}
	return map[string]int{"count": sess.BackgroundCommands()}, nil
}

// Cancel stops the session's running prompt; the loop stops when it sees the
// context end.
func (s *server) Cancel(_ context.Context, n acp.CancelNotification) error {
	s.mu.Lock()
	cancel := s.cancels[n.SessionId]
	info := s.subOf[n.SessionId]
	s.mu.Unlock()
	if cancel != nil {
		if info != nil {
			info.mu.Lock()
			info.stopped = true
			info.mu.Unlock()
		}
		cancel()
	}
	return nil
}

// beginWork marks an idle session busy for work the driver asked for (a
// typed command, a compaction) and registers a cancel for it, so that
// session/cancel, a close or a delete stops it. It returns the context to run
// in and the release, which the caller must call; a busy session is refused
// with "session X is working on a prompt; <what> between prompts". With
// loadWaits a load of the session waits for the work to end, as it does for
// work that cannot be cancelled; otherwise the client is told of its end as
// of a woken turn.
func (s *server) beginWork(ctx context.Context, id acp.SessionId, what string, loadWaits bool) (context.Context, func(), error) {
	s.mu.Lock()
	if s.busy[id] {
		s.mu.Unlock()
		return nil, nil, invalid("session %s is working on a prompt; %s between prompts", id, what)
	}
	s.busy[id] = true
	if loadWaits {
		s.loadWaits[id] = true
	}
	ctx, end := s.promptContext(ctx, id)
	s.stopAsides(id)
	s.mu.Unlock()
	return ctx, func() {
		end()
		s.mu.Lock()
		delete(s.busy, id)
		delete(s.loadWaits, id)
		delete(s.waking, id)
		adopted := s.adopted[id]
		delete(s.adopted, id)
		s.mu.Unlock()
		if adopted {
			// A client that loaded the session mid-command hears of its end.
			s.notifyWoken(id, false)
		}
	}, nil
}

// promptContext is the context a prompt runs in. The SDK cancels a session's
// running prompt whenever another prompt for it arrives, which would turn
// every steer into an interrupt, so the prompt does not take its
// cancellation from the request. It ends on session/cancel (Cancel) or when
// the client disconnects, unless it asked the agent to keep running
// (DetachMethod). The caller holds s.mu.
func (s *server) promptContext(ctx context.Context, id acp.SessionId) (context.Context, func()) {
	pctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancels[id] = cancel
	go func() {
		select {
		case <-s.lost:
			cancel()
		case <-pctx.Done():
		}
	}()
	return pctx, func() {
		s.mu.Lock()
		delete(s.cancels, id)
		s.mu.Unlock()
		cancel()
	}
}

// promptParts turns the client's content blocks into the text and images of
// one user message.
func promptParts(blocks []acp.ContentBlock) (string, []llm.Image) {
	var text []string
	var images []llm.Image
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			text = append(text, b.Text.Text)
		case b.Image != nil:
			images = append(images, llm.Image{MediaType: b.Image.MimeType, Data: b.Image.Data})
		case b.ResourceLink != nil:
			text = append(text, fmt.Sprintf("[%s](%s)", b.ResourceLink.Name, b.ResourceLink.Uri))
		case b.Resource != nil && b.Resource.Resource.TextResourceContents != nil:
			r := b.Resource.Resource.TextResourceContents
			text = append(text, fmt.Sprintf("<resource uri=%q>\n%s\n</resource>", r.Uri, r.Text))
		}
	}
	return strings.Join(text, "\n\n"), images
}

func title(command string) string {
	line, _, more := strings.Cut(strings.TrimSpace(command), "\n")
	if len(line) > 120 {
		line, more = agent.CutBytes(line, 120), true
	}
	if more {
		line += " …"
	}
	return line
}

// promptUsage is a prompt's token counts in ACP's terms, where input
// includes the tokens read from and written to the cache.
func promptUsage(u llm.Usage) *acp.Usage {
	read, write := u.CacheRead, u.CacheWrite
	usage := &acp.Usage{
		InputTokens:       u.In + read + write,
		OutputTokens:      u.Out,
		CachedReadTokens:  &read,
		CachedWriteTokens: &write,
	}
	usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	return usage
}

// usageUpdate is the session's running cost and token use after a model
// call, as ACP's usage update. `size` is the session's context limit and `used` is the conversation's size and _meta has the token counts
// of all the session's calls, in the terms of promptUsage.
func usageUpdate(u agent.SessionUsage) acp.SessionUpdate {
	total := promptUsage(u.Total)
	up := &acp.SessionUsageUpdate{
		Size: u.Limit,
		Used: u.Context,
		Cost: &acp.Cost{Amount: u.Cost, Currency: "USD"},
		Meta: meta(map[string]any{"turns": u.Turns, "usage": total}),
	}
	if u.CostUnknown {
		up.Cost = nil
		up.Meta = meta(map[string]any{"turns": u.Turns, "usage": total, "costUnknown": true})
	}
	return acp.SessionUpdate{UsageUpdate: up}
}

func (s *server) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	s.prompts.Add(1)
	defer s.prompts.Done()
	// A turn a job started runs on the session the watcher holds, and only
	// while that session is still open: it never reloads a closed one.
	wakeSess, woke := ctx.Value(wakeKey{}).(*agent.Session)
	sess := wakeSess
	_, announce := ctx.Value(announceKey{}).(bool)
	announce = announce || woke
	if !woke {
		var err error
		if sess, err = s.get(p.SessionId); err != nil {
			return acp.PromptResponse{}, err
		}
	}
	var steer bool
	var steerID string
	_ = json.Unmarshal(p.Meta["steer"], &steer)
	_ = json.Unmarshal(p.Meta["steerId"], &steerID)
	var endPrompt func()
	for {
		s.mu.Lock()
		if woke && s.sessions[p.SessionId] != wakeSess {
			s.mu.Unlock()
			return acp.PromptResponse{}, errWakeBusy
		}
		steer = steer || (!announce && s.waking[p.SessionId])
		if !s.busy[p.SessionId] {
			s.busy[p.SessionId] = true
			// A turn a job started is marked with the claim itself, so the
			// mark never outlives it or covers a turn the user started.
			if announce {
				s.waking[p.SessionId] = true
			}
			// Registered with busy, so a cancel cannot fall between them.
			ctx, endPrompt = s.promptContext(ctx, p.SessionId)
			// A suggestion for this message is no longer wanted.
			s.stopAsides(p.SessionId)
			s.mu.Unlock()
			delivered(ctx, false)
			if announce {
				// Tell the client a turn it did not ask for has begun.
				s.notifyWoken(p.SessionId, true)
				defer s.notifyWoken(p.SessionId, false)
			}
			break
		}
		if woke {
			// The user's turn is running: it will take the notice.
			s.mu.Unlock()
			return acp.PromptResponse{}, errWakeBusy
		}
		if !steer {
			s.mu.Unlock()
			return acp.PromptResponse{}, invalid("session %s is already working on a prompt", p.SessionId)
		}
		text, images := promptParts(p.Prompt)
		if text == "" && len(images) == 0 {
			s.mu.Unlock()
			return acp.PromptResponse{}, invalid("a steer needs text or an image")
		}
		// A steer the client sent is the person's; one another session sent
		// (announce) is not.
		queued := sess.SteerFrom(steerID, text, images, !announce)
		s.mu.Unlock()
		if queued {
			delivered(ctx, true)
			return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
		}
		// The running prompt cannot take it (it is ending, or the session is
		// loading): wait for the session and run it as a prompt.
		select {
		case <-ctx.Done():
			return acp.PromptResponse{}, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	defer func() {
		s.mu.Lock()
		delete(s.busy, p.SessionId)
		delete(s.waking, p.SessionId)
		adopted := s.adopted[p.SessionId]
		delete(s.adopted, p.SessionId)
		s.mu.Unlock()
		if adopted && !announce {
			// A client that loaded the session mid-turn hears of its end.
			s.notifyWoken(p.SessionId, false)
		}
	}()
	defer endPrompt()
	if steerID != "" {
		// A steer that runs as a prompt of its own is past taking back too.
		s.notifySteered(p.SessionId, []string{steerID})
	}

	text, images := promptParts(p.Prompt)
	text = expandSkill(text, sess.Skills())
	s.mu.Lock()
	first := !s.prompted[p.SessionId]
	s.prompted[p.SessionId] = true
	info := s.subOf[p.SessionId]
	s.mu.Unlock()
	askable := info == nil && sess.Meta.Parent == ""
	if first && info == nil {
		s.sendCommands(context.WithoutCancel(ctx), p.SessionId, sess)
	}
	deadline, err := promptDeadline(p.Meta, time.Now())
	if err != nil {
		return acp.PromptResponse{}, err
	}
	maxCost, err := promptMaxCost(p.Meta)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	s.mu.Lock()
	memo, haveMemo := s.budgets[p.SessionId]
	s.mu.Unlock()
	ev := s.eventsFor(ctx, p.SessionId, sess, deadline, askable)
	if !askable && !woke {
		// A person prompting a fork or sub-agent is attached (a turn a job woke is not prompted by anyone, so it still refuses), so a flagged
		// command goes to them as in the main session. Only a sub-agent run
		// in the background (subs.go) has no one to ask.
		id := p.SessionId
		ev.Confirm = func(ctx context.Context, r agent.ConfirmRequest) agent.ConfirmAnswer {
			return s.askPermission(ctx, id, r)
		}
	}
	ev.MaxCost = maxCost
	// The client's own prompt is the person's message; a turn a job woke or
	// another session's message started is not.
	ev.Person = !announce
	if announce && haveMemo {
		// The woken turn has what the prompt that started the job left.
		ev.MaxCost, ev.CostBase = memo.limit, &memo.base
	}
	if info != nil {
		// A turn continued in a sub-agent: the parent is not told, but pays.
		info.setState("running")
		ev.Usage = info.watch(ev.Usage)
	}
	res, err := sess.Prompt(ctx, text, images, ev)
	s.open.clear(p.SessionId)
	s.mu.Lock()
	s.replies[p.SessionId] = reply{res.Text, res.Stop, err}
	switch {
	case !announce:
		s.budgets[p.SessionId] = promptBudget{limit: maxCost, base: res.BudgetBase, capped: res.CostLimitReached}
	case haveMemo:
		memo.capped = res.CostLimitReached
		s.budgets[p.SessionId] = memo
	}
	s.mu.Unlock()
	if info != nil {
		agent.ChargeSub(info.parentDir, sess, res.Usage, res.Cost)
		info.finish(res.Stop, err)
	}
	usage := promptUsage(res.Usage)
	// costUSD is the session's running total; promptCostUSD is this
	// prompt's alone, helper calls included.
	numbers := map[string]any{"costUSD": sess.Cost(), "promptCostUSD": res.Cost,
		"costLimitReached": res.CostLimitReached,
		"turns":            sess.Meta.Turn, "contextTokens": sess.Meta.Context,
		// Where this prompt's time went, how much of its input the cache
		// served, which tier ran it and which finish checks it flagged.
		"modelSeconds": res.ModelSeconds, "commandSeconds": res.CommandSeconds,
		"cacheReadShare": res.Usage.CacheReadShare(), "tier": sess.Meta.Tier,
		"checksFlagged": res.ChecksFlagged, "timeLimitNoteShown": res.LimitNoteShown}
	if res.CostUnknown || sess.CostUnknown() {
		// Some of it could not be priced: no figure is better than a wrong one.
		delete(numbers, "costUSD")
		delete(numbers, "promptCostUSD")
		numbers["costUnknown"] = true
	}
	if err != nil {
		// What the prompt spent before it failed goes with the error, so
		// the client can still count it.
		numbers["error"], numbers["usage"] = err.Error(), usage
		if class := llm.ClassOf(err); class != "" {
			numbers["errorClass"] = class
		}
		return acp.PromptResponse{}, acp.NewRequestError(-32603, err.Error(), numbers)
	}
	numbers["detail"] = res.Detail
	resp := acp.PromptResponse{Usage: usage, Meta: meta(numbers)}
	switch res.Stop {
	case "cancelled":
		resp.StopReason = acp.StopReasonCancelled
	case llm.StopRefusal:
		resp.StopReason = acp.StopReasonRefusal
	case llm.StopMaxTokens, llm.StopContext:
		resp.StopReason = acp.StopReasonMaxTokens
	default:
		resp.StopReason = acp.StopReasonEndTurn
	}
	return resp, nil
}

// eventsFor is the Events that send a turn's progress to the client as updates
// under session id. A prompt's updates still go out after a cancel, so the
// client sees how the stopped commands ended. askable says the client can be
// asked about a flagged command.
func (s *server) eventsFor(ctx context.Context, id acp.SessionId, sess *agent.Session, deadline time.Time, askable bool) agent.Events {
	// The bash calls of one reply run at the same time, so updates may come
	// from several goroutines; they go out one at a time.
	var sending sync.Mutex
	send := func(u acp.SessionUpdate) {
		sending.Lock()
		defer sending.Unlock()
		_ = s.update(context.WithoutCancel(ctx), acp.SessionNotification{SessionId: id, Update: u})
	}
	// What each running command found in the tree before it started.
	var snapMu sync.Mutex
	snaps := map[string]*snapshot{}
	sid := id // the call events below name their call id id
	// Each reply of the model is a message of its own: its chunks carry one
	// messageId, so a client can tell two replies in a row apart, and put a
	// chunk that follows a line of its own back where the reply is.
	var msgMu sync.Mutex
	msgID := ""
	text := func(d string) {
		msgMu.Lock()
		if msgID == "" {
			msgID = rand.Text()
		}
		m := acp.MessageId(msgID)
		msgMu.Unlock()
		u := acp.UpdateAgentMessageText(d)
		u.AgentMessageChunk.MessageId = &m
		send(u)
	}
	endMessage := func() {
		msgMu.Lock()
		msgID = ""
		msgMu.Unlock()
	}
	ev := agent.Events{
		Steered: func(ids []string) { s.notifySteered(id, ids) },
		Restored: func(text string, images []llm.Image) {
			for _, im := range images {
				send(acp.UpdateUserMessage(acp.ImageBlock(im.Data, im.MediaType)))
			}
			if text != "" {
				send(acp.UpdateUserMessageText(text))
			}
		},
		Status:   func(st string) { s.notify(StatusMethod, map[string]any{"sessionId": id, "status": st}) },
		Deadline: deadline,
		Text:     text,
		// Reasoning in the middle of a reply ends the text before it, so
		// that the text after it is shown below it.
		Thought: func(d string) {
			endMessage()
			send(acp.UpdateAgentThoughtText(d))
		},
		Discard: func(n int) {
			endMessage()
			send(acp.UpdateAgentThoughtText(fmt.Sprintf("The reply so far (%d characters) was discarded and is being sent again.\n", n)))
		},
		ToolStart: func(id, command string, timeoutS int) {
			if snap := s.diffs.before(sess, sess.Meta.Cwd); snap != nil {
				snapMu.Lock()
				snaps[id] = snap
				snapMu.Unlock()
			}
			s.open.mu.Lock()
			defer s.open.mu.Unlock()
			s.open.begin(sid, id, command, timeoutS)
			send(acp.StartToolCall(acp.ToolCallId(id), title(command),
				acp.WithStartKind(acp.ToolKindExecute),
				acp.WithStartStatus(acp.ToolCallStatusInProgress),
				acp.WithStartRawInput(map[string]any{"command": command, "timeout_s": timeoutS})))
		},
		// Each update carries all the output so far: a tool call update's
		// content replaces the content before it.
		ToolOutput: func(id, output string) {
			s.open.mu.Lock()
			defer s.open.mu.Unlock()
			s.open.output(sid, id, output)
			send(acp.UpdateToolCall(acp.ToolCallId(id),
				acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(output))})))
		},
		Usage: func(u agent.SessionUsage) {
			endMessage() // called after each reply
			send(usageUpdate(u))
		},
		ToolEnd: func(id, output string, exit int, took time.Duration) {
			status := acp.ToolCallStatusCompleted
			if exit != 0 {
				status = acp.ToolCallStatusFailed
			}
			snapMu.Lock()
			snap := snaps[id]
			delete(snaps, id)
			snapMu.Unlock()
			content := append([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(output))}, snap.after()...)
			s.open.mu.Lock()
			defer s.open.mu.Unlock()
			s.open.end(sid, id, output, exit, took, exit != 0)
			send(acp.UpdateToolCall(acp.ToolCallId(id),
				acp.WithUpdateStatus(status),
				acp.WithUpdateContent(content),
				acp.WithUpdateRawOutput(map[string]any{"exit": exit, "seconds": took.Seconds()})))
		},
		// The framework's own guidance shows as reasoning: the client sees
		// it without it becoming part of the agent's answer.
		Confirm: func(ctx context.Context, r agent.ConfirmRequest) agent.ConfirmAnswer {
			return s.askPermission(ctx, id, r)
		},
		Checks: func(a []agent.CheckAnswer) {
			if l := agent.ChecksLine(a); l != "" {
				send(acp.UpdateAgentThoughtText(l + "\n"))
			}
		},
		Tier: func(c agent.TierChoice) {
			send(acp.UpdateAgentThoughtText(c.String() + "\n"))
			if askable {
				s.sendConfigOptions(ctx, id, sess)
			}
		},
	}
	if !askable {
		ev.Confirm = nil
	}
	return ev
}

// promptBudget is the spend limit a person's prompt ran under: its dollars
// (0 for the config's), the session's spend when it began, and whether it ended
// at the limit, after which no job wakes the session until the next prompt.
type promptBudget struct {
	limit, base float64
	capped      bool
}

// wakeAllowed says whether a job's news may start a turn: not when the last
// prompt ended at its spend limit, since the turn would only say so again.
func (s *server) wakeAllowed(id acp.SessionId) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.budgets[id].capped
}

// promptMaxCost reads the spend limit a driver set for a prompt:
// _meta.maxCostUSD, dollars above 0. No limit is 0, which leaves the config's
// max_cost in force.
func promptMaxCost(m map[string]json.RawMessage) (float64, error) {
	raw, ok := m["maxCostUSD"]
	if !ok {
		return 0, nil
	}
	var usd float64
	if json.Unmarshal(raw, &usd) != nil || usd <= 0 || math.IsInf(usd, 0) || math.IsNaN(usd) {
		return 0, invalid("_meta.maxCostUSD must be a number of dollars above 0")
	}
	return usd, nil
}

// promptDeadline reads the limit a driver set for a prompt: _meta.deadline
// (RFC 3339) or _meta.timeLimitS (seconds from now). With both, the earlier
// wins. No limit is the zero time.
func promptDeadline(m map[string]json.RawMessage, now time.Time) (time.Time, error) {
	var deadline time.Time
	if raw, ok := m["deadline"]; ok {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return deadline, invalid("_meta.deadline must be an RFC 3339 time string")
		}
		t, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return deadline, invalid("_meta.deadline must be an RFC 3339 time: %v", err)
		}
		deadline = t
	}
	if raw, ok := m["timeLimitS"]; ok {
		var secs float64
		if json.Unmarshal(raw, &secs) != nil || secs <= 0 || secs > 365*86400 {
			return deadline, invalid("_meta.timeLimitS must be a number of seconds above 0")
		}
		t := now.Add(time.Duration(secs * float64(time.Second)))
		if deadline.IsZero() || t.Before(deadline) {
			deadline = t
		}
	}
	return deadline, nil
}

// Permission option ids; the client answers with one of them.
const (
	optAllowOnce    = "allow_once"
	optAllowSession = "allow_session"
	optReject       = "reject"
)

// askPermission puts a flagged command to the client. A client that does not
// support the request, fails it, or does not answer before the prompt ends
// counts as rejecting.
func (s *server) askPermission(ctx context.Context, id acp.SessionId, r agent.ConfirmRequest) agent.ConfirmAnswer {
	l := s.current()
	if l == nil {
		return agent.ConfirmUnattended
	}
	resp, err := l.conn.RequestPermission(ctx, acp.RequestPermissionRequest{
		SessionId: id,
		ToolCall: acp.ToolCallUpdate{
			ToolCallId: acp.ToolCallId(r.ID),
			Title:      acp.PatchSet("Allow: " + title(r.Command)),
			Kind:       acp.PatchSet(acp.ToolKindExecute),
			Status:     acp.PatchSet(acp.ToolCallStatusPending),
			Content: acp.PatchSet([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(
				"This command looks destructive: " + r.Reason + ".\nWorking directory: " + r.Cwd + "\n\n" + r.Command))}),
		},
		Options: []acp.PermissionOption{
			{OptionId: optAllowOnce, Name: "Allow once", Kind: acp.PermissionOptionKindAllowOnce},
			{OptionId: optAllowSession, Name: "Allow this command for the session", Kind: acp.PermissionOptionKindAllowAlways},
			{OptionId: optReject, Name: "Reject", Kind: acp.PermissionOptionKindRejectOnce},
		},
	})
	if err != nil && s.leftKept(l) && ctx.Err() == nil {
		// The client left a kept agent while the question was open, or
		// another client took over: ask that one, if there is one.
		if n := s.current(); n != nil && n != l {
			return s.askPermission(ctx, id, r)
		}
		return agent.ConfirmUnattended
	}
	if err != nil {
		// The client could not be asked (it may not support the request).
		return agent.ConfirmNoAnswer
	}
	if resp.Outcome.Selected == nil {
		return agent.ConfirmReject
	}
	switch resp.Outcome.Selected.OptionId {
	case optAllowOnce:
		return agent.ConfirmAllowOnce
	case optAllowSession:
		return agent.ConfirmAllowSession
	}
	return agent.ConfirmReject
}

// cancelAll stops every running prompt.
func (s *server) cancelAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, cancel := range s.cancels {
		cancel()
	}
}

// metaFlag says whether a request's _meta has key set to true.
func metaFlag(m acp.Meta, key string) bool {
	var b bool
	return json.Unmarshal(m[key], &b) == nil && b
}
