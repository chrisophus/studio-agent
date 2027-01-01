package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// The commands the model runs get no model keys. The helper commands (`ask`,
// `sub`, `decide`) still need a model, so while a prompt runs the session
// serves them on a unix socket: a helper started from bash sends its request
// there, and the agent, which holds the keys, makes the call and records its
// cost.

// SocketEnv names the variable that tells a helper where the socket is.
const SocketEnv = "STUDIO_AGENT_SOCKET"

// CallEnv numbers a command the agent waits for, among its session's. A helper
// sends it along, so the agent knows which command a sub-agent is at work in.
const CallEnv = "STUDIO_AGENT_CALL"

// UnavailableEnv, when set in a command's environment, says why the session
// could not serve helper commands; the helpers then answer with that.
const UnavailableEnv = "STUDIO_AGENT_NO_HELPERS"

// SessionEnv names the variable that holds the session directory.
const SessionEnv = "STUDIO_AGENT_SESSION"

// PreviousEnv names the variable that holds the directory of the earlier
// session this one continues (Options.Previous), when it has one.
const PreviousEnv = "STUDIO_AGENT_PREVIOUS"

// HelperRequest is one helper command, as a helper sends it to the agent.
type HelperRequest struct {
	// Kind is "ask", "sub", "decide", "search", or one of a session's own
	// ("send", "sessions", "about", the "job_" and "mcp_" ones).
	Kind string `json:"kind"`
	Tier string `json:"tier,omitempty"`
	// Why is the reason for running a sub-agent on the strong tier, which
	// `sub` requires.
	Why string `json:"why,omitempty"`
	// System is ask's system prompt.
	System string `json:"system,omitempty"`
	// Text is ask's prompt, search's query, sub's task, or the text decide judges.
	Text string `json:"text"`
	// Cwd is where a sub-agent works.
	Cwd       string   `json:"cwd,omitempty"`
	Questions []string `json:"questions,omitempty"`
	// Server, Tool and Args are an MCP call's: the server's name, the tool's,
	// and the arguments as JSON text. Kind is "mcp_list" (Server optional) or
	// "mcp_call".
	Server string `json:"server,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Args   string `json:"args,omitempty"`
	// N is how many results search lists.
	N int `json:"n,omitempty"`
	// Name, Watch, ID and TimeoutS are a background job's (Kind "job_start",
	// "job_list", "job_stop" or "job_wait"): Text is the command, Watch what
	// else the model wants to be told about, TimeoutS how long job_wait waits.
	Name     string `json:"name,omitempty"`
	Watch    string `json:"watch,omitempty"`
	ID       int    `json:"id,omitempty"`
	TimeoutS int    `json:"timeout_s,omitempty"`
	// To is the session `send` (Kind "send", Text the message) goes to.
	To string `json:"to,omitempty"`
	// NoWait makes `send` return once the message is delivered, and `sub` once
	// the sub-agent's job has started.
	NoWait bool `json:"nowait,omitempty"`
	// Call is the CallEnv of the command that asks; CallHelper sets it.
	Call string `json:"call,omitempty"`
}

// HelperResult is what the helper prints and whether it failed.
type HelperResult struct {
	Stdout string `json:"stdout,omitempty"`
	Stderr string `json:"stderr,omitempty"`
	Error  string `json:"error,omitempty"`
}

// SessionOnlyKinds are the helper kinds only a session can answer: outside one
// they fail with "belongs to a session". A kind that main.go sends and that is
// not here must be one RunHelper answers itself (TestEveryHelperKindIsKnown).
var SessionOnlyKinds = []string{
	"about", "send", "sessions", "browser",
	"mcp_list", "mcp_call",
	"job_start", "job_list", "job_stop", "job_wait",
}

// SessionOnlyError is the error for a request that only a session can answer
// (nil for any other): a kind in SessionOnlyKinds, or `sub -nowait`.
func SessionOnlyError(req HelperRequest) error {
	if req.Kind == "sub" && req.NoWait {
		return errors.New("sub -nowait belongs to a session: run this from a command the agent started, or leave out -nowait")
	}
	for _, k := range SessionOnlyKinds {
		if k == req.Kind {
			return fmt.Errorf("%s belongs to a session: run this from a command the agent started", strings.SplitN(k, "_", 2)[0])
		}
	}
	return nil
}

// RunHelper does what a helper command asks and records what it cost in the
// ledger of the session in dir (nothing is recorded when dir is empty).
func RunHelper(ctx context.Context, cfg *config.Config, dir string, req HelperRequest) HelperResult {
	var res HelperResult
	var err error
	switch req.Kind {
	case "ask":
		res, err = helperAsk(ctx, cfg, dir, req)
	case "search":
		res, err = helperSearch(ctx, cfg, dir, req)
	case "sub":
		if err = SessionOnlyError(req); err == nil {
			res, err = helperSub(ctx, cfg, dir, req, nil)
		}
	case "decide":
		res, err = helperDecide(ctx, cfg, dir, req)
	default:
		if err = SessionOnlyError(req); err == nil {
			err = fmt.Errorf("unknown helper %q", req.Kind)
		}
	}
	if err != nil {
		res.Error = err.Error()
	}
	return res
}

func helperAsk(ctx context.Context, cfg *config.Config, dir string, req HelperRequest) (HelperResult, error) {
	tier := req.Tier
	if tier == "" {
		tier = config.Cheap
	}
	client, err := cfg.Client(tier)
	if err != nil {
		return HelperResult{}, err
	}
	reply, err := client.Send(ctx, req.System, []json.RawMessage{client.UserMessage(req.Text, nil)}, false, llm.Events{})
	if err != nil {
		return HelperResult{}, err
	}
	charge(dir, "ask", client.Model().Model, reply.Usage, reply.Usage.Cost(client.Model().PriceOf()), nil, pricedExtra(client.Model(), map[string]any{"tier": tier}))
	res := HelperResult{Stdout: strings.TrimSpace(reply.Text) + "\n"}
	if reply.Stop != llm.StopEnd {
		return res, fmt.Errorf("the reply stopped early: %s %s", reply.Stop, reply.Detail)
	}
	return res, nil
}

// searchTiers are the tiers search tries, in order.
var searchTiers = []string{config.Cheap, config.Medium, config.Strong}

// SearchTier is the first of the cheap, medium and strong tiers that can run
// a web search, or "" when none can.
func SearchTier(cfg *config.Config) string {
	for _, t := range searchTiers {
		if m, ok := cfg.Tiers[t]; ok && m.CanSearch() {
			return t
		}
	}
	return ""
}

var searchSystem = promptText("search")

// maxSearchUses is how many searches one `search` may run.
const maxSearchUses = 3

func helperSearch(ctx context.Context, cfg *config.Config, dir string, req HelperRequest) (HelperResult, error) {
	var tiers []string
	for _, t := range searchTiers {
		if m, ok := cfg.Tiers[t]; ok && m.CanSearch() {
			tiers = append(tiers, t)
		}
	}
	if len(tiers) == 0 {
		return HelperResult{}, fmt.Errorf("search needs a tier that can search: an \"api\": \"anthropic\" tier, or an \"api\": \"openai\" or \"responses\" tier with \"search\": \"openrouter\" (none of the cheap, medium or strong tiers is one)")
	}
	n := req.N
	if n <= 0 {
		n = 5
	}
	system := searchSystem + " The current date is " + time.Now().Format("January 2, 2006") + "."
	query := fmt.Sprintf("Search the web for: %s\n\nList at most %d results.", strings.TrimSpace(req.Text), n)
	// A 403 permission_error means the tool is blocked for that tier's model;
	// the next tier is tried. Any other error ends the search.
	var blocked []string
	for _, tier := range tiers {
		client, err := cfg.Client(tier)
		if err != nil {
			return HelperResult{}, err
		}
		reply, err := client.(llm.Searcher).Search(ctx, system, query, maxSearchUses)
		if err != nil {
			if llm.ToolBlocked(err) {
				blocked = append(blocked, fmt.Sprintf("the %s tier (%s): %v", tier, client.Model().Model, err))
				continue
			}
			return HelperResult{}, err
		}
		m := client.Model()
		cost := reply.Usage.Cost(m.PriceOf()) + float64(reply.Searches)*m.FeePerSearch()
		charge(dir, "search", m.Model, reply.Usage, cost, nil, pricedExtra(m, map[string]any{"tier": tier, "searches": reply.Searches}))
		res := HelperResult{Stdout: strings.TrimSpace(reply.Text) + "\n"}
		if len(blocked) > 0 {
			res.Stderr = fmt.Sprintf("search: answered by the %s tier; %d earlier tier(s) blocked the search tool\n", tier, len(blocked))
		}
		if reply.Stop != llm.StopEnd {
			return res, fmt.Errorf("the reply stopped early: %s %s", reply.Stop, reply.Detail)
		}
		return res, nil
	}
	return HelperResult{}, fmt.Errorf("every tier that can search blocked the search tool:\n%s", strings.Join(blocked, "\n"))
}

// CheckSubTier fails when a sub-agent is to run on the strong tier without a
// reason. The auto tier counts as strong, since the decision model may pick
// strong for it; tier names are compared without regard to case.
func CheckSubTier(tier, why string) error {
	t := strings.ToLower(strings.TrimSpace(tier))
	if (t == config.Strong || t == config.Auto) && strings.TrimSpace(why) == "" {
		return fmt.Errorf("sub runs on the medium tier by default; -tier strong needs -why \"<reason>\" saying why medium will not do")
	}
	return nil
}

// SubHost is told of the sub-agents a session starts, so that a driver can
// watch and steer them.
type SubHost interface {
	// SubStart is called with the sub-agent before its first turn. It returns
	// the context the turn runs in (ending when the sub-agent is cancelled),
	// the turn's events, and a function called with how the turn ended.
	SubStart(ctx context.Context, parent, sub *Session, task, tier string) (context.Context, Events, func(text, stop string, err error) (byDriver bool))
}

// SetSubHost makes the session tell h of the sub-agents it starts.
func (s *Session) SetSubHost(h SubHost) { s.subHost = h }

// ChargeSub records in the ledger of the session in parentDir what a turn of a
// sub-agent cost.
func ChargeSub(parentDir string, sub *Session, u llm.Usage, cost float64) {
	extra := map[string]any{"tier": sub.Meta.Tier}
	if sub.CostUnknown() {
		extra["cost_unknown"] = true
	}
	charge(parentDir, "sub", sub.Meta.Tier, u, cost, nil, extra)
}

// subTaskChars is how much of the task a sub_start event keeps.
const subTaskChars = 200

func helperSub(ctx context.Context, cfg *config.Config, dir string, req HelperRequest, parent *Session) (HelperResult, error) {
	tier := strings.TrimSpace(req.Tier)
	if tier == "" {
		tier = config.Medium
	}
	why := strings.TrimSpace(req.Why)
	if err := CheckSubTier(tier, why); err != nil {
		return HelperResult{}, err
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = "."
	}
	cwd, err := checkSubCwd(dir, cwd)
	if err != nil {
		return HelperResult{}, err
	}
	opts := Options{Cwd: cwd, Tier: tier, NoHelpers: true,
		Instructions: "You were started by another agent to do one task. Your final reply is all it will see of your work."}
	if parent != nil {
		opts.Parent = parent.Meta.ID
		// A session whose gate was turned off (the TUI's -yolo) turns it off
		// for its sub-agents too, whatever the config says.
		if parent.Meta.Confirm == ConfirmOff {
			opts.Confirm = ConfirmOff
		}
	}
	s, err := New(cfg, opts)
	if err != nil {
		return HelperResult{}, err
	}
	// A command may have put a link there since the check.
	if currentSandbox() != nil && s.Meta.Box.Cwd != cwd {
		return HelperResult{}, fmt.Errorf("--sandbox: %s changed while the sub-agent was started", cwd)
	}
	// A sub-agent has no one to ask: with the gate on in the config, a flagged
	// command counts as declined, so `studio-agent sub` is no way round it.
	s.refuseUnasked = true
	if parent == nil || parent.subHost == nil {
		// No host keeps this session, so nothing else would close it: its helper
		// socket and jobs end with the call.
		defer s.Close()
	}
	ev := Events{}
	var done func(string, string, error) bool
	byDriver := false
	if parent != nil {
		task := req.Text
		if len(task) > subTaskChars {
			task = CutBytes(task, subTaskChars)
		}
		start := map[string]any{"session": s.Meta.ID, "tier": tier, "task": task}
		if parent.autoSubOffered.Load() {
			start["suggested"] = true
		}
		parent.event("sub_start", start)
		if parent.subHost != nil {
			ctx, ev, done = parent.subHost.SubStart(ctx, parent, s, req.Text, tier)
		}
		// The sub's spend is the parent's, so it gets what the parent has left.
		ev.MaxCost = parent.subLimit()
	}
	res, err := s.Prompt(ctx, req.Text, nil, ev)
	if parent != nil {
		stop := res.Stop
		if err != nil {
			stop = "error"
		}
		if done != nil {
			byDriver = done(res.Text, res.Stop, err)
		}
		end := map[string]any{"session": s.Meta.ID, "stop": stop, "turns": s.Meta.Turn, "cost": s.Cost()}
		if byDriver {
			end["by"] = "driver"
		}
		if parent.autoSubOffered.Load() {
			end["suggested"] = true
		}
		if mainCost, saved, ok := subSaving(parent, s); ok {
			end["main_cost"], end["saved_usd"] = mainCost, saved
		}
		parent.event("sub_end", end)
	}
	// The parent pays for the sub-agent whether or not it finished.
	// Record the tier that ran, which for auto is the one the decision model picked.
	ran := s.Meta.Tier
	if ran == "" {
		ran = tier
	}
	extra := map[string]any{"tier": ran}
	if s.CostUnknown() {
		extra["cost_unknown"] = true
	}
	if why != "" {
		extra["why"] = why
	}
	charge(dir, "sub", s.Meta.Tier, s.Meta.Usage, s.Cost(), nil, extra)
	if err != nil {
		return HelperResult{}, err
	}
	out := HelperResult{
		Stdout: strings.TrimSpace(res.Text) + "\n",
		Stderr: fmt.Sprintf("[sub-agent: %s, %d turns, $%.2f, session %s]\n", res.Stop, s.Meta.Turn, s.Cost(), s.Dir),
	}
	if byDriver && res.Stop == "cancelled" {
		return out, errors.New("the sub-agent was stopped by the user before it finished; do not start it again unless asked")
	}
	if res.Stop != llm.StopEnd {
		return out, fmt.Errorf("the sub-agent did not finish: %s %s", res.Stop, res.Detail)
	}
	return out, nil
}

func helperDecide(ctx context.Context, cfg *config.Config, dir string, req HelperRequest) (HelperResult, error) {
	if cfg.Decision == nil {
		return HelperResult{}, fmt.Errorf("no decision model is configured (add \"decision\" to %s)", config.Path())
	}
	var qs []decide.Question
	for i, q := range req.Questions {
		qs = append(qs, decide.Question{Name: fmt.Sprintf("q%d", i+1), Ask: q})
	}
	answers, tokens, err := decide.Ask(ctx, *cfg.Decision, req.Text, qs)
	if err != nil {
		return HelperResult{}, err
	}
	Charge(dir, "decide", cfg.Decision.Model, llm.Usage{In: tokens}, float64(tokens)*cfg.Decision.PerM/1e6, nil)
	var b strings.Builder
	for _, q := range qs {
		if p, ok := answers[q.Name]; ok {
			fmt.Fprintf(&b, "%.2f\t%s\n", p, q.Ask)
		} else {
			fmt.Fprintf(&b, "n/a\t%s\n", q.Ask)
		}
	}
	return HelperResult{Stdout: b.String()}, nil
}

// CallHelper sends req to the agent serving the socket and waits for the
// result. Closing the connection (the helper was killed) cancels the call.
func CallHelper(ctx context.Context, socket string, req HelperRequest) (HelperResult, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return HelperResult{}, fmt.Errorf("reaching the agent at %s: %w", socket, err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req.Call = os.Getenv(CallEnv)
	b, _ := json.Marshal(req)
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return HelperResult{}, fmt.Errorf("sending to the agent: %w", err)
	}
	var res HelperResult
	if err := json.NewDecoder(conn).Decode(&res); err != nil {
		if ctx.Err() != nil {
			return HelperResult{}, ctx.Err()
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return HelperResult{}, fmt.Errorf("the agent closed the connection before it answered (it stopped serving helpers, or its session ended; helper_end in its events.jsonl says which): %w", err)
		}
		return HelperResult{}, fmt.Errorf("reading the agent's answer: %w", err)
	}
	return res, nil
}

// HelpersDir is the directory of the sessions' helper sockets. A connection
// to a socket makes the connecting command that session's helper client, and
// a read-only mount does not stop it, so a box sees this directory empty and
// has only its own session's socket bound back.
func HelpersDir() string {
	return filepath.Join(Home(), "helpers")
}

// maxSocketPath is the longest unix socket path every supported system takes
// (macOS allows 104 bytes with the terminating zero, Linux 108).
const maxSocketPath = 103

// FallbackHelpersDir is where helper sockets go when the path in HelpersDir
// is too long for a socket: one private folder per user in the temporary
// directory. Like HelpersDir, every box sees it empty. The name is short, as
// macOS's own temporary directory takes 56 of the bytes in maxSocketPath.
func FallbackHelpersDir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("sa-helpers-%d", os.Getuid()))
}

// fallbackSocketName names a session's socket in FallbackHelpersDir. A session
// id is too long there, so it is a hash of the session's directory.
func fallbackSocketName(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(sum[:8]) + ".sock"
}

// ensureFallbackDir makes the fallback folder, mode 700, and refuses it when
// it is a link, is not the user's own, or is open to others: another user
// could have made it first.
func ensureFallbackDir() (string, error) {
	d := FallbackHelpersDir()
	if err := os.Mkdir(d, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	fi, err := os.Lstat(d)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory (a link or a file)", d)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return "", fmt.Errorf("%s is not owned by this user", d)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s is open to other users (mode %o)", d, fi.Mode().Perm())
	}
	return evalOr(d), nil
}

// serveHelpers listens on the session's socket until stop is called, and
// answers each helper request with ctx's lifetime. The socket is
// <id>.sock in HelpersDir, which every box sees empty (only the session's own
// socket is bound back), or in FallbackHelpersDir when that path is too long
// for a socket; a box empties that folder the same way.
func (s *Session) serveHelpers(ctx context.Context) (stop func(), err error) {
	if err := os.MkdirAll(HelpersDir(), 0o700); err != nil {
		return nil, fmt.Errorf("serving helper commands: %w", err)
	}
	name := filepath.Base(s.Dir) + ".sock"
	path := filepath.Join(evalOr(HelpersDir()), name)
	if len(path) > maxSocketPath {
		d, err := ensureFallbackDir()
		if err != nil {
			return nil, fmt.Errorf("serving helper commands: %w", err)
		}
		path = filepath.Join(d, fallbackSocketName(s.Dir))
		if len(path) > maxSocketPath {
			return nil, fmt.Errorf("serving helper commands: the socket path %s is too long (over %d bytes); use a shorter STUDIO_AGENT_HOME or TMPDIR", path, maxSocketPath)
		}
	}
	// A socket left by a process that died would block the listen.
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("serving helper commands: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.answerHelper(ctx, conn)
			}()
		}
	}()
	s.socket = path
	return func() {
		s.socket = ""
		cancel()
		ln.Close()
		wg.Wait()
		_ = os.Remove(path)
	}, nil
}

// answerHelper runs one helper request. The call is cancelled when the
// helper goes away, so a killed command does not leave a model call running.
func (s *Session) answerHelper(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	rd := bufio.NewReader(conn)
	line, err := rd.ReadBytes('\n')
	if err != nil {
		return
	}
	call := s.trackHelper()
	defer s.untrackHelper(call)
	served := ctx // ends when the session stops serving
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	hungUp := make(chan struct{})
	go func() {
		// The helper sends nothing more; a read ends when it hangs up.
		_, _ = rd.ReadByte()
		close(hungUp)
		close(call.hungUp)
		cancel()
	}()
	var req HelperRequest
	var res HelperResult
	started := time.Now()
	defer func() {
		// Why the request ended is what a dropped connection cannot say.
		f := map[string]any{"kind": req.Kind, "why": helperEndReason(served, hungUp), "seconds": time.Since(started).Seconds()}
		if res.Error != "" {
			f["error"] = res.Error
		}
		s.mcpEvent("helper_end", f)
		// Answered after the event, so a caller that reads the event log
		// next finds the request there.
		b, _ := json.Marshal(res)
		_, _ = conn.Write(append(b, '\n'))
	}()
	if err := json.Unmarshal(line, &req); err != nil {
		res.Error = "bad helper request: " + err.Error()
	} else {
		s.mcpEvent("helper_start", map[string]any{"kind": req.Kind})
		if strings.HasPrefix(req.Kind, "mcp_") {
			res = s.runMCP(ctx, req)
		} else if req.Kind == "browser" {
			res = s.runBrowser(ctx)
		} else if strings.HasPrefix(req.Kind, "job_") {
			res = s.runJob(ctx, req)
		} else if req.Kind == "send" || req.Kind == "sessions" {
			res = s.runPeers(ctx, req)
		} else if req.Kind == "about" {
			res = HelperResult{Stdout: s.about()}
		} else {
			if req.Kind == "sub" && req.NoWait {
				res = s.startSubJob(req)
			} else if req.Kind == "sub" {
				s.noteSub(call, req.Call)
				res = s.runSub(ctx, req)
			} else {
				res = RunHelper(ctx, s.cfg, s.Dir, req)
			}
		}
	}
}

// runSub is RunHelper for a sub-agent started from this session.
func (s *Session) runSub(ctx context.Context, req HelperRequest) HelperResult {
	res, err := helperSub(ctx, s.cfg, s.Dir, req, s)
	if err != nil {
		res.Error = err.Error()
	}
	return res
}

// startSubJob answers `sub -nowait`: a background job that runs the same
// command without the flag, so that `job wait`, `job stop` and the notice of its
// exit work on it as on any job. What would refuse the sub-agent is checked
// first, so the caller is told now and not by a job that fails.
func (s *Session) startSubJob(req HelperRequest) HelperResult {
	fail := func(err error) HelperResult { return HelperResult{Error: err.Error()} }
	tier, why := strings.TrimSpace(req.Tier), strings.TrimSpace(req.Why)
	if tier == "" {
		tier = config.Medium
	}
	if err := CheckSubTier(tier, why); err != nil {
		return fail(err)
	}
	if tier != config.Auto {
		if _, err := s.cfg.Client(tier); err != nil {
			return fail(err)
		}
	}
	dir := req.Cwd
	if dir == "" {
		dir = s.Meta.Cwd
	}
	dir, err := checkSubCwd(s.Dir, dir)
	if err != nil {
		return fail(err)
	}
	args := []string{"studio-agent", "sub", "-tier", tier}
	if exe, err := executable(); err == nil {
		args[0] = filepath.Base(exe)
	}
	if why != "" {
		args = append(args, "-why", why)
	}
	// The command that asked has passed the confirm gate with this task in it,
	// so the job is not put to it again.
	j, err := s.launchJob(&job{name: "sub", command: ShellJoin(append(args, "--", req.Text)), sub: true}, dir)
	if err != nil {
		return fail(err)
	}
	return HelperResult{Stdout: fmt.Sprintf("%s started: a sub-agent is at work on the task. You are told when it ends, with its reply, in a [harness] note after your command results or when `studio-agent job wait %d` returns. Carry on with work that does not need it. %s\n", j.label(), j.id, s.jobLife(j.id))}
}

// ensureHelpers starts the socket server if it is not running. A failure
// is noted for the prompt and in the events; the prompt still runs.
func (s *Session) ensureHelpers() {
	s.helpersMu.Lock()
	defer s.helpersMu.Unlock()
	if s.stopHelpers != nil {
		return
	}
	stop, err := s.serveHelpers(context.Background())
	if err != nil {
		s.noHelpers = err.Error()
		s.event("helpers_unavailable", map[string]any{"error": s.noHelpers})
		return
	}
	s.stopHelpers = stop
}

// closeHelpers ends the socket server; requests still running are cancelled
// and recorded as ended by the session closing.
func (s *Session) closeHelpers() {
	s.helpersMu.Lock()
	stop := s.stopHelpers
	s.stopHelpers = nil
	s.helpersMu.Unlock()
	if stop != nil {
		stop()
	}
}

// helperCall is one helper request being answered.
type helperCall struct {
	hungUp chan struct{} // closed when the caller hangs up
	done   chan struct{} // closed when the answer is over and logged
	// sub is the CallEnv of the foreground command a `sub` request came from
	// (guarded by helpersMu); "" for any other request.
	sub string
}

// noteSub records that c is a sub-agent at work in the foreground command call.
func (s *Session) noteSub(c *helperCall, call string) {
	s.helpersMu.Lock()
	defer s.helpersMu.Unlock()
	c.sub = call
}

// subWorking says whether a sub-agent is at work in the foreground command
// numbered call.
func (s *Session) subWorking(call string) bool {
	s.helpersMu.Lock()
	defer s.helpersMu.Unlock()
	for c := range s.helperCalls {
		if c.sub == call {
			return true
		}
	}
	return false
}

func (s *Session) trackHelper() *helperCall {
	c := &helperCall{hungUp: make(chan struct{}), done: make(chan struct{})}
	s.helpersMu.Lock()
	if s.helperCalls == nil {
		s.helperCalls = map[*helperCall]struct{}{}
	}
	s.helperCalls[c] = struct{}{}
	s.helpersMu.Unlock()
	return c
}

func (s *Session) untrackHelper(c *helperCall) {
	s.helpersMu.Lock()
	delete(s.helperCalls, c)
	s.helpersMu.Unlock()
	close(c.done)
}

// How long settleHelpers waits: for a caller's hang-up to arrive, and for a
// request whose caller hung up to wind down.
const (
	helperHangUpWait = 300 * time.Millisecond
	helperSettleWait = 10 * time.Second
)

// settleHelpers runs at the end of a prompt. The socket outlives the turn,
// but a request whose caller was one of the turn's commands, killed or
// finished, must not go on writing to the session after the prompt has
// returned: it waits for those. A caller still there (a background job's
// sub-agent) is left running.
func (s *Session) settleHelpers() {
	s.helpersMu.Lock()
	calls := make([]*helperCall, 0, len(s.helperCalls))
	for c := range s.helperCalls {
		calls = append(calls, c)
	}
	s.helpersMu.Unlock()
	deadline := time.Now().Add(helperHangUpWait)
	for _, c := range calls {
		select {
		case <-c.done:
			continue
		case <-c.hungUp:
		case <-time.After(time.Until(deadline)):
			continue
		}
		select {
		case <-c.done:
		case <-time.After(helperSettleWait):
		}
	}
}

// helperEndReason says why a helper request ended. The session's stop comes
// first: stopping closes the connection, which the reader also sees as a
// hang-up.
func helperEndReason(served context.Context, hungUp <-chan struct{}) string {
	if served.Err() != nil {
		return "session stopped serving helpers"
	}
	select {
	case <-hungUp:
		return "caller hung up"
	default:
		return "answered"
	}
}
