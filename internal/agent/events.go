package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// The event log, events.jsonl in the session directory, records where a
// session's time and money went: one JSON line per model call, command,
// transcript edit, tier choice, finish check and prompt start and end.

// EventsFile is the event log's name in a session directory.
const EventsFile = "events.jsonl"

// Event is one line of the event log. Which fields are set depends on Type.
type Event struct {
	Time time.Time `json:"time"`
	// Type is "prompt", "model", "command", "edit", "reread", "tier",
	// "checks", "check_reply" (the model's answer to a flagged check), "mcp" (a call), "mcp_start" (a server started or failed),
	// "browser" (the session's browser started, or failed to), "job" (a
	// background job started, had news, or could not be judged),
	// "context_warning" or "compact".
	Type string `json:"type"`

	// Phase is "start" or "end" for a prompt event.
	Phase string `json:"phase,omitempty"`
	// Commit is the build that ran a prompt, on its start event.
	Commit string `json:"commit,omitempty"`
	// Turn is the turn a model call or command belongs to.
	Turn int `json:"turn,omitempty"`
	// Tier and Model name the model of a model call; Tier is also the tier
	// a tier event chose.
	Tier  string `json:"tier,omitempty"`
	Model string `json:"model,omitempty"`
	// FirstByteS is the seconds from a model request to the first byte of
	// its reply.
	FirstByteS float64 `json:"first_byte_s,omitempty"`
	// Seconds is how long a model call, a command or a whole prompt took.
	Seconds float64   `json:"seconds,omitempty"`
	Usage   llm.Usage `json:"usage"`
	Cost    float64   `json:"cost,omitempty"`
	// Stop is how a model reply or a prompt ended.
	Stop      string `json:"stop,omitempty"`
	ToolCalls int    `json:"tool_calls,omitempty"`
	Retries   int    `json:"retries,omitempty"`
	// Prefix compares a model request with the one before it (see
	// fingerprint), to tell why a call read nothing from the prompt cache.
	Prefix *RequestPrefix `json:"prefix,omitempty"`
	Error  string         `json:"error,omitempty"`

	// Server and Tool are an MCP call's (Server also an mcp_start event's).
	Server string `json:"server,omitempty"`
	Tool   string `json:"tool,omitempty"`

	// Command is a command's first 200 bytes.
	Command     string `json:"command,omitempty"`
	Exit        int    `json:"exit,omitempty"`
	OutputBytes int64  `json:"output_bytes,omitempty"`
	Cut         bool   `json:"cut,omitempty"`
	TimedOut    bool   `json:"timed_out,omitempty"`
	Cancelled   bool   `json:"cancelled,omitempty"`

	// Outcome is "adopted", "refused", "unsettled" or "unusable" for an edit.
	Outcome        string `json:"outcome,omitempty"`
	MessagesBefore int    `json:"messages_before,omitempty"`
	MessagesAfter  int    `json:"messages_after,omitempty"`
	BytesBefore    int    `json:"bytes_before,omitempty"`
	BytesAfter     int    `json:"bytes_after,omitempty"`
	// FirstChanged is the index of the first message an edit changed.
	FirstChanged int `json:"first_changed,omitempty"`
	// What an edit removed or shortened, in numbers only.
	MessagesRemoved   int  `json:"messages_removed,omitempty"`
	MessagesShortened int  `json:"messages_shortened,omitempty"`
	MessagesAdded     int  `json:"messages_added,omitempty"`
	ToolResults       int  `json:"tool_results,omitempty"`
	ToolResultBytes   int  `json:"tool_result_bytes,omitempty"`
	AssistantTexts    int  `json:"assistant_texts,omitempty"`
	AssistantBytes    int  `json:"assistant_text_bytes,omitempty"`
	UserTexts         int  `json:"user_texts,omitempty"`
	UserBytes         int  `json:"user_text_bytes,omitempty"`
	ImageRemoved      bool `json:"image_removed,omitempty"`
	// ContextBefore and ContextAfter are the context sizes in tokens the
	// model call before the edit and the first call after it reported.
	ContextBefore int64 `json:"context_before,omitempty"`
	ContextAfter  int64 `json:"context_after,omitempty"`
	// ResultsTokens estimates the tokens of the command results that
	// followed an edit: the first call after it carries them either way.
	ResultsTokens int64 `json:"results_tokens,omitempty"`
	// PriceCacheWrite and PriceCacheRead are the tier's rates, dollars per
	// million tokens, on an adopted edit.
	PriceCacheWrite float64 `json:"price_cache_write,omitempty"`
	PriceCacheRead  float64 `json:"price_cache_read,omitempty"`
	// CallsSinceEdit is a reread event's: model calls made since the edit.
	CallsSinceEdit int `json:"calls_since_edit,omitempty"`

	// P and Threshold are a tier event's: the decision model's probability
	// that the task is large or risky, and the threshold for it. Reason is
	// "start" or "escalate: ..."; From is the tier a move left.
	P         float64 `json:"p,omitempty"`
	Threshold float64 `json:"threshold,omitempty"`
	Reason    string  `json:"reason,omitempty"`
	Rule      string  `json:"rule,omitempty"`
	From      string  `json:"from,omitempty"`
	// Limit is the context limit in tokens, on a "context_warning" or
	// "compact" event. A compact event's ContextAfter is an estimate (the
	// context before, scaled by how much of the conversation's bytes are
	// left); MessagesRemoved is the messages the note replaced and
	// SummaryBytes its size; SummaryBy is the model that wrote it ("main" or
	// "cheap"). Fallback is set when no note was used and the oldest command
	// results were shortened instead (BytesSaved), and Error says why. Cost is
	// the note calls', also in the ledger.
	Limit        int64  `json:"limit,omitempty"`
	SummaryBytes int    `json:"summary_bytes,omitempty"`
	SummaryBy    string `json:"summary_by,omitempty"`
	BytesSaved   int    `json:"bytes_saved,omitempty"`
	Fallback     bool   `json:"fallback,omitempty"`
	ByDriver     bool   `json:"by_driver,omitempty"`
	// TurnsKept is how many of the latest turns a compaction left as they were.
	TurnsKept int `json:"turns_kept,omitempty"`
	// A confirm event's: Flagged says the command was put to the gate's
	// answer (false: the decision model scored it below the limit, and there
	// is no Answer); on a command event By is "person" for a command the
	// person typed (no model call), and unset for the model's. On a confirm event By is "list", "model" or "model_error"; Answer is
	// "allow_once", "allow_session", "reject", "not_asked", "unattended" or "no_prompt" (refused, no one to ask); "asked" and AskedP
	// are older sessions': the person's own message asked for it. P,
	// Threshold and Reason are shared with the tier event. Sessions from before
	// these were written have some of them missing.
	Flagged bool    `json:"flagged,omitempty"`
	By      string  `json:"by,omitempty"`
	Answer  string  `json:"answer,omitempty"`
	AskedP  float64 `json:"asked_p,omitempty"`
	// WaitedSeconds is how long the question was open, shown to answered; set
	// when the client was asked.
	WaitedSeconds float64 `json:"waited_seconds,omitempty"`
	// A confirm event's second stage: AskP is the decision model's probability
	// that the person should be asked, AskThreshold the limit it was held to
	// (so a missing AskP next to it is 0), and Facts what the program worked
	// out about the command. Answer "not_asked" is a flagged command that ran
	// because AskP was under the limit. P is the first stage's score.
	AskP         float64  `json:"ask_p,omitempty"`
	AskThreshold float64  `json:"ask_threshold,omitempty"`
	Facts        []string `json:"facts,omitempty"`
	// Answers are a checks event's.
	Answers []CheckAnswer `json:"answers,omitempty"`
	// Session and Turns are a sub_start or sub_end event's: the sub-agent's id
	// and the model calls it made. Suggested says the hand-off followed an
	// autosub_check note in the same prompt. MainCost is what the sub's tokens
	// would have cost at the parent's model prices and Saved is MainCost less
	// Cost: an estimate that leaves out the smaller context the parent keeps.
	Session   string  `json:"session,omitempty"`
	Turns     int     `json:"turns,omitempty"`
	Suggested bool    `json:"suggested,omitempty"`
	MainCost  float64 `json:"main_cost,omitempty"`
	Saved     float64 `json:"saved_usd,omitempty"`
}

// ReadEvents reads the event log of the session in dir. A session from
// before the log existed has none, and lines that cannot be read are
// skipped.
func ReadEvents(dir string) ([]Event, error) {
	data, err := readFileIn(dir, EventsFile)
	if err != nil {
		return nil, err
	}
	var events []Event
	for _, line := range strings.Split(string(data), "\n") {
		var e Event
		if strings.TrimSpace(line) != "" && json.Unmarshal([]byte(line), &e) == nil {
			events = append(events, e)
		}
	}
	return events, nil
}

// maxEventCommand is how much of a command the event log keeps.
const maxEventCommand = 200

// event appends one line to the event log. fields are the type's own; every
// line starts with the time and the type. Writing never fails a prompt: the
// first error is reported on stderr and the rest are dropped silently.
func (s *Session) event(typ string, fields map[string]any) {
	head := fmt.Sprintf(`{"time":%q,"type":%q`, time.Now().UTC().Format(time.RFC3339Nano), typ)
	body, err := json.Marshal(fields)
	if err == nil {
		line := head + "}\n"
		if len(fields) > 0 {
			line = head + "," + string(body[1:]) + "\n"
		}
		err = appendLine(filepath.Join(s.Dir, EventsFile), line)
	}
	if err != nil && !s.eventErr {
		s.eventErr = true
		fmt.Fprintf(os.Stderr, "studio-agent: could not write to the event log, going on without it: %v\n", err)
	}
}

func appendLine(path, line string) error {
	return appendFileIn(filepath.Dir(path), filepath.Base(path), []byte(line))
}

// modelCall measures one request to the loop's model.
type modelCall struct {
	start     time.Time
	firstByte time.Duration
	retries   int
	// prefix says how much of the request matched the last one; see fingerprint.
	prefix *RequestPrefix
}

// RequestPrefix is a model event's comparison of its request with the last.
type RequestPrefix struct {
	// System hashes the model and system prompt; SameSystem says whether
	// they were the last request's.
	System     string `json:"system"`
	SameSystem bool   `json:"same_system"`
	// Messages is how many messages the request sent, Last how many the last
	// one did, and Kept how many from the start were sent unchanged.
	Messages int `json:"messages"`
	Kept     int `json:"kept"`
	Last     int `json:"last"`
}

// sentPrint is what fingerprint keeps of a request: a hash of the model and
// system prompt, and one per message.
type sentPrint struct {
	system   string
	messages []string
}

// fingerprint hashes the request about to be sent and compares it with the
// last one. The prompt cache only serves a request whose start is the same
// bytes as an earlier one, so when a call reads nothing from the cache this
// tells whose doing it was: with same_system true and kept equal to last, the
// request only added to the last one and the API missed; otherwise the
// request changed from message kept on (or in its system prompt or model).
// It hashes the raw bytes on purpose: the prompt cache matches bytes.
func (s *Session) fingerprint() *RequestPrefix {
	short := func(b ...[]byte) string {
		h := sha256.New()
		for _, x := range b {
			h.Write(x)
			h.Write([]byte{0})
		}
		return hex.EncodeToString(h.Sum(nil))[:12]
	}
	cur := sentPrint{system: short([]byte(s.client.Model().Model), []byte(s.Meta.System))}
	for _, m := range s.messages {
		cur.messages = append(cur.messages, short(m))
	}
	prev := s.lastSent
	kept := 0
	for kept < len(prev.messages) && kept < len(cur.messages) && prev.messages[kept] == cur.messages[kept] {
		kept++
	}
	s.lastSent = cur
	return &RequestPrefix{System: cur.system, SameSystem: prev.system == cur.system,
		Messages: len(cur.messages), Kept: kept, Last: len(prev.messages)}
}

// events wraps the streaming callbacks so the call's first byte and retries
// are counted.
func (c *modelCall) events(text, thought func(string), discard func(int)) llm.Events {
	return llm.Events{Text: text, Thought: thought, Discard: discard,
		FirstByte: func() {
			if c.firstByte == 0 {
				c.firstByte = time.Since(c.start)
			}
		},
		Retry: func(error) { c.retries++ },
	}
}

// modelEvent records a model call that got a reply (reply set) or failed.
func (s *Session) modelEvent(c *modelCall, took time.Duration, reply *llm.Reply, err error) {
	f := map[string]any{"tier": s.Meta.Tier, "model": s.client.Model().Model, "turn": s.Meta.Turn + 1,
		"first_byte_s": c.firstByte.Seconds(), "seconds": took.Seconds(), "retries": c.retries}
	if c.prefix != nil {
		f["prefix"] = c.prefix
	}
	if reply != nil {
		f["usage"], f["cost"] = reply.Usage, reply.Usage.Cost(s.client.Model().PriceOf())
		f["stop"], f["tool_calls"] = reply.Stop, len(reply.Calls)
	} else {
		f["usage"], f["cost"] = llm.Usage{}, 0.0
	}
	if err != nil {
		f["error"] = err.Error()
	}
	s.event("model", f)
}

// commandEvent records one bash call. by is "person" for a command the person
// typed (RunTyped), and "" for the model's.
func (s *Session) commandEvent(command string, took time.Duration, exit int, run bashRun, by string) {
	if len(command) > maxEventCommand {
		command = strings.ToValidUTF8(command[:maxEventCommand], "")
	}
	f := map[string]any{"turn": s.Meta.Turn, "command": command, "seconds": took.Seconds(),
		"exit": exit, "output_bytes": run.OutputBytes, "cut": run.Cut, "timed_out": run.TimedOut, "cancelled": run.Cancelled}
	if by != "" {
		f["by"] = by
	}
	s.event("command", f)
}

// editStat describes an edit of transcript.json for the event log.
type editStat struct {
	messagesBefore, messagesAfter int
	bytesBefore, bytesAfter       int
	firstChanged                  int
	diff                          editDiff
	contextBefore                 int64
	// resultsTokens estimates the tokens of the command results that
	// followed the edit, which the next call carries whether or not the
	// edit was made.
	resultsTokens int64
}

// editEvent records how an edit ended. reply is the first model reply after
// it, when there was one.
func (s *Session) editEvent(outcome string, e editStat, reply *llm.Reply) {
	f := map[string]any{"outcome": outcome, "messages_before": e.messagesBefore,
		"bytes_before": e.bytesBefore, "bytes_after": e.bytesAfter}
	// An unusable edit has no messages to count.
	if outcome != "unusable" {
		d := e.diff
		f["messages_after"], f["first_changed"] = e.messagesAfter, e.firstChanged
		f["messages_removed"], f["messages_shortened"], f["messages_added"] = d.removed, d.shortened, d.added
		f["tool_results"], f["tool_result_bytes"] = d.results, d.resultBytes
		f["assistant_texts"], f["assistant_text_bytes"] = d.assistant, d.assistantByte
		f["user_texts"], f["user_text_bytes"] = d.user, d.userBytes
		f["image_removed"] = d.image
		f["context_before"], f["results_tokens"] = e.contextBefore, e.resultsTokens
		if reply != nil {
			f["context_after"] = reply.Context()
		}
		if outcome == "adopted" {
			p := s.client.Model().PriceOf()
			if reply != nil {
				p = p.For(reply.Usage)
			}
			f["price_cache_write"], f["price_cache_read"] = p.CacheWrite, p.CacheRead
		}
	}
	s.event("edit", f)
}

// editPayoff is the line that tells the model what an adopted transcript edit
// did: the tokens it removed, what writing the changed conversation to the
// prompt cache cost beyond reading it, and after how many more model calls
// the smaller context has paid that back. It is "" when the edit removed
// nothing that can be measured.
func editPayoff(e editStat, reply *llm.Reply, p llm.Price) string {
	p = p.For(reply.Usage)
	removed := e.contextBefore + e.resultsTokens - reply.Context()
	if removed <= 0 {
		return ""
	}
	rewrite := float64(reply.Usage.CacheWrite) * (p.CacheWrite - p.CacheRead) / 1e6
	perCall := float64(removed) * p.CacheRead / 1e6
	line := fmt.Sprintf("[harness] your transcript edit removed about %d tokens", removed)
	if rewrite > 0 && perCall > 0 {
		calls := int(rewrite/perCall) + 1
		unit := "calls"
		if calls == 1 {
			unit = "call"
		}
		line += fmt.Sprintf("; rewriting the prompt cache cost $%.3f, which the smaller context pays back after about %d more model %s", rewrite, calls, unit)
	}
	return line + ".\n"
}

// saveBeforeEdit writes the conversation as it was before a transcript edit
// to edits/<turn>.json in the session directory, so that an edit loses
// nothing for good, and returns that path relative to the session directory.
func (s *Session) saveBeforeEdit(messages []json.RawMessage) string {
	return s.saveConversation(messages, "")
}

// saveConversation writes messages to edits/<turn><suffix>.json.
func (s *Session) saveConversation(messages []json.RawMessage, suffix string) string {
	return s.saveConversationAs(messages, suffix, s.wireNow())
}

// wireNow is the wire format of the session's current tier.
func (s *Session) wireNow() string {
	return wireFormat(s.cfg.Tiers[s.Meta.Tier].API)
}

// saveConversationAs is saveConversation for messages in the wire format api.
// The format goes in edits/<name>.api beside the snapshot: a later tier on
// another API cannot tell it from the messages alone (see CopyArchive).
func (s *Session) saveConversationAs(messages []json.RawMessage, suffix, api string) string {
	rel := filepath.Join("edits", fmt.Sprintf("%04d%s.json", s.Meta.Turn, suffix))
	b, err := json.Marshal(messages)
	if err != nil {
		return ""
	}
	if err := writeFileIn(s.Dir, rel+apiSuffix, []byte(api)); err != nil {
		s.event("write_error", map[string]any{"file": rel + apiSuffix, "error": err.Error()})
		return ""
	}
	if err := writeFileIn(s.Dir, rel, b); err != nil {
		s.event("write_error", map[string]any{"file": rel, "error": err.Error()})
		return ""
	}
	return rel
}

// RecordSubNumber appends a "sub_number" event to the log of the session in
// dir: the sub-agent or fork session id got the number n among that session's
// agents. The numbers outlive the process, so a restart never reuses one.
func RecordSubNumber(dir, id string, n int) error {
	line, err := json.Marshal(map[string]any{"time": time.Now().UTC().Format(time.RFC3339Nano), "type": "sub_number", "session": id, "n": n})
	if err != nil {
		return err
	}
	return appendLine(filepath.Join(dir, EventsFile), string(line)+"\n")
}

// LastSubNumber is the highest number RecordSubNumber gave in the session in
// dir, 0 when none was given.
func LastSubNumber(dir string) int {
	data, err := readFileIn(dir, EventsFile)
	if err != nil {
		return 0
	}
	last := 0
	for _, line := range strings.Split(string(data), "\n") {
		var e struct {
			Type string `json:"type"`
			N    int    `json:"n"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Type == "sub_number" && e.N > last {
			last = e.N
		}
	}
	return last
}

// SubNumbers is the number RecordSubNumber gave to each sub-agent or fork
// session id in the session in dir (the last one, if an id got several).
func SubNumbers(dir string) map[string]int {
	out := map[string]int{}
	data, err := readFileIn(dir, EventsFile)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		var e struct {
			Type    string `json:"type"`
			Session string `json:"session"`
			N       int    `json:"n"`
		}
		if json.Unmarshal([]byte(line), &e) == nil && e.Type == "sub_number" && e.Session != "" {
			out[e.Session] = e.N
		}
	}
	return out
}
