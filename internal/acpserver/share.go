package acpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/share"
	"github.com/chrisophus/studio-agent/internal/version"

	acp "github.com/coder/acp-go-sdk"
)

// Sharing. A kept agent has one client at a time: a second one that attaches
// takes it over. Clients that want to use the agent together connect to its
// other socket, <home>/agents/<pid>.share.sock, instead. There the agent's
// one client is a hub (internal/share), which keeps a numbered log of every
// message to and from the agent; each client reads that log and sends
// through the hub. A phone and a laptop then show the same session, a client
// that comes back reads on from where it stopped, and a permission question
// asked while nobody is connected waits for someone.
//
// The hub is made when the first sharing client connects, and takes the
// agent over like any client: one attached the plain way before it hears
// "attached elsewhere", and one that attaches the plain way after it takes
// the agent from the hub, whose clients are told their agent has gone.
//
// The protocol the clients speak is share.Serve's. A client that reads the
// log counts as someone looking; a watcher does not, and neither keeps the
// agent from exiting when it has been idle.

// Shared says how a shared agent starts.
type Shared struct {
	// Session is the session the agent is started for: its hub opens it,
	// and its clients read that in the log. "" leaves it to the first
	// client to open or make one.
	Session string
	// Kept says the clients take the agent to be one that keeps running, as
	// if they had asked for it with DetachMethod.
	Kept bool
}

// ServeShared runs an agent that is kept and shared from the start: in and
// out are its first sharing client, speaking the protocol above. The agent
// goes on when that client leaves, like one asked to with DetachMethod.
func ServeShared(ctx context.Context, cfg *config.Config, in io.Reader, out io.WriteCloser, how Shared) error {
	s := newServer(ctx, cfg)
	s.main = acp.SessionId(how.Session)
	s.keptAsked.Store(how.Kept)
	// Before OnDetach, which takes stderr away from the client that
	// started the agent: it should see why there is no socket.
	var err error
	s.listenOnce.Do(func() { err = s.listen() })
	if err != nil {
		return err
	}
	s.outlive.Do(OnDetach)
	served := make(chan struct{})
	go func() {
		defer close(served)
		s.serveShared(in, out)
		_ = out.Close()
	}()
	err = s.run(ctx)
	// A client that said bye is told what became of the agent before this
	// returns; one still connected does not hold it up.
	select {
	case <-served:
	case <-time.After(time.Second):
	}
	return err
}

// listenShared opens the socket sharing clients connect on.
func (s *server) listenShared() error {
	path := agent.SharedSocket(os.Getpid())
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	// Only the user may connect: the socket lets its client run the agent.
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return err
	}
	// Closing the listener must not unlink the path: unlistenShared does, and
	// only while the path is still this socket.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	info, err := os.Stat(path)
	if err != nil {
		_ = ln.Close()
		_ = os.Remove(path)
		return err
	}
	s.cmu.Lock()
	s.shared, s.sharedPath, s.sharedInfo = ln, path, info
	s.cmu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				if !errors.Is(err, net.ErrClosed) {
					slog.Warn("the agent's sharing socket failed", "err", err)
				}
				return
			}
			go func() {
				s.serveShared(c, c)
				_ = c.Close()
			}()
		}
	}()
	return nil
}

func (s *server) unlistenShared() {
	s.cmu.Lock()
	ln, path, info := s.shared, s.sharedPath, s.sharedInfo
	s.cmu.Unlock()
	if ln != nil {
		// Another agent in this process (a test's) may have replaced the
		// socket at the same path; it is not ours to remove then. Compare
		// before closing: while our listener is open our inode cannot be
		// freed and reused by that agent's socket, so the match is exact.
		// The path it was opened at, not what the home folder is now.
		now, err := os.Stat(path)
		ours := err == nil && info != nil && os.SameFile(info, now)
		_ = ln.Close()
		if ours {
			_ = os.Remove(path)
		}
	}
}

// hub is the hub that is the agent's client now, or nil.
func (s *server) hub() *share.Hub {
	if l := s.current(); l != nil {
		return l.hub
	}
	return nil
}

// newHub makes a hub the agent's client, in place of whoever was.
func (s *server) newHub() *share.Hub {
	// The hub writes the clients' messages on toAgent and reads the agent's
	// from fromAgent; the link is the agent's end of both.
	toAgentR, toAgentW := io.Pipe()
	fromAgentR, fromAgentW := io.Pipe()
	l := s.newLink(s.ctx, toAgentR, fromAgentW)
	// The agent goes on without the hub, as without a client that asked it to.
	l.keep.Do(func() { close(l.kept) })
	l.hub = share.New(agent.AgentsDir(), toAgentW, fromAgentR, func(int) {
		select {
		case s.changed <- struct{}{}:
		default:
		}
	})
	l.hub.Begin(s.hubBegins()...)
	l.hub.Share(sharedEvery, s.sharedState)
	s.takeOver(l)
	return l.hub
}

// sharedEvery is how often a hub reads what it tells its clients of the
// session that is no message (sharedState).
var sharedEvery = 2 * time.Second

// hubBegins are a new hub's own first messages: it greets the agent, and
// opens the agent's main session if it has one. The clients read both in the
// log, where each would otherwise have to work out whether another had sent
// them. The keys are the ones clients from before the hub did this use.
func (s *server) hubBegins() []share.Own {
	begins := []share.Own{share.OwnRequest("initialize", "initialize", map[string]any{
		"protocolVersion": acp.ProtocolVersionNumber,
		"clientInfo":      map[string]string{"name": "studio-agent-hub", "version": version.Get().String()},
		// The hub's clients show sub-agents as sessions.
		"clientCapabilities": map[string]any{"_meta": map[string]bool{"subSessions": true}},
	})}
	s.mu.Lock()
	id := s.main
	s.mu.Unlock()
	if id == "" {
		return begins
	}
	// The session keeps the directory it started in. One that cannot be
	// read is loaded all the same: the agent's answer says what is wrong.
	// _meta.title is for the clients, which show it: the agent's replay of
	// the conversation does not say it.
	var cwd, name string
	if dir, err := sessionDir(id); err == nil {
		if sum, err := agent.Peek(dir); err == nil {
			cwd, name = sum.Meta.Cwd, title(sum.Title)
		}
	}
	return append(begins, share.OwnRequest("load:"+string(id), "session/load", map[string]any{
		"sessionId": id, "cwd": cwd, "mcpServers": []any{}, "_meta": map[string]string{"title": name}}))
}

// sharedState is what a hub's clients show of a session beside its
// conversation: its sub-agents and forks, and its jobs. The session is the
// agent's main one when it has one: a client that made a new session and
// closed the old (the terminal app's /clear) moved the clients on with it,
// and the hub still names the one it was opened for. Of a session that is
// not open there are none, and the clients are told so.
func (s *server) sharedState(session string) json.RawMessage {
	id := acp.SessionId(session)
	s.mu.Lock()
	if s.main != "" {
		id = s.main
	}
	sess := s.sessions[id]
	s.mu.Unlock()
	if sess == nil {
		return json.RawMessage(`{"jobs":[],"subs":[]}`)
	}
	jobs := sess.JobDetails(false)
	if jobs == nil {
		jobs = []agent.JobDetail{}
	}
	b, err := json.Marshal(map[string]any{"subs": s.listSubs(id), "jobs": jobs})
	if err != nil {
		return nil
	}
	return b
}

// joinHub finds the hub for a sharing client, and joins it as a viewer
// unless the client only watches. It reports false when the client asked
// for a hub that is no more.
func (s *server) joinHub(hello share.Hello) (*share.Hub, bool) {
	s.hmu.Lock()
	defer s.hmu.Unlock()
	if !hello.Watch {
		// A client that joins meets the environment the agent was started
		// with; one that takes the agent to be kept is told so.
		if hello.Kept {
			s.keptAsked.Store(true)
		}
		s.noteKept()
	}
	h := s.hub()
	if hello.Hub != "" {
		// The client comes back to the hub it knows.
		if h == nil || h.ID() != hello.Hub {
			return nil, false
		}
		if hello.Watch {
			return h, true
		}
		ok := h.Join(hello.After)
		if ok {
			s.draining.Store(false)
		}
		return h, ok
	}
	if hello.Watch {
		return h, h != nil
	}
	// From the start: the hub there is, unless it has ended. Its log is
	// whole, so a client that joins late never needs a hub of its own, which
	// would take the agent from the clients already there.
	if h != nil && h.Join(-1) {
		s.draining.Store(false)
		return h, true
	}
	h = s.newHub()
	s.draining.Store(false)
	return h, h.Join(-1)
}

// byeHub is a sharing client that does not want the agent kept for it
// leaving (the terminal app, quitting without asking to keep it). With
// nobody else joined the agent ends at once, stopping its jobs and its own
// turns, unless a prompt a client sent is still unanswered: it finishes that
// and then ends (jobs do not hold it), unless a client joins first. With
// others joined it goes on. The client is told which. A hub that is no longer
// the agent's client (a plain attach took the agent) does not end it.
func (s *server) byeHub(h *share.Hub) share.Left {
	s.hmu.Lock()
	defer s.hmu.Unlock()
	left := share.Left{Viewers: h.Viewers()}
	if left.Viewers != 0 || s.hub() != h {
		return left
	}
	if h.OpenTurns() {
		slog.Info("the last client left and asked for the agent to end; it ends when the clients' turns are answered")
		left.Running = true
		s.draining.Store(true)
		select {
		case s.changed <- struct{}{}:
		default:
		}
		return left
	}
	slog.Info("the last client left and asked for the agent to end; exiting")
	left.Stopped = true
	s.stopOnce.Do(func() {
		s.lostOnce.Do(func() { close(s.lost) })
		close(s.stop)
	})
	return left
}

// serveShared serves one sharing client until it leaves or its hub ends.
func (s *server) serveShared(in io.Reader, out io.Writer) {
	s.cmu.Lock()
	path := s.sharedPath
	s.cmu.Unlock()
	share.Serve(s.ctx, in, out, path, s.joinHub, s.byeHub)
}

// setMain notes the session a client made or opened. A sub-agent's or a
// fork's, opened to look at it, is not the one a hub opens.
func (s *server) setMain(id acp.SessionId) {
	s.mu.Lock()
	if s.subOf[id] == nil {
		s.main = id
	}
	s.mu.Unlock()
}
