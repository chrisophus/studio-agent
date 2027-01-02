// Package agent is the loop: send the conversation, run the bash calls the
// model makes, append the results, repeat until it replies without a call.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/version"
)

// Events reports a turn's progress to whoever is driving the agent. Any field
// may be nil.
type Events struct {
	// Steered names the steers (by SteerID's id) just added to the
	// conversation: past taking back.
	Steered func(ids []string)
	// Restored is called for each steer that was loaded from the saved session
	// when the loop adds it to the conversation: the client never sent it to
	// this process, so it shows it as a user message.
	Restored func(text string, images []llm.Image)
	Text     func(delta string)
	Thought  func(delta string)
	// Discard is called when a failed model call had already shown chars
	// characters of text and reasoning: the reply so far was discarded and is
	// being sent again.
	Discard   func(chars int)
	ToolStart func(id, command string, timeoutS int)
	ToolEnd   func(id, output string, exit int, took time.Duration)
	// ToolOutput is called while a command runs, at most once a second and
	// only when its output has grown, with all the output so far (capped as
	// the final output is, without the status line). It is not called after
	// the command's ToolEnd. Calls for different commands may overlap.
	ToolOutput func(id, output string)
	// Usage is called after each model call that succeeded, with what the
	// session has used and spent so far, helpers included.
	Usage func(u SessionUsage)
	// Step is called after each model reply's tool calls, with the status line.
	Step func(footer string)
	// Checks is called when the decision model has answered the finish
	// checks, whether or not any was flagged.
	Checks func(answers []CheckAnswer)
	// Person says the prompt's text is a person's own message, as the
	// client sent it: not one the framework, a job or another agent wrote.
	// Only then may the gate run a flagged command that message asked for.
	Person bool
	// Status is called when the agent does something between model calls
	// that the person would otherwise see as a stall: "checking context"
	// while the decision model is asked whether to compact at the start of a
	// prompt, "compacting context" while a summary is written, and "" when
	// that ends.
	Status func(status string)
	// Tier is called when a session started with tier "auto" picks its tier,
	// and when it moves to the strong tier.
	Tier func(choice TierChoice)
	// Confirm, when set and the session's gate is on, is asked before a
	// command that looks destructive runs, and answers whether it may. It
	// must return when ctx ends. Called from several goroutines at once.
	Confirm func(ctx context.Context, req ConfirmRequest) ConfirmAnswer
	// Deadline, when not zero, is when the driver may cut this prompt. The
	// agent does not cut it itself; the model is told how much time is left.
	Deadline time.Time
	// MaxCost, when above zero, is the most this prompt may spend, in
	// dollars, helpers included. Zero means the config's max_cost.
	MaxCost float64
	// CostBase, when set, is what the session had spent when the prompt began
	// that MaxCost belongs to: a turn that continues that prompt's budget (one
	// a job wakes) passes the base Result.BudgetBase gave, so it has only what
	// that prompt left. Unset, the budget starts at the session's spend now.
	CostBase *float64
}

// SessionUsage is what a session has used and spent, at the end of a model
// call.
type SessionUsage struct {
	// Cost is in US dollars, helper and decision-model calls included.
	Cost float64
	// Total is the tokens of all the session's model calls.
	Total llm.Usage
	// Context is the conversation's size in tokens after the last reply.
	Context int64
	// Limit is the context size in tokens the session may reach.
	Limit int64
	// Turns is the number of model replies.
	Turns int
	// CostUnknown says Cost leaves out calls to a model with no price.
	CostUnknown bool
}

// Meta is what a session remembers besides the conversation.
type Meta struct {
	ID   string `json:"id"`
	Cwd  string `json:"cwd"`
	Tier string `json:"tier"`
	// Effort is the effort a driver set for the session, in place of the
	// tier's; empty for the tier's own.
	Effort  string    `json:"effort,omitempty"`
	System  string    `json:"system"`
	Created time.Time `json:"created"`
	Turn    int       `json:"turn"`
	Usage   llm.Usage `json:"usage"`
	Cost    float64   `json:"cost"`
	// CostUnknown is set once a model with no price has run in the loop: Cost
	// then leaves its calls out.
	CostUnknown bool `json:"cost_unknown,omitempty"`
	// Context is the conversation's size in tokens after the last reply.
	Context int64 `json:"context"`
	// Compactions is how many times the conversation has been compacted.
	Compactions int `json:"compactions,omitempty"`
	// Handoffs is how many times the conversation moved to a tier that speaks
	// another API, as a handoff note (see handoffTier).
	Handoffs int `json:"handoffs,omitempty"`
	// LastCallAt is when the last model call ended: the prompt cache lives
	// from then (see compactIdle).
	LastCallAt time.Time `json:"last_call_at,omitempty"`
	// ActiveMS is the time spent working, not counting waits between prompts.
	ActiveMS int64 `json:"active_ms"`
	// Setup is kept by a session started with tier "auto": until the first
	// prompt settles the tier, and after it for the move to strong.
	Setup *Setup `json:"setup,omitempty"`
	// TierChoice is how an "auto" session picked its starting tier.
	TierChoice *TierChoice `json:"tier_choice,omitempty"`
	// TierPinned is set when a driver chose the tier (SetTier): the session
	// then no longer moves to another tier by itself.
	TierPinned bool `json:"tier_pinned,omitempty"`
	// Escalated is why an "auto" session moved to the strong tier, when it did.
	Escalated string `json:"escalated,omitempty"`
	// Labels say what the session was for (see LabelKeys), so it can be
	// joined with how its ticket ended.
	Labels map[string]string `json:"labels,omitempty"`
	// Confirm is "destructive" for a session that asks before a destructive
	// command, "off" for one that never does, and empty for one that follows
	// the config.
	Confirm string `json:"confirm,omitempty"`
	// Mode is the prompt mode, "task" or "interactive" (see ModeTask).
	Mode string `json:"mode,omitempty"`
	// Instructions are the instruction files read into the system prompt.
	Instructions []InstructionFile `json:"instructions,omitempty"`
	// Skills is the skill index found when the session was created, and
	// SkillDirs the skill directories that existed then.
	Skills    []Skill  `json:"skills,omitempty"`
	SkillDirs []string `json:"skill_dirs,omitempty"`
	// Box is what the paths the sandbox opens led to when the session was
	// created (see boxPaths).
	Box *boxPaths `json:"box,omitempty"`
	// Previous is the directory of the earlier session this one continues
	// (Options.Previous), "" for a session that continues none.
	Previous string `json:"previous,omitempty"`
	// Title names the session in a list; when empty, the first user message does.
	Title string `json:"title,omitempty"`
	// Parent is the id of the session that started this one as a sub-agent
	// from inside it, "" for any other session.
	Parent string `json:"parent,omitempty"`
	// ForkedFrom is the id of the session this one was forked from, ForkedAt
	// how many messages it started with, and ForkedMark identifies the last of
	// them (see markOf), so that what the fork added can still be told apart
	// after a compaction or an edit moved the messages.
	ForkedFrom string `json:"forked_from,omitempty"`
	ForkedAt   int    `json:"forked_at,omitempty"`
	ForkedMark string `json:"forked_mark,omitempty"`
	// SideEnded is how a side thread ended (SideJoined, SideClosed), "" while
	// it is open: a restarted agent lists only the open ones.
	SideEnded string `json:"side_ended,omitempty"`
	// SideTracked says the fork is a side thread made by a build that records
	// SideEnded; without it a join in the ledger counts (see OpenSideThreads).
	SideTracked bool `json:"side_tracked,omitempty"`
	// Queued are the steers no model call has read yet. They are saved with the
	// session so a stopped process does not lose them; Load queues them again.
	Queued []QueuedSteer `json:"queued,omitempty"`
}

// QueuedSteer is a steer in meta.json.
type QueuedSteer struct {
	ID     string      `json:"id,omitempty"`
	Text   string      `json:"text"`
	Images []llm.Image `json:"images,omitempty"`
}

// Session is one conversation with its files on disk.
type Session struct {
	Dir  string
	Meta Meta
	// tierMu is held to write Meta.Tier and Meta.Effort, and by Tier and
	// Effort, which a server calls while a turn may be moving the session to
	// another tier. The goroutine that owns the session reads them without it.
	tierMu sync.Mutex

	cfg *config.Config
	// client is nil while the tier is "auto" and the first prompt has not
	// come yet.
	client   llm.Client
	messages []json.RawMessage
	// written is transcript.json as the framework last wrote it. A file that
	// differs was edited by the model.
	written []byte
	// saved is the conversation and meta.json as save last wrote them (or Load
	// read them). ForkSaved reads it while a prompt runs, so it has a lock of
	// its own.
	savedMu sync.Mutex
	saved   savedState
	// writeMu serialises the writes of transcript.json and meta.json, so an
	// idle Unsteer cannot interleave with a save on the prompt goroutine.
	writeMu sync.Mutex
	// unsaved is the prompt of the turn at work until the turn adds it to the
	// conversation and saves it: a client loading the session meanwhile
	// (while MCP servers start or the conversation is compacted) is shown it
	// after what was saved (SavedHistory). Held by savedMu.
	unsaved *llm.Part
	// socket is where helper commands reach the session while a prompt runs.
	socket string
	// EndsWithTurn says the driver ends this process, and so its background
	// jobs, when the turn ends (`studio-agent run`). Unset, the agent cannot
	// tell, and says a job may end with the turn.
	EndsWithTurn bool
	// noHelpers is why the socket could not be served, for this prompt.
	noHelpers string
	// helpersMu guards stopHelpers, which ends the socket server (nil when
	// none is running).
	helpersMu   sync.Mutex
	stopHelpers func()
	// helperCalls are the helper requests being answered (guarded by
	// helpersMu), so a prompt can wait at its end for those its commands
	// left behind (see settleHelpers).
	helperCalls map[*helperCall]struct{}
	// eventErr is set once writing the event log has failed and been reported.
	eventErr bool
	// idleKeep is the number of turns the compaction running now keeps, when
	// it is not compactKeepTurns.
	idleKeep int
	// clk is the time limit of the prompt that is running.
	clk clock
	// bud is the spend limit of the prompt that is running.
	bud   budget
	budMu sync.Mutex
	// steers are messages sent while a prompt runs; the loop takes them as
	// user input before its next model call.
	steerMu sync.Mutex
	steers  []steerMsg
	// steering is true while a prompt's loop can still take a steer.
	steering bool
	// allowed are the exact command texts the user allowed for this session.
	confirmMu sync.Mutex
	allowed   map[string]bool
	// ask is the person's latest message, for the gate to tell a command
	// they asked for from one they did not (see noteAsk). Under confirmMu.
	ask personAsk
	// people are the person's messages before the latest, newest first, and
	// gateMsgs the conversation as of the model's latest reply: the second
	// stage of the gate reads both (see shouldAsk). Under confirmMu.
	people   []string
	gateMsgs []json.RawMessage
	// made are the paths commands of this conversation made, moved the paths a
	// mv put something at (with its source): the facts of the gate's second
	// stage read them (see noteMakes). Under confirmMu.
	made, moved map[string]string
	// typed are the commands the person ran with RunTyped that the model has
	// not seen yet.
	typedMu sync.Mutex
	typed   []typedRan
	// undone tells the model what the person undid (Undo), with the next
	// prompt; typedMu guards it too. undoWhy is why the last turn could not be
	// recorded, and undoTooSlow stops trying.
	undone      []string
	undoWhy     string
	undoTooSlow bool
	// confirmNoted is set once the user has been told what the gate relies on.
	confirmNoted bool
	// refuseUnasked makes a flagged command count as declined when the driver
	// cannot be asked (a sub-agent has no one to ask).
	refuseUnasked bool
	// promptEv is the running prompt's Events, nil when none runs; a job
	// started from the helper socket is gated through it.
	promptMu sync.Mutex
	promptEv *Events
	// jobAsks numbers the confirm requests of job starts, so each has its own id.
	jobAsks atomic.Int64
	// mcpServers are the session's MCP servers (the config's and the
	// client's); mcp holds their connections once a prompt has started them.
	mcpServers []config.MCPServer
	mcpMu      sync.Mutex
	mcpStartMu sync.Mutex // one start at a time; mcpMu is not held while servers connect
	mcp        *mcpHub
	// browser is the session's headless Chromium once `studio-agent browser`
	// has started it.
	browserMu sync.Mutex
	browser   *sessionBrowser
	// browserExited is how the last dead browser ended, kept (under browserMu)
	// until a launch succeeds so a failed restart does not lose it.
	browserExited string
	// jobs are the background jobs `studio-agent job start` started, and
	// what their watchers have to say.
	jobsOnce sync.Once
	jobs     *jobSet
	// fg is the commands running in the foreground, which ctrl-b can move to jobs.
	fgMu sync.Mutex
	// fgSeq numbers the foreground commands (see CallEnv).
	fgSeq atomic.Int64
	fg    map[*fgCmd]struct{}
	// warned is set from the call that crossed the context warning level until
	// the context drops below it again; warning is the sentence the next
	// status line carries.
	warned  bool
	warning string
	// trimPending is the trim note waiting for the next tool results (see
	// checkTrim).
	trimPending string
	// autoSubPending is the hand-off note waiting for the next tool results
	// (see checkAutoSub); autoSubOffered is set once one was sent this prompt,
	// for the sub_start event.
	autoSubPending string
	autoSubOffered atomic.Bool
	// lastUsage is the last model call's tokens, for the status line.
	lastUsage llm.Usage
	// lastPromptOK is whether the last prompt ended with the model's reply,
	// not an error, a cancel or a limit; only then is a suggestion asked.
	lastPromptOK bool
	// warmPrint identifies the model and messages of the last call, which the
	// prompt cache holds (see warmNote). Empty after a resume: cold.
	warmPrint string
	// lastSent fingerprints the last model request, so the next one's event
	// can say how much of it was sent unchanged (see sentPrint).
	lastSent sentPrint
	// editNote tells the model, in the next status line, what its last
	// transcript edit removed and what it cost.
	editNote string
	// editCopy is where the conversation before the last edit was saved,
	// relative to the session directory ("" when it could not be).
	editCopy string
	// ctxInfo is what Context answers, published by publishContext under
	// ctxMu so that it can be read while a prompt runs.
	ctxMu   sync.Mutex
	ctxInfo ContextInfo
	// compactTried is Meta.Turn+1 at the last attempt to compact, so that a
	// failed attempt is not repeated before the next reply.
	compactTried int
	// handover makes the summarizing instruction ask for a hand-over note.
	handover bool
	// subHost, when set, is told of the sub-agents this session starts.
	subHost SubHost
	// peers, when set, reaches the sessions this one can send to.
	peers Peers
}

// Result is how a prompt ended.
type Result struct {
	Text   string
	Stop   string // llm.Stop* or "cancelled"
	Detail string
	// Usage is the tokens the loop's model used during this prompt, and
	// Cost what the prompt cost, helper and decision-model calls included.
	// Both are set when the prompt fails too.
	Usage llm.Usage
	Cost  float64
	// ModelSeconds is the time this prompt spent waiting for the loop's
	// model, and CommandSeconds the time running commands.
	ModelSeconds   float64
	CommandSeconds float64
	// ChecksFlagged names the finish checks this prompt flagged.
	ChecksFlagged []string
	// CostUnknown says Cost leaves out calls to a model with no price.
	CostUnknown bool
	// BudgetBase is the session's spend at the start of the budget this prompt
	// ran under (see Events.CostBase).
	BudgetBase float64
	// CostLimitReached says the prompt ended because it reached its spend limit.
	CostLimitReached bool
	// LimitNoteShown says the model was shown the note that little time was
	// left. It is false when no limit was known.
	LimitNoteShown bool
}

// Home is where sessions are kept.
func Home() string {
	if h := os.Getenv("STUDIO_AGENT_HOME"); h != "" {
		return h
	}
	if h := os.Getenv("XDG_STATE_HOME"); h != "" {
		return filepath.Join(h, "studio-agent")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "studio-agent")
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("20060102-150405-") + hex.EncodeToString(b)
}

// Options are the choices made when a session starts.
type Options struct {
	Cwd string
	// Tier runs the loop. Empty means the config's main tier; "auto" starts
	// on medium (or strong, when the decision model says the first prompt is
	// large or risky) and moves to strong on evidence.
	Tier string
	// Instructions from whoever is driving the agent, added to the system prompt.
	Instructions string
	// NoHelpers leaves the other models out of the system prompt (a
	// sub-agent does not start sub-agents of its own).
	NoHelpers bool
	// Labels are copied into meta.json; see ParseLabels and LabelsFromMeta.
	Labels map[string]string
	// Confirm is "destructive" to ask the driver before a destructive command,
	// "off" to never ask, or empty to follow the config.
	Confirm string
	// Mode is the prompt mode: "interactive" for a person at the driver, or
	// "task" (also the default when empty).
	Mode string
	// MCPServers are the client's MCP servers; they win over the config's of
	// the same name.
	MCPServers []config.MCPServer
	// Previous is the directory of an earlier session this one continues: the
	// system prompt says it is there to read from, and commands get it as
	// PreviousEnv. Its conversation is not carried over.
	Previous string
	// Parent is the id of the session starting this one as a sub-agent.
	Parent string
}

// CheckCwd refuses a working directory that is missing or not a directory.
// Every command would fail in it, with an error that names bash instead.
func CheckCwd(cwd string) error {
	fi, err := os.Stat(cwd)
	switch {
	case os.IsNotExist(err):
		return fmt.Errorf("the working directory %s does not exist", cwd)
	case err != nil:
		return fmt.Errorf("the working directory %s: %w", cwd, err)
	case !fi.IsDir():
		return fmt.Errorf("the working directory %s is not a directory", cwd)
	}
	return nil
}

// New starts a session in cwd.
func New(cfg *config.Config, o Options) (*Session, error) {
	noDecision := false
	if o.Tier == "" {
		o.Tier = cfg.Main
	}
	if o.Tier == config.Auto && cfg.Decision == nil {
		o.Tier, noDecision = cfg.Main, true
		if o.Tier == config.Auto {
			o.Tier = config.Strong
		}
	}
	if o.Confirm != "" && o.Confirm != ConfirmOff && o.Confirm != config.ConfirmDestructive {
		return nil, fmt.Errorf("confirm %q is not supported (want %q or %q)", o.Confirm, config.ConfirmDestructive, ConfirmOff)
	}
	if !ValidMode(o.Mode) {
		return nil, fmt.Errorf("mode %q is not supported (want %q or %q)", o.Mode, ModeTask, ModeInteractive)
	}
	if o.Mode == "" {
		o.Mode = ModeTask
	}
	cwd, err := filepath.Abs(o.Cwd)
	if err != nil {
		return nil, err
	}
	// The sandbox's refusal comes first: it also covers a path that is missing.
	if err := checkSandboxCwd(cwd); err != nil {
		return nil, err
	}
	if err := CheckCwd(cwd); err != nil {
		return nil, err
	}
	if o.Previous != "" {
		if !filepath.IsAbs(o.Previous) {
			return nil, fmt.Errorf("previous session %q is not an absolute path", o.Previous)
		}
		pf, err := openIn(o.Previous, "meta.json")
		if err != nil {
			return nil, fmt.Errorf("previous session %s: %w", o.Previous, err)
		}
		pf.Close()
	}
	id := newID()
	s := &Session{Dir: filepath.Join(Home(), "sessions", id), cfg: cfg}
	if !o.NoHelpers {
		// A sub-agent does not use MCP and is never closed: leave its servers unstarted.
		s.SetMCPServers(o.MCPServers)
	}
	s.Meta = Meta{ID: id, Cwd: cwd, Created: time.Now().UTC(), Labels: o.Labels, Confirm: o.Confirm, Mode: o.Mode, Previous: o.Previous, Parent: o.Parent}
	setup := Setup{Instructions: o.Instructions, NoHelpers: o.NoHelpers}
	setup.Project, s.Meta.Instructions = instructionFiles(cwd)
	var skillTotal int
	s.Meta.Skills, skillTotal, s.Meta.SkillDirs = scanSkills(skillDirs(cfg, cwd))
	s.Meta.Box = newBoxPaths(s.Meta, o.Parent == "" && !o.NoHelpers)
	if sp := skillsPrompt(s.Meta.Skills, skillTotal); sp != "" {
		if setup.Project != "" {
			setup.Project += "\n\n"
		}
		setup.Project += sp
	}
	if o.Tier == config.Auto {
		s.Meta.Tier, s.Meta.Setup = config.Auto, &setup
	} else {
		// Kept so that a driver can move the session to another tier later.
		s.Meta.Setup = &setup
		if err := s.setTier(o.Tier, setup); err != nil {
			return nil, err
		}
		if cfg.MaxCost > 0 {
			if err := s.checkPriced(); err != nil {
				return nil, err
			}
		}
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	if len(s.Meta.Instructions) > 0 {
		s.event("instructions", map[string]any{"files": s.Meta.Instructions})
	}
	if on, model := s.Confirming(); on {
		s.event("confirm", map[string]any{"mode": config.ConfirmDestructive, "decision_model": model})
	}
	if noDecision {
		s.event("tier", map[string]any{"tier": o.Tier, "reason": "tier auto but no decision model is configured"})
	}
	return s, s.save()
}

// Fork copies the session in dir into a new session that continues from the
// same point. A driver forks before a turn it may want to drop: to drop the
// turn it carries on from the fork and deletes the original. With side set
// the fork is a side thread instead, which the original outlives (see
// forkOf).
func Fork(cfg *config.Config, dir string, side bool) (*Session, error) {
	src, err := Load(cfg, dir)
	if err != nil {
		return nil, err
	}
	return forkOf(cfg, src, side)
}

// ForkTitle opens the title of a side thread, followed by the title of the
// session it came from until its first prompt, and that prompt after.
const ForkTitle = "fork: "

// forkOf writes the fork of src, a session read from src.Dir.
//
// A fork that replaces the original (side false) starts with what the
// original has spent, on the model and on helpers, and with its event log, so
// that its numbers stay those of the whole conversation. A side thread starts
// at zero with logs of its own, since the original goes on and keeps its
// spending: added up across sessions, nothing is counted twice. Either keeps
// the turn and compaction counts, which number the files copied from the
// original (out/, edits/, the compaction snapshots).
func forkOf(cfg *config.Config, src *Session, side bool) (*Session, error) {
	dir := src.Dir
	id := newID()
	s := &Session{Dir: filepath.Join(Home(), "sessions", id), Meta: src.Meta, cfg: cfg, client: src.client, messages: src.messages, mcpServers: src.mcpServers}
	s.Meta.ID = id
	s.Meta.Labels = maps.Clone(src.Meta.Labels)
	s.Meta.SideEnded, s.Meta.SideTracked = "", false
	if side {
		s.Meta.SideTracked = true
		s.Meta.Created = time.Now().UTC()
		s.Meta.Usage, s.Meta.Cost, s.Meta.CostUnknown, s.Meta.ActiveMS = llm.Usage{}, 0, false, 0
		title := src.Meta.Title
		if title == "" {
			title = firstUserText(dir)
		}
		s.Meta.Title = CutBytes(ForkTitle+strings.TrimPrefix(title, ForkTitle), maxTitle)
	}
	// A fork of a sub-agent has no one to ask either.
	s.refuseUnasked = s.Meta.Parent != ""
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	// The original may be appending to its logs (ForkSaved): a line cut
	// short is left out.
	copied := []string{watchFile}
	if !side {
		copied = append(copied, "ledger.jsonl", EventsFile)
	}
	for _, name := range copied {
		data, err := readFileIn(dir, name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		data = data[:bytes.LastIndexByte(data, '\n')+1]
		if err := os.WriteFile(filepath.Join(s.Dir, name), data, 0o600); err != nil {
			return nil, err
		}
	}
	// The transcript names files in the original's out/ and edits/. Copy
	// them and point the transcript at the copies, so the fork outlives the
	// original. This rewrites earlier messages once (one cache miss).
	for _, sub := range []string{"out", "edits", "jobs"} {
		if err := copyTree(dir, sub, filepath.Join(s.Dir, sub)); err != nil {
			return nil, err
		}
	}
	from, to := jsonEscaped(dir), jsonEscaped(s.Dir)
	s.messages = make([]json.RawMessage, len(src.messages))
	changed := -1
	for i, m := range src.messages {
		s.messages[i] = rewritePaths(m, from, to)
		if changed < 0 && !sameJSON(m, s.messages[i]) {
			changed = i
		}
	}
	if changed >= 0 && s.client != nil {
		// Reasoning written after the first rewritten message was tied to the
		// text before the rewrite, as after any edit of the transcript.
		s.messages = s.client.StripThinking(s.messages, changed)
	}
	s.Meta.ForkedFrom, s.Meta.ForkedAt, s.Meta.ForkedMark = src.Meta.ID, len(s.messages), markOf(s.messages)
	// Where the fork's own events begin, after the copied ones if any.
	s.event("fork", map[string]any{"from": src.Meta.ID, "at": s.Meta.ForkedAt, "mark": s.Meta.ForkedMark, "side": side,
		"turn": s.Meta.Turn, "parent_cost": src.Cost()})
	return s, s.save()
}

// rewritePaths replaces from with to in a message, except in the model's
// reasoning (thinking, redacted thinking, OpenAI reasoning items), which is
// signed or encrypted and must reach the API byte for byte.
func rewritePaths(m json.RawMessage, from, to string) json.RawMessage {
	sub := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte(from), []byte(to)) }
	isReasoning := func(typ json.RawMessage) bool {
		switch string(typ) {
		case `"thinking"`, `"redacted_thinking"`, `"reasoning"`:
			return true
		}
		return false
	}
	var msg map[string]json.RawMessage
	if json.Unmarshal(m, &msg) != nil || isReasoning(msg["type"]) {
		return m
	}
	for k, v := range msg {
		switch {
		case strings.HasPrefix(k, "reasoning"):
		case k == "content":
			var blocks []json.RawMessage
			if json.Unmarshal(v, &blocks) != nil {
				msg[k] = sub(v)
				continue
			}
			for i, b := range blocks {
				var bt struct {
					Type json.RawMessage `json:"type"`
				}
				if json.Unmarshal(b, &bt) != nil || !isReasoning(bt.Type) {
					blocks[i] = sub(b)
				}
			}
			msg[k], _ = json.Marshal(blocks)
		default:
			msg[k] = sub(v)
		}
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return m
	}
	return out
}

func jsonEscaped(path string) string {
	b, _ := json.Marshal(path)
	return string(b[1 : len(b)-1])
}

// copyTree copies the files under base/sub to dst; a missing base/sub is not an
// error. It reads below base with os.Root and follows no link: a link is left
// out, and a file with more than one name is an error.
func copyTree(base, sub, dst string) error {
	root, err := openDir(base, ".")
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := root.Lstat(sub); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return copyDir(root, sub, dst)
}

func copyDir(root *os.Root, dir, dst string) error {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	d, err := root.Open(dir)
	if err != nil {
		return err
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return err
	}
	for _, e := range entries {
		rel := path.Join(dir, e.Name())
		switch {
		case e.IsDir():
			fi, err := root.Lstat(rel)
			if err != nil || !fi.IsDir() {
				continue
			}
			if err := copyDir(root, rel, filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		case e.Type().IsRegular():
			f, err := openRegular(root, rel)
			if err != nil {
				return err
			}
			data, err := io.ReadAll(f)
			f.Close()
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dst, e.Name()), data, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

// Load reopens a session from its directory.
func Load(cfg *config.Config, dir string) (*Session, error) {
	data, err := readFileIn(dir, "meta.json")
	if err != nil {
		return nil, err
	}
	return open(cfg, dir, data, func() ([]byte, error) {
		return readFileIn(dir, "transcript.json")
	})
}

// open is Load with meta.json already read and the transcript from transcript.
func open(cfg *config.Config, dir string, data []byte, transcript func() ([]byte, error)) (*Session, error) {
	s := &Session{Dir: dir, cfg: cfg}
	s.SetMCPServers(nil)
	var err error
	if err := json.Unmarshal(data, &s.Meta); err != nil {
		return nil, fmt.Errorf("meta.json: %w", err)
	}
	if s.Meta.Box == nil { // saved by an earlier version
		s.Meta.Box = newBoxPaths(s.Meta, false)
	}
	if err := checkSandboxCwd(s.Meta.Box.Cwd); err != nil {
		return nil, err
	}
	if s.Meta.Tier != config.Auto {
		if s.client, err = s.newClient(s.Meta.Tier); err != nil {
			return nil, err
		}
	}
	raw, err := transcript()
	if err != nil {
		return nil, err
	}
	// A session that has had no prompt yet has an empty transcript.
	var empty []json.RawMessage
	if s.messages, err = parseTranscript(raw); err != nil && (json.Unmarshal(raw, &empty) != nil || len(empty) > 0) {
		return nil, fmt.Errorf("transcript.json: %w", err)
	}
	s.written = raw
	s.saved = savedState{transcript: raw, meta: data}
	for _, q := range s.Meta.Queued {
		// The saved id is dropped: another client may number its steers the
		// same, and this one cannot take it back or be told it was read.
		s.steers = append(s.steers, steerMsg{text: q.Text, images: q.Images, loaded: true})
	}
	// A sub-agent has no one to ask, in later turns as in its first.
	s.refuseUnasked = s.Meta.Parent != ""
	s.publishContext()
	return s, nil
}

// maxTitle is the most bytes of the first prompt kept as Meta.Title.
const maxTitle = 500

// Summary is what a session list shows of a session on disk.
type Summary struct {
	Meta    Meta
	Title   string
	Updated time.Time
}

// Peek reads only meta.json of the session in dir, and the first user
// message of the transcript when the meta holds no title. It builds no
// client and checks neither the tier's key nor the sandbox.
func Peek(dir string) (Summary, error) {
	var sum Summary
	f, err := openIn(dir, "meta.json")
	if err != nil {
		return sum, err
	}
	defer f.Close()
	if err := json.NewDecoder(f).Decode(&sum.Meta); err != nil {
		return sum, fmt.Errorf("meta.json: %w", err)
	}
	if fi, err := f.Stat(); err == nil {
		sum.Updated = fi.ModTime()
	}
	sum.Title = sum.Meta.Title
	if sum.Title == "" {
		sum.Title = firstUserText(dir)
	}
	return sum, nil
}

// firstUserText streams the transcript up to its first user message.
func firstUserText(dir string) string {
	f, err := openIn(dir, "transcript.json")
	if err != nil {
		return ""
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return ""
	}
	for dec.More() {
		var m struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if dec.Decode(&m) != nil {
			return ""
		}
		if m.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) != nil {
			var blocks []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			_ = json.Unmarshal(m.Content, &blocks)
			for _, b := range blocks {
				if (b.Type == "text" || b.Type == "input_text") && b.Text != "" {
					text = b.Text
					break
				}
			}
		}
		if text != "" {
			return text
		}
	}
	return ""
}

func (s *Session) transcriptPath() string { return filepath.Join(s.Dir, "transcript.json") }

// Messages is the conversation in the API's own format.
func (s *Session) Messages() []json.RawMessage { return s.messages }

// History is the conversation as wire-format-free parts, for showing it again.
func (s *Session) History() []llm.Part {
	if s.client == nil {
		return nil
	}
	// The turn footer is left out: it was for the model, and the client was
	// never shown it.
	var parts []llm.Part
	for _, p := range s.client.History(s.messages) {
		if p.Kind == llm.PartNote || p.Kind == llm.PartResult {
			p.Text = withoutFooter(p.Text)
			if p.Kind == llm.PartNote && p.Text == "" {
				continue
			}
		}
		parts = append(parts, p)
	}
	return parts
}

// withoutFooter is text without a turn footer as its last line.
func withoutFooter(text string) string {
	i := strings.LastIndex(text, "\n") + 1
	if !strings.HasPrefix(text[i:], footerMark) {
		return text
	}
	return strings.TrimRight(text[:i], "\n")
}

func selfName() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Base(exe)
	}
	return "studio-agent"
}

// save writes the conversation and the session's numbers. A write that is
// refused (see safefile.go) is also recorded in the event log, since many
// callers drop the error.
func (s *Session) save() error {
	err := s.saveFiles()
	if err != nil {
		s.event("write_error", map[string]any{"error": err.Error()})
	}
	return err
}

func (s *Session) saveFiles() error {
	// Published first: the in-memory state has changed even if the write fails.
	s.publishContext()
	var buf bytes.Buffer
	buf.WriteString("[\n")
	for i, m := range s.messages {
		if i > 0 {
			buf.WriteString(",\n")
		}
		buf.Write(m)
	}
	buf.WriteString("\n]\n")
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.steerMu.Lock()
	s.Meta.Queued = nil
	for _, m := range s.steers {
		s.Meta.Queued = append(s.Meta.Queued, QueuedSteer{m.id, m.text, m.images})
	}
	s.steerMu.Unlock()
	meta, err := json.MarshalIndent(s.Meta, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(s.transcriptPath(), buf.Bytes()); err != nil {
		return err
	}
	s.written = buf.Bytes()
	s.savedMu.Lock()
	s.saved = savedState{transcript: buf.Bytes(), meta: meta}
	s.savedMu.Unlock()
	return writeFile(filepath.Join(s.Dir, "meta.json"), meta)
}

// saveQueued rewrites only the queued steers in meta.json. It touches no
// session state a running prompt owns, so it is safe beside a prompt's save.
func (s *Session) saveQueued() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.savedMu.Lock()
	raw := s.saved.meta
	s.savedMu.Unlock()
	if raw == nil {
		return nil
	}
	var m Meta
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	m.Queued = nil
	s.steerMu.Lock()
	for _, q := range s.steers {
		m.Queued = append(m.Queued, QueuedSteer{q.id, q.text, q.images})
	}
	s.steerMu.Unlock()
	meta, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	s.savedMu.Lock()
	s.saved.meta = meta
	s.savedMu.Unlock()
	return writeFile(filepath.Join(s.Dir, "meta.json"), meta)
}

func writeFile(path string, data []byte) error {
	return writeFileIn(filepath.Dir(path), filepath.Base(path), data)
}

func parseTranscript(raw []byte) ([]json.RawMessage, error) {
	var msgs []json.RawMessage
	if err := json.Unmarshal(raw, &msgs); err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, errors.New("it has no messages")
	}
	for i, m := range msgs {
		var probe struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(m, &probe); err != nil || probe.Role == "" {
			return nil, fmt.Errorf("message %d is not an object with a role", i)
		}
		var c bytes.Buffer
		if err := json.Compact(&c, m); err != nil {
			return nil, err
		}
		msgs[i] = c.Bytes()
	}
	return msgs, nil
}

// readEdit returns the model's version of the conversation if it changed the
// transcript file since the framework wrote it, and how it differs from
// before: stat.firstChanged is the index of the first message that differs.
func (s *Session) readEdit(before []json.RawMessage) (edited []json.RawMessage, stat editStat, err error) {
	stat = editStat{messagesBefore: len(before), bytesBefore: len(s.written)}
	raw, rerr := readFileIn(s.Dir, "transcript.json")
	if rerr != nil {
		return nil, stat, fmt.Errorf("transcript.json could not be read (%v); the framework's copy was restored", rerr)
	}
	stat.bytesAfter = len(raw)
	if bytes.Equal(raw, s.written) {
		return nil, stat, nil
	}
	edited, perr := parseTranscript(raw)
	if perr != nil {
		return nil, stat, fmt.Errorf("your edit of transcript.json was not used: %v. The framework's copy was restored", perr)
	}
	firstDiff := 0
	for firstDiff < len(edited) && firstDiff < len(before) && sameJSON(before[firstDiff], edited[firstDiff]) {
		firstDiff++
	}
	if firstDiff == len(edited) && firstDiff == len(before) {
		return nil, stat, nil // only whitespace changed
	}
	// Reasoning is tied to the history before it: what stays with it is sent
	// exactly as it was, not as the edited file spells it (key order, escapes).
	copy(edited, before[:firstDiff])
	stat.messagesAfter, stat.firstChanged = len(edited), firstDiff
	stat.diff = diffMessages(before, edited)
	return edited, stat, nil
}

// helperCost sums what the other models cost this session.
func (s *Session) helperCost() float64 { return LedgerCost(s.Dir) }

// LedgerCost sums what the other models cost the session in dir. `ask`,
// `sub` and `decide`, the finish checks and the tier choice each append a
// line to ledger.jsonl.
func LedgerCost(dir string) float64 {
	f, err := openIn(dir, "ledger.jsonl")
	if err != nil {
		return 0
	}
	defer f.Close()
	total := 0.0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l struct {
			Cost float64 `json:"cost"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil {
			total += l.Cost
		}
	}
	return total
}

// LedgerTiers sums what the `ask` and `sub` helpers cost the session in dir,
// by the tier they ran on. Entries without a tier (the decision model, or a
// ledger from before tiers were recorded) are left out.
func LedgerTiers(dir string) map[string]float64 {
	f, err := openIn(dir, "ledger.jsonl")
	if err != nil {
		return nil
	}
	defer f.Close()
	var by map[string]float64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l struct {
			Tier string  `json:"tier"`
			Cost float64 `json:"cost"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.Tier != "" {
			if by == nil {
				by = map[string]float64{}
			}
			by[l.Tier] += l.Cost
		}
	}
	return by
}

// Usage is what the session has used and spent so far, with the context limit
// of its current model.
func (s *Session) Usage() SessionUsage {
	limit := 0
	if s.client != nil {
		limit = s.contextLimit()
	}
	return SessionUsage{Cost: s.Cost(), Total: s.Meta.Usage, Context: s.Meta.Context, Limit: int64(limit), Turns: s.Meta.Turn, CostUnknown: s.CostUnknown()}
}

// Cost is everything the session has spent, helpers included.
func (s *Session) Cost() float64 { return s.Meta.Cost + s.helperCost() }

// StopCostLimit is the stop of a prompt that ended at its spend limit.
const StopCostLimit = "cost_limit"

// StopEmpty is the stop of a prompt whose last model reply had no text and no
// command.
const StopEmpty = "empty_reply"

// StopSyntax is the stop of a prompt that ended because the model sent two
// commands in a row that are not valid shell. None of them ran.
const StopSyntax = "syntax_error"

// footerMark starts the footer.
const footerMark = "[harness] turn "

// footer is the line after a command round, for the driver and, in a task
// session, the model (see modelFooter). It has no context size: a model that
// reads a count next to a limit tends to wrap up before the compaction that
// would let it go on. The warning (watchContext) gives the size when it matters.
func (s *Session) footer() string {
	u := s.Meta.Usage
	l := s.lastUsage
	return fmt.Sprintf(footerMark+"%d | last call cached %d, written %d | total in %d (cached %d) out %d | %s | %.1f min elapsed%s%s",
		s.Meta.Turn, l.CacheRead, l.CacheWrite, u.In+u.CacheRead+u.CacheWrite, u.CacheRead, u.Out,
		s.CostText(), float64(s.Meta.ActiveMS)/60000, s.clk.field(time.Now()), s.bud.field(s.Cost()))
}

// modelFooter is what of the footer the model reads: none of it in an
// interactive session. A message the person sends during a turn comes right
// after the command results, and with the framework's text there on every step
// some models take that message for injected text. Notes still come there.
func (s *Session) modelFooter(footer string) string {
	if s.Meta.Mode == ModeInteractive {
		return ""
	}
	return footer
}

// executable finds the agent's own binary. Tests replace it with a stand-in.
var executable = os.Executable

// SetExecutable makes the agent treat the file f returns as its own binary,
// and returns a function that undoes it. Tests of other packages use it: their
// binary is not called studio-agent, so they name a link to it. Nothing in the
// environment can reach it.
func SetExecutable(f func() (string, error)) (restore func()) {
	old := executable
	executable = f
	return func() { executable = old }
}

// commandPath is the PATH the model's commands get: the directory of the
// agent's own binary first, so they can run it and whatever is installed
// beside it, then the agent's PATH. The system prompt looks tools up on it
// too. The agent's own environment is left as it is.
func commandPath() string {
	path := os.Getenv("PATH")
	dir := agentDir()
	if dir == "" {
		return path
	}
	if path == "" {
		return dir
	}
	return dir + string(os.PathListSeparator) + path
}

// agentDir is the directory of the agent's own binary, or "" when it cannot
// be found. Commands get it first on PATH even after the login shell's
// profile has put its own directories in front.
func agentDir() string {
	exe, err := executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}

// env is the environment of the commands the model runs: the agent's own,
// without any model key, with this binary first on PATH and the session's
// directory and helper socket named.
func (s *Session) env() []string {
	keys := map[string]bool{SocketEnv: true, CallEnv: true, SessionEnv: true, PreviousEnv: true, UnavailableEnv: true}
	// The session's own browser, not one the agent's environment names.
	for _, kv := range browserEnv("") {
		name, _, _ := strings.Cut(kv, "=")
		keys[name] = true
	}
	for _, k := range s.cfg.KeyEnvs() {
		keys[k] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if keys[name] {
			continue
		}
		if name == "PATH" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PATH="+commandPath())
	env = append(env, SessionEnv+"="+s.Dir)
	if s.Meta.Previous != "" {
		env = append(env, PreviousEnv+"="+s.Meta.Previous)
	}
	if s.socket != "" {
		env = append(env, SocketEnv+"="+s.socket)
	}
	if s.noHelpers != "" {
		env = append(env, UnavailableEnv+"="+strings.ReplaceAll(s.noHelpers, "\n", " "))
	}
	if url := s.browserURL(); url != "" {
		env = append(env, browserEnv(url)...)
	}
	return env
}

// notRun is the result of a call that a cancel stopped before it started.
const notRun = "[stopped: the turn was cancelled before this command ran]"

// runCalls runs the bash calls of one reply at the same time, at most
// cfg.MaxParallel at once, and returns their outputs in call order. exits[i]
// is nil for a call whose command never ran. ToolStart is called for every
// call before any ToolEnd; ToolEnd is called from the goroutine that ran the
// call, as it finishes. busy is the wall time during which at least one
// command was running: parallel commands count once, and the time every call
// waited at the confirm gate does not count.
func (s *Session) runCalls(ctx context.Context, calls []llm.ToolCall, ev Events) (outputs []string, exits []*int, busy time.Duration, syntax []string) {
	outputs = make([]string, len(calls))
	exits = make([]*int, len(calls))
	syntax = make([]string, len(calls)) // parse error of a call the gate refused as malformed
	limit := s.cfg.MaxParallel
	if limit < 1 {
		limit = config.DefaultMaxParallel
	}
	browserNote := s.browserFor(ctx, calls, ev)
	env := s.env()
	first := agentDir()
	var started []int
	for i, call := range calls {
		switch {
		case call.Bad != "":
			outputs[i] = "[harness] " + call.Bad
		case ctx.Err() != nil:
			outputs[i] = notRun
		default:
			if ev.ToolStart != nil {
				ev.ToolStart(call.ID, call.Command, s.timeout(call))
			}
			started = append(started, i)
		}
	}
	// limit workers take the calls in order, so with a limit of 1 they run
	// one after another as written.
	took := make([]time.Duration, len(calls))
	runs := make([]bashRun, len(calls))
	began := make([]time.Time, len(calls))
	ended := make([]time.Time, len(calls))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(limit, len(started)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				call := calls[i]
				// t0 starts when the gate has answered: the wait for the
				// person is on the confirm event (waited_seconds), not in
				// the command's seconds. A call that never runs has none.
				var t0 time.Time
				out, exit := notRun, -1
				// A cancel while the call waited its turn means it never runs.
				// A command the user declined (or that a cancel caught while
				// the user was asked) never runs and has no exit code.
				refused, note := "", ""
				if ctx.Err() == nil {
					refused, note, syntax[i] = s.gateTurn(ctx, call, ev)
				}
				if refused != "" && ctx.Err() == nil {
					out = refused
				} else if ctx.Err() == nil {
					t0 = time.Now()
					madeP, movedP := s.noteMakes(call.Command, s.Meta.Cwd)
					var progress func(string)
					if ev.ToolOutput != nil {
						progress = func(out string) { ev.ToolOutput(call.ID, out) }
					}
					log := filepath.Join(s.Dir, "out", fmt.Sprintf("%04d-%d.log", s.Meta.Turn, i))
					fg, env := s.foreground(env)
					// Planned now, not once for the reply: an earlier call may
					// have changed what the box's paths lead to.
					out, exit, runs[i] = runBash(ctx, call.Command, s.Meta.Cwd, first, s.sandboxBox(), s.timeout(call), env, log, progress, fg, s.adoptJob)
					s.delFg(fg)
					s.settleMakes(madeP, movedP, exit)
					took[i] = time.Since(t0)
					began[i], ended[i] = t0, t0.Add(took[i])
					exits[i] = &exit
				}
				if exits[i] != nil {
					out += s.clk.usage(t0, s.timeout(call), time.Now())
					if note != "" {
						out = note + "\n" + out
					}
				}
				if browserNote != "" && i == started[0] {
					out = browserNote + "\n" + out
				}
				outputs[i] = out
				if ev.ToolEnd != nil {
					var ran time.Duration
					if !t0.IsZero() {
						ran = time.Since(t0)
					}
					ev.ToolEnd(call.ID, out, exit, ran)
				}
			}
		}()
	}
	for _, i := range started {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	// The event log gets the commands in call order, from this goroutine.
	for i, call := range calls {
		if exits[i] != nil {
			s.commandEvent(call.Command, took[i], *exits[i], runs[i], "")
		}
	}
	return outputs, exits, unionTime(began, ended), syntax
}

// unionTime is the total time covered by the intervals [began[i], ended[i]];
// a zero began is an interval that never happened.
func unionTime(began, ended []time.Time) time.Duration {
	var idx []int
	for i := range began {
		if !began[i].IsZero() {
			idx = append(idx, i)
		}
	}
	slices.SortFunc(idx, func(a, b int) int { return began[a].Compare(began[b]) })
	var total time.Duration
	var end time.Time
	for _, i := range idx {
		b := began[i]
		if b.Before(end) {
			b = end
		}
		if ended[i].After(b) {
			total += ended[i].Sub(b)
			end = ended[i]
		}
	}
	return total
}

// foreground registers a command about to run in the foreground, so that the
// user can move it to the background, and returns its environment: env and
// CallEnv, by which its helper requests are known. At its timeout it becomes a
// job if a sub-agent is at work in it, since a kill would cancel the sub-agent.
// The caller ends it with delFg.
func (s *Session) foreground(env []string) (*fgCmd, []string) {
	id := strconv.FormatInt(s.fgSeq.Add(1), 10)
	fg := newFgCmd()
	fg.keep = func() bool { return s.subWorking(id) }
	s.addFg(fg)
	return fg, append(slices.Clip(env), CallEnv+"="+id)
}

func (s *Session) addFg(f *fgCmd) {
	s.fgMu.Lock()
	defer s.fgMu.Unlock()
	if s.fg == nil {
		s.fg = map[*fgCmd]struct{}{}
	}
	s.fg[f] = struct{}{}
}

func (s *Session) delFg(f *fgCmd) {
	s.fgMu.Lock()
	defer s.fgMu.Unlock()
	delete(s.fg, f)
}

// BackgroundCommands asks every command running in the foreground to become
// a job (the user's ctrl-b). It returns how many it asked.
func (s *Session) BackgroundCommands() int {
	s.fgMu.Lock()
	defer s.fgMu.Unlock()
	for f := range s.fg {
		f.background()
	}
	return len(s.fg)
}

// timeout is the call's timeout in seconds, or the config's default.
func (s *Session) timeout(call llm.ToolCall) int {
	if call.TimeoutS == 0 {
		return s.cfg.DefaultTimeoutS
	}
	return call.TimeoutS
}

type steerMsg struct {
	id     string // the client's name for it, for Unsteer; may be empty
	text   string
	images []llm.Image
	loaded bool // read from the saved session: no client has seen it yet
	person bool // a person's own message (see SteerFrom)
}

// Steer queues a user message for the prompt that is running. The loop adds
// it before its next model call; nothing in flight is cancelled. It reports
// false, queuing nothing, when no prompt can take it (none is running, or its
// loop has just finished): the caller then sends the text as a prompt.
func (s *Session) Steer(text string, images []llm.Image) bool {
	return s.SteerID("", text, images)
}

// SteerID is Steer with the client's name for the message, which Unsteer
// takes and Events.Steered reports.
func (s *Session) SteerID(id, text string, images []llm.Image) bool {
	return s.SteerFrom(id, text, images, false)
}

// SteerFrom is SteerID that says whether a person wrote the message, as
// Events.Person says it of a prompt.
func (s *Session) SteerFrom(id, text string, images []llm.Image, person bool) bool {
	s.steerMu.Lock()
	defer s.steerMu.Unlock()
	if !s.steering {
		return false
	}
	s.steers = append(s.steers, steerMsg{id: id, text: text, images: images, person: person})
	return true
}

// Unsteer takes back a queued steer the model has not seen yet. It says false
// when there is none by that id: the loop has added it to the conversation,
// or it never queued.
func (s *Session) Unsteer(id string) bool {
	if id == "" {
		return false
	}
	s.steerMu.Lock()
	for i, m := range s.steers {
		if m.id == id {
			s.steers = append(s.steers[:i:i], s.steers[i+1:]...)
			idle := !s.steering
			s.steerMu.Unlock()
			s.event("unsteer", map[string]any{"length": len(m.text)})
			if idle {
				// No prompt will save it: the saved copy must not come back.
				_ = s.saveQueued()
			}
			return true
		}
	}
	s.steerMu.Unlock()
	return false
}

// closeSteering ends the prompt's intake of steers. With onlyIfEmpty it does
// nothing, and says false, when a steer is waiting.
func (s *Session) closeSteering(onlyIfEmpty bool) bool {
	s.steerMu.Lock()
	defer s.steerMu.Unlock()
	if onlyIfEmpty && len(s.steers) > 0 {
		return false
	}
	s.steering = false
	return true
}

// HasQueued says whether steers wait that no prompt is running to read: the
// last prompt ended before a model call took them, or the session was loaded
// with them saved. A driver that finds the session idle starts a turn, which
// takes them first.
func (s *Session) HasQueued() bool {
	s.steerMu.Lock()
	defer s.steerMu.Unlock()
	return !s.steering && len(s.steers) > 0
}

func (s *Session) steerPending() int {
	s.steerMu.Lock()
	defer s.steerMu.Unlock()
	return len(s.steers)
}

// drainSteers adds the queued messages to the conversation, in order, and
// returns them with the ids of those that had one. iteration is the model call
// they join.
func (s *Session) drainSteers(iteration int) ([]json.RawMessage, []string, []steerMsg) {
	s.steerMu.Lock()
	q := s.steers
	s.steers = nil
	s.steerMu.Unlock()
	var added []json.RawMessage
	var ids []string
	var restored []steerMsg
	for _, m := range q {
		if m.loaded {
			restored = append(restored, m)
		}
		if m.id != "" {
			ids = append(ids, m.id)
		}
		s.noteAsk(m.text, m.person)
		msg := s.client.UserMessage(m.text, m.images)
		added = append(added, msg)
		s.messages = append(s.messages, msg)
		s.event("steer", map[string]any{"length": len(m.text), "iteration": iteration})
	}
	return added, ids, restored
}

// Prompt gives the session a user message and runs the loop until the model
// replies without calling a tool. A cancelled context stops it at once and
// leaves the conversation in a state the next prompt can continue from.
func (s *Session) Prompt(ctx context.Context, text string, images []llm.Image, ev Events) (res Result, err error) {
	s.steerMu.Lock()
	s.steering = true
	s.steerMu.Unlock()
	usageBefore, costBefore := s.Meta.Usage, s.Cost()
	started := time.Now()
	defer s.beginUndo(text)()
	var modelTime, commandTime time.Duration
	flagged := []string{}
	s.event("prompt", map[string]any{"phase": "start", "commit": version.Get().Commit})
	s.promptMu.Lock()
	s.promptEv = &ev
	s.promptMu.Unlock()
	unsaved := llm.Part{Kind: llm.PartUser, Text: text, Images: images}
	if strings.HasPrefix(text, "[harness]") && len(images) == 0 {
		// Shown as the framework's note, as History shows it once saved.
		unsaved.Kind = llm.PartNote
	}
	s.setUnsaved(&unsaved)
	defer s.setUnsaved(nil)
	defer func() {
		s.promptMu.Lock()
		s.promptEv = nil
		s.promptMu.Unlock()
		res.Usage = s.Meta.Usage.Minus(usageBefore)
		res.Cost = s.Cost() - costBefore
		res.ModelSeconds, res.CommandSeconds = modelTime.Seconds(), commandTime.Seconds()
		res.ChecksFlagged = flagged
		res.LimitNoteShown = s.clk.noted
		res.CostUnknown = s.CostUnknown()
		s.clk = clock{}
		s.budMu.Lock()
		res.BudgetBase = s.bud.base
		s.bud = budget{}
		s.budMu.Unlock()
		end := map[string]any{"phase": "end", "stop": res.Stop, "seconds": time.Since(started).Seconds(),
			"usage": res.Usage, "cost": res.Cost}
		if err != nil {
			end["stop"], end["error"] = "error", err.Error()
		}
		s.lastPromptOK = err == nil && res.Stop == llm.StopEnd
		s.noteAsk("", false) // a later turn's commands answer to its own prompt
		s.closeSteering(false)
		s.turnEnded()
		if n := s.steerPending(); n > 0 {
			s.event("steer_kept", map[string]any{"count": n, "note": "queued after the last model call; saved, and run as a turn by a driver that keeps going (HasQueued)"})
			if err := s.save(); err != nil {
				s.event("steer_kept_save_failed", map[string]any{"error": err.Error()})
			}
		}
		s.event("prompt", end)
	}()
	s.clk = clock{start: started, deadline: ev.Deadline}
	s.budMu.Lock()
	s.bud = budget{limit: ev.MaxCost, base: costBefore}
	if ev.CostBase != nil {
		s.bud.base = *ev.CostBase
	}
	if s.bud.limit <= 0 {
		s.bud.limit = s.cfg.MaxCost
	}
	s.budMu.Unlock()
	if t := strings.TrimSpace(text); t != "" {
		// Kept in meta.json, so a list needs no transcript and the title
		// outlives a compaction. A side thread is named by its first prompt.
		switch {
		case s.Meta.Title == "":
			s.Meta.Title = CutBytes(t, maxTitle)
		case s.sideUnprompted():
			s.Meta.Title = CutBytes(ForkTitle+t, maxTitle)
		}
	}
	base := s.Meta.ActiveMS
	tick := func() { s.Meta.ActiveMS = base + time.Since(started).Milliseconds() }

	if s.client == nil {
		if err := s.chooseTier(ctx, text, ev); err != nil {
			if ctx.Err() != nil {
				return Result{Stop: "cancelled"}, nil
			}
			return Result{}, err
		}
	}
	if s.bud.known() {
		if err := s.checkPriced(); err != nil {
			return Result{}, err
		}
	}
	if !s.confirmNoted {
		s.confirmNoted = true
		if note := s.ConfirmNote(); note != "" && ev.Confirm != nil && ev.Thought != nil {
			ev.Thought(note + "\n")
		}
	}
	s.ensureMCP(ctx, ev)
	// The socket outlives the turn: a sub-agent or job started in this turn
	// still has to reach the session when the turn is over. Close ends it.
	s.ensureHelpers()
	defer func() { s.noHelpers = "" }()
	defer s.settleHelpers()
	// What happened while the agent was idle comes with the prompt, in messages
	// of its own before it: the harness's words in one block with the person's
	// can make the model doubt who wrote the request.
	request := text
	s.noteAsk(text, ev.Person)
	var notes []string
	if note := s.jobNote(); note != "" {
		if strings.HasPrefix(request, "[harness]") {
			// The harness started this turn for the news. Its line says
			// nothing: the summary keeps what the news needs.
			text = strings.TrimRight(text, "\n") + "\n\n" + strings.TrimRight(note, "\n")
			request = note
		} else {
			notes = append(notes, note)
		}
	}
	notes = append(notes, s.undoneNote(), s.typedNote())
	s.compactIdle(ctx, request, ev)
	s.checkTrim(ctx)
	s.autoSubPending = ""
	s.autoSubOffered.Store(false)
	for _, note := range notes {
		if note = strings.TrimRight(note, "\n"); note != "" {
			s.messages = append(s.messages, s.client.UserMessage(note, nil))
		}
	}
	s.messages = append(s.messages, s.client.UserMessage(text, images))
	promptFirst := s.messages[len(s.messages)-1]
	if err := s.save(); err != nil {
		return Result{}, err
	}
	s.setUnsaved(nil)
	// cmds feeds the finish checks, which run at most once per prompt so
	// that a second finish always ends it.
	var cmds []Ran
	checked := false
	// held is the reply a finish check flagged; answering is true until the
	// model runs a tool after the note, so a reply that only answers the check
	// is logged and held stays the reply the requester sees.
	held, answering := "", false
	// jobsTold: a finish with a job still running is told so once per prompt.
	jobsTold := false

	// fallback is the conversation to return to if the API refuses one the
	// model edited.
	var fallback []json.RawMessage
	// edit describes the edit fallback undoes, for the event log.
	var edit editStat
	// editCommands are the commands behind the results the edit removed;
	// they are watched once the edit is adopted.
	var editCommands []string
	strippedAll := false
	// What an auto session moves to the strong tier on, counted per prompt.
	failures := map[string]int{}
	syntaxRounds := 0 // command rounds in a row that were only syntax errors
	promptTurns := 0
	for {
		if added, ids, restored := s.drainSteers(promptTurns + 1); len(added) > 0 {
			if fallback != nil {
				// A refused edit returns to the fallback; it must keep the steer.
				fallback = append(fallback, added...)
			}
			if err := s.save(); err != nil {
				return Result{}, err
			}
			if len(ids) > 0 && ev.Steered != nil {
				ev.Steered(ids)
			}
			if ev.Restored != nil {
				for _, m := range restored {
					ev.Restored(m.text, m.images)
				}
			}
		}
		if reason := s.escalation(failures, promptTurns); reason != "" {
			kept, err := s.escalate(reason, ev)
			if err != nil {
				return Result{}, err
			}
			if fallback != nil && !kept {
				// The fallback holds the medium model's reasoning blocks too.
				fallback = s.client.StripThinking(fallback, 0)
			}
		}
		if s.compactIfDue(ctx, ev) && fallback != nil {
			// The conversation the edit would fall back to is gone.
			s.editEvent("unsettled", edit, nil)
			fallback = nil
		}
		plan := s.bud.plan(s.client.Model(), s.Meta.Context, s.Cost())
		if plan.stop {
			msg := s.bud.limitReply(s.Cost(), s.CostUnknown())
			s.event("cost_limit", map[string]any{"limit": s.bud.limit, "spent": s.Cost() - s.bud.base})
			if ev.Text != nil {
				ev.Text(msg)
			}
			s.closeSteering(false)
			return Result{Text: msg, Stop: StopCostLimit, CostLimitReached: true}, s.save()
		}
		callCtx := ctx
		if plan.cap > 0 {
			callCtx = llm.CapMaxTokens(ctx, plan.cap)
			s.event("max_tokens_cut", map[string]any{"max_tokens": plan.cap, "limit": s.bud.limit})
		}
		call := &modelCall{start: time.Now(), prefix: s.fingerprint()}
		// After a check's note the reply's text is held back: it may be only
		// an answer to the check, which the requester must not see.
		var buf strings.Builder
		emit, discard := ev.Text, ev.Discard
		if answering && ev.Text != nil {
			emit = func(d string) { buf.WriteString(d) }
			discard = func(int) { buf.Reset() }
		}
		reply, err := s.client.Send(callCtx, s.Meta.System, s.messages, true, call.events(emit, ev.Thought, discard))
		// isAnswer: the model marked this reply as only disputing the check.
		isAnswer := answering && err == nil && len(reply.Calls) == 0 && reply.Stop == llm.StopEnd &&
			strings.HasPrefix(strings.TrimSpace(reply.Text), CheckWrongMarker)
		if answering && ev.Text != nil && !isAnswer && buf.Len() > 0 {
			ev.Text(buf.String())
		}
		took := time.Since(call.start)
		modelTime += took
		tick()
		s.modelEvent(call, took, reply, err)
		if fallback != nil {
			// The request after an edit settles it: refused when the API
			// answers 400, adopted otherwise.
			var apiErr *llm.APIError
			switch {
			case err == nil:
				s.editEvent("adopted", edit, reply)
				s.editNote = editPayoff(edit, reply, s.client.Model().PriceOf())
				if s.editNote != "" && s.editCopy != "" {
					s.editNote = strings.TrimSuffix(s.editNote, ".\n") + ". The conversation before the edit is in $" + SessionEnv + "/" + s.editCopy + ", and each command's full output stays in $" + SessionEnv + "/out.\n"
				}
				s.watchEdit(editCommands)
			case errors.As(err, &apiErr) && apiErr.Status == 400 && apiErr.Class() != llm.ClassUsageLimit && ctx.Err() == nil:
				s.editEvent("refused", edit, nil)
			default:
				// A network error, a server error or a cancel says nothing
				// of the edit: it stays in the transcript, unmeasured.
				s.editEvent("unsettled", edit, nil)
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				_ = s.save()
				return Result{Stop: "cancelled"}, nil
			}
			var apiErr *llm.APIError
			// A spent usage limit is also a 400, but says nothing of the
			// conversation.
			if errors.As(err, &apiErr) && apiErr.Status == 400 && apiErr.Class() != llm.ClassUsageLimit {
				switch {
				case fallback != nil:
					s.messages = append(fallback, s.client.UserMessage(
						"[harness] The API refused the conversation after your edit of transcript.json, so the edit was undone. It said: "+apiErr.Body, nil))
					fallback = nil
					_ = s.save()
					continue
				case !strippedAll && (strings.Contains(apiErr.Body, "thinking") || strings.Contains(apiErr.Body, "reasoning_details")):
					// Earlier reasoning no longer matches the history (an
					// edit, or a different model). Drop it once and go on.
					s.messages = s.client.StripThinking(s.messages, 0)
					strippedAll = true
					_ = s.save()
					continue
				}
			}
			_ = s.save()
			return Result{}, err
		}
		fallback = nil
		s.Meta.Turn++
		promptTurns++
		s.Meta.Usage.Add(reply.Usage)
		s.lastUsage = reply.Usage
		s.Meta.Cost += reply.Usage.Cost(s.client.Model().PriceOf())
		if !s.client.Model().PriceKnown() {
			s.Meta.CostUnknown = true
		}
		s.Meta.Context = reply.Context()
		s.Meta.LastCallAt = time.Now()
		s.warmPrint = s.printOf(s.messages)
		s.watchContext()
		if ev.Usage != nil {
			ev.Usage(SessionUsage{Cost: s.Cost(), Total: s.Meta.Usage, Context: s.Meta.Context, Limit: int64(s.contextLimit()), Turns: s.Meta.Turn, CostUnknown: s.CostUnknown()})
		}
		if reply.Stop == llm.StopRefusal && len(reply.Calls) > 0 {
			// No command of a refused reply runs, whatever API it came from, and
			// a call cannot stay in the conversation without its result.
			reply.Message, reply.Calls = nil, nil
		}
		before := s.messages
		if len(reply.Message) > 0 {
			s.messages = append(append([]json.RawMessage(nil), before...), reply.Message)
		}
		s.noteConvo()
		s.publishContext()

		if len(reply.Calls) == 0 {
			if reply.Stop == llm.StopMaxTokens {
				s.messages = append(s.messages, s.client.UserMessage(
					"[harness] Your reply reached the output limit and was cut off. Continue from where it stopped.", nil))
				_ = s.save()
				continue
			}
			if reply.Stop == llm.StopEnd && strings.TrimSpace(reply.Text) == "" {
				// The turn ended with no answer. The reply is not kept: the
				// next one would be written after an empty turn.
				s.messages = before
				s.event("empty_reply", nil)
				if !s.closeSteering(true) {
					// A message that came as the turn ended is answered next.
					_ = s.save()
					continue
				}
				err := s.save()
				if answering && held != "" {
					// It was only to answer a finish check.
					return Result{Text: held, Stop: reply.Stop}, err
				}
				return Result{Stop: StopEmpty, Detail: "the model ended its turn with no text and no command"}, err
			}
			if !jobsTold && reply.Stop == llm.StopEnd {
				jobsTold = true
				if note := s.runningJobsNote(); note != "" {
					s.messages = append(s.messages, s.client.UserMessage(note, nil))
					if err := s.save(); err != nil {
						return Result{}, err
					}
					continue
				}
			}
			if !checked && reply.Stop == llm.StopEnd {
				checked = true
				note, names := s.finishChecks(ctx, text, reply.Text, cmds, ev)
				flagged = append(flagged, names...)
				tick()
				if note != "" {
					s.messages = append(s.messages, s.client.UserMessage(note, nil))
					held, answering = reply.Text, true // answer to the note is held back
					if err := s.save(); err != nil {
						return Result{}, err
					}
					continue
				}
			}
			if reply.Stop == llm.StopEnd && !s.closeSteering(true) {
				// Sent as the turn ends: it starts the next iteration.
				_ = s.save()
				continue
			}
			s.closeSteering(false)
			err := s.save()
			if isAnswer && held != "" {
				s.event("check_reply", map[string]any{"text": reply.Text})
				return Result{Text: held, Stop: reply.Stop, Detail: reply.Detail}, err
			}
			return Result{Text: reply.Text, Stop: reply.Stop, Detail: reply.Detail}, err
		}

		// The calls run at the same time, so their time is the wall time
		// during which one of them ran, not the sum and not the wait at the
		// confirm gate.
		answering = false
		outputs, exits, busy, syntaxErrs := s.runCalls(ctx, reply.Calls, ev)
		commandTime += busy
		s.noteRereads(reply.Calls, exits)
		for i, call := range reply.Calls {
			if exits[i] != nil {
				cmds = append(cmds, Ran{call.Command, *exits[i]})
				if *exits[i] != 0 {
					failures[call.Command]++
				}
			}
		}
		cancelled := ctx.Err() != nil
		tick()
		s.checkAutoSub(ctx, promptTurns, promptFirst)

		note := ""
		edited, stat, editErr := s.readEdit(before)
		if editErr != nil {
			note = "[harness] " + editErr.Error() + ".\n"
			s.editEvent("unusable", stat, nil)
		}
		if edited != nil {
			s.trimPending = ""
			edit = stat
			edit.contextBefore = s.Meta.Context
			editCommands = editCommands[:0:0]
			cmds := s.commandsOf(before)
			for _, id := range stat.diff.resultIDs {
				if c, ok := cmds[id]; ok {
					editCommands = append(editCommands, c)
				}
			}
			// Keep the unedited conversation in case the API refuses this one.
			fallback = append(append([]json.RawMessage(nil), s.messages...),
				s.client.ToolResults(reply.Calls, outputs, "")...)
			// Keep it on disk too, so the model can look up what it removed.
			s.editCopy = s.saveBeforeEdit(fallback)
			withReply := append(edited, reply.Message)
			// Reasoning written after the first changed message was tied to
			// the old history and would be refused.
			s.messages = s.client.StripThinking(withReply, stat.firstChanged)
		}
		if n := s.clk.note(time.Now()); n != "" {
			note += n
		}
		note += s.bud.note(s.Cost())
		note += s.takeWarning()
		if edited == nil {
			// After an edit the context figure is stale until the next call.
			note += s.takeTrimNote()
		}
		note += s.takeAutoSubNote()
		note += s.jobNote()
		note, s.editNote = note+s.editNote, ""
		footer := s.footer()
		results := s.client.ToolResults(reply.Calls, outputs, note+s.modelFooter(footer))
		if edited != nil {
			edit.resultsTokens = estimateTokens(before, reply.Message, s.Meta.Context, results)
		}
		s.messages = append(s.messages, results...)
		if err := s.save(); err != nil {
			return Result{}, err
		}
		if ev.Step != nil {
			ev.Step(footer)
		}
		if cancelled {
			return Result{Stop: "cancelled"}, nil
		}
		// One correction after a malformed command, no more: a second round in
		// a row whose only result is a syntax error ends the turn.
		badSyntax, other := false, false
		var badErr string
		for i, call := range reply.Calls {
			if syntaxErrs[i] != "" {
				badSyntax = true
				badErr = syntaxErrs[i]
			} else if call.Bad == "" {
				other = true
			}
		}
		switch {
		case badSyntax && !other:
			syntaxRounds++
		case other:
			syntaxRounds = 0
		}
		if syntaxRounds >= 2 {
			detail := badErr
			msg := "Stopped: two shell commands in a row were not valid shell syntax (" + detail + "). " +
				"Neither command was run, and the person was not asked about them. Send a corrected command to go on."
			if ev.Text != nil {
				ev.Text(msg)
			}
			s.closeSteering(false)
			return Result{Text: msg, Stop: StopSyntax, Detail: detail}, nil
		}
	}
}
