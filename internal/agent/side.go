package agent

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// A side thread is a fork a person makes to follow a thought without
// disturbing the conversation it came from (the terminal client's /fork), and
// may bring back as a short note (/join). The fork's meta.json names the
// session it came from and where it started (Meta.ForkedFrom, ForkedAt,
// ForkedMark).

// savedState is a session's files as the framework last wrote them.
type savedState struct {
	transcript, meta []byte
}

// ErrMidCall says the saved conversation ends with a command that has no
// result, so nothing can continue from it.
var ErrMidCall = errors.New("its saved conversation ends with a command that has no result yet")

// ForkSaved forks live, a session that may be working on a prompt, from what
// it last saved, without touching it. The loop saves when a prompt's message
// has been added, after each model reply once the results of its commands are
// in, and when a reply ends the prompt; never between a reply that runs
// commands and their results. So the fork starts from the last completed
// step: it lacks the reply being written and the commands still running. The
// transcript file itself is not read, since a running command may be editing
// it. A saved conversation that does end with a command without its result
// (ErrMidCall) is refused.
func ForkSaved(cfg *config.Config, live *Session, side bool) (*Session, error) {
	live.savedMu.Lock()
	st := live.saved
	live.savedMu.Unlock()
	if st.meta == nil {
		return nil, errors.New("it has not been saved yet")
	}
	src, err := open(cfg, live.Dir, st.meta, func() ([]byte, error) { return st.transcript, nil })
	if err != nil {
		return nil, err
	}
	if src.client != nil {
		pending := map[string]bool{}
		for _, p := range src.client.History(src.messages) {
			switch p.Kind {
			case llm.PartCall:
				pending[p.Call.ID] = true
			case llm.PartResult:
				delete(pending, p.ID)
			}
		}
		if len(pending) > 0 {
			return nil, ErrMidCall
		}
	}
	return forkOf(cfg, src, side)
}

// sideUnprompted says the session is a side thread that has had no prompt of
// its own yet, so it still bears the title of the session it came from.
func (s *Session) sideUnprompted() bool {
	if s.Meta.ForkedFrom == "" || !strings.HasPrefix(s.Meta.Title, ForkTitle) {
		return false
	}
	at, known := s.forkPoint()
	return known && at == len(s.messages)
}

// markOf identifies the last of messages, "" for none. It hashes the
// canonical form of the message, so that another program's escaping of the
// same strings does not change it.
func markOf(messages []json.RawMessage) string {
	if len(messages) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(canonicalJSON(messages[len(messages)-1])))
	return hex.EncodeToString(sum[:8])
}

// rawMarkOf is the mark sessions saved before markOf was canonical have: the
// hash of the raw bytes of the last of messages.
func rawMarkOf(messages []json.RawMessage) string {
	if len(messages) == 0 {
		return ""
	}
	sum := sha256.Sum256(messages[len(messages)-1])
	return hex.EncodeToString(sum[:8])
}

// marked tells whether the last of messages bears the fork's mark, in either
// form.
func (s *Session) marked(messages []json.RawMessage) bool {
	return markOf(messages) == s.Meta.ForkedMark || rawMarkOf(messages) == s.Meta.ForkedMark
}

// forkPoint is the index of the first message the fork added, and whether it
// is known. A compaction or an edit of the transcript since the fork may have
// moved or rewritten the messages before it: the marked message is then
// looked for, and when it is gone the point is not known.
func (s *Session) forkPoint() (int, bool) {
	at := s.Meta.ForkedAt
	if at <= len(s.messages) && s.marked(s.messages[:at]) {
		return at, true
	}
	for i := len(s.messages); i > 0; i-- {
		if s.marked(s.messages[:i]) {
			return i, true
		}
	}
	return 0, false
}

const (
	// sideContextBytes is how much of the conversation before the fork point
	// the summary request is given, to understand the side thread by.
	sideContextBytes = 32 * 1024
	// SideMark opens the note a side thread brings back, followed by the
	// side thread's session id and "]".
	SideMark = "[from a side thread, session "
)

const sideSystem = `A person working with a coding agent followed a side thought in a copy of their conversation (a side thread) and now returns to the main conversation, which knows nothing of the side thread. Write the short note that is added to the main conversation: what the side thread found or decided, what it changed (files, commands run) and what is still open. Keep every file path, command, identifier, error message and number the main conversation may need exactly as written. Leave out how the side thread got there. Do not add advice and do not answer the requests yourself. Reply with the note only.`

// SideSummary asks the session's model, in one call without tools, for a
// short note of what this fork found or decided since it was forked; keep,
// when not empty, is what the user wants brought back. The call is charged
// to the session's ledger as "join", a failed one too. The note is "" with no
// call when the fork has added nothing. The caller makes sure no prompt runs
// on the session.
func (s *Session) SideSummary(ctx context.Context, keep string) (note string, cost float64, err error) {
	if s.Meta.ForkedFrom == "" {
		return "", 0, errors.New("the session is not a fork")
	}
	at, known := s.forkPoint()
	if s.client == nil || (known && at == len(s.messages)) {
		return "", 0, nil
	}
	note, tried, err, done := s.cachedSideSummary(ctx, at, known, keep)
	if done {
		return note, tried, err
	}
	var text string
	if known {
		before := summaryInput(s.client.History(s.messages[:at]))
		if len(before) > sideContextBytes {
			before = "[the earlier part is left out]\n" + strings.ToValidUTF8(before[len(before)-sideContextBytes:], "")
		}
		text = "THE MAIN CONVERSATION BEFORE THE SIDE THREAD (it is known there already; for your understanding only):\n\n" + before +
			"\n\nTHE SIDE THREAD (write the note about this):\n\n" + summaryInput(s.client.History(s.messages[at:]))
	} else {
		text = "The conversation below is the side thread with the main conversation before it; where the side thread starts is no longer known (the conversation was compacted or edited since). Write the note about its later part.\n\n" +
			summaryInput(s.client.History(s.messages))
	}
	system := sideSystem
	if keep != "" {
		system += "\n\nThe person asks to bring back in particular: " + keep
	}
	model := s.client.Model()
	reply, err := s.client.Send(llm.NoCache(ctx), system, []json.RawMessage{s.client.UserMessage(text, nil)}, false, llm.Events{})
	if err != nil {
		charge(s.Dir, "join", model.Model, llm.Usage{}, 0, err, nil)
		return "", tried, err
	}
	cost = reply.Usage.Cost(model.PriceOf())
	charge(s.Dir, "join", model.Model, reply.Usage, cost, nil, nil)
	cost += tried
	out := strings.TrimSpace(reply.Text)
	if reply.Stop != llm.StopEnd || out == "" {
		return "", cost, fmt.Errorf("the note came back unusable (stop %q, %d bytes)", reply.Stop, len(out))
	}
	return SideMark + s.Meta.ID + "]\n" + out, cost, nil
}

// sideAsk is the instruction of a side thread's note asked in the side
// thread's own request, which reads the conversation from the prompt cache.
const sideAsk = `[harness] SIDE THREAD NOTE. Do not run any command and do not continue the work. This conversation is a side thread: the person followed a side thought in a copy of their conversation and now returns to the main conversation, which knows nothing of the side thread. %s

Write the short note that is added to the main conversation: what the side thread found or decided, what it changed (files, commands run, commits, pull requests) and what is still open. Keep every file path, command, identifier, error message and number the main conversation may need exactly as written. Leave out how the side thread got there. Do not add advice and do not answer the requests yourself. Reply with the note only.`

// sideMaxTokens caps the note's output, thinking included.
const sideMaxTokens = 4096

// cachedSideSummary asks for the note in the side thread's own request, the
// conversation as it is plus sideAsk, so the prompt cache serves it: a fork
// joined right after its turn pays for the note, not for its whole
// conversation again. done is false when the cache may be cold or the reply
// was unusable; SideSummary then asks without the cache.
func (s *Session) cachedSideSummary(ctx context.Context, at int, known bool, keep string) (note string, cost float64, err error, done bool) {
	prefix, why := s.warmPrefix()
	if why != "" {
		s.event("join", map[string]any{"cache": why})
		return "", 0, nil, false
	}
	where := "Where the side thread starts is no longer known (the conversation was compacted or edited since); write about its later part."
	if known {
		first := strings.TrimSpace(strings.TrimPrefix(summaryInput(s.client.History(s.messages[at:at+1])), "USER: "))
		where = "The side thread starts at the message " + strconv.Quote(CutBytes(first, 300)) + "; everything before it is known in the main conversation already."
	}
	ask := fmt.Sprintf(sideAsk, where)
	if keep != "" {
		ask += "\n\nThe person asks to bring back in particular: " + keep
	}
	msgs := append(append([]json.RawMessage(nil), s.messages...), s.client.UserMessage(ask, nil))
	model := s.client.Model()
	reply, err := s.client.Send(llm.CapMaxTokens(llm.CachePrefix(ctx, prefix), sideMaxTokens), s.Meta.System, msgs, true, llm.Events{})
	if err != nil {
		charge(s.Dir, "join", model.Model, llm.Usage{}, 0, err, nil)
		return "", 0, err, true
	}
	cost = reply.Usage.Cost(model.PriceOf())
	out := strings.TrimSpace(reply.Text)
	usable := reply.Stop == llm.StopEnd && len(reply.Calls) == 0 && out != ""
	charge(s.Dir, "join", model.Model, reply.Usage, cost, nil, pricedExtra(model, map[string]any{"cached": true, "usable": usable}))
	if !usable {
		s.event("join", map[string]any{"cache": "unusable reply", "stop": reply.Stop, "calls": len(reply.Calls)})
		return "", cost, nil, false
	}
	return SideMark + s.Meta.ID + "]\n" + out, cost, nil, true
}

// Deliver adds text to the conversation as a user message without starting a
// turn: the next prompt's model call reads it. The caller makes sure no prompt
// runs on the session (a running one takes it through Steer instead). A
// session that has not settled its tier yet keeps it for its first prompt.
func (s *Session) Deliver(text string) error {
	if s.client == nil {
		s.steerMu.Lock()
		s.steers = append(s.steers, steerMsg{text: text})
		s.steerMu.Unlock()
		return nil
	}
	s.messages = append(s.messages, s.client.UserMessage(text, nil))
	return s.save()
}

// SavedHistory is History for a session that may be working on a prompt:
// the conversation as it was last saved (see ForkSaved for when that is),
// read without touching the live session, whose turn may be adding to it.
// A turn that has not added its prompt yet (it is starting MCP servers or
// compacting) has it shown last, so a client attaching then sees what it is
// working on.
func (s *Session) SavedHistory() []llm.Part {
	s.savedMu.Lock()
	st, unsaved := s.saved, s.unsaved
	s.savedMu.Unlock()
	var parts []llm.Part
	if st.meta != nil {
		if src, err := open(s.cfg, s.Dir, st.meta, func() ([]byte, error) { return st.transcript, nil }); err == nil {
			parts = src.History()
		}
	}
	if unsaved != nil {
		parts = append(parts, *unsaved)
	}
	return parts
}

// setUnsaved records the prompt of the turn at work that is not saved yet,
// or nil once it is.
func (s *Session) setUnsaved(p *llm.Part) {
	s.savedMu.Lock()
	s.unsaved = p
	s.savedMu.Unlock()
}

// Side thread endings, recorded in the fork's meta.json (Meta.SideEnded).
const (
	// SideJoined says the fork's note was brought back to its parent.
	SideJoined = "joined"
	// SideClosed says the driver closed or deleted the fork's session.
	SideClosed = "closed"
)

// EndSide records in meta.json that the side thread was joined or closed, so
// that a restarted agent does not list it again (see OpenSideThreads). The
// caller makes sure no prompt runs on the session.
func (s *Session) EndSide(how string) error {
	if s.Meta.ForkedFrom == "" || s.Meta.SideEnded != "" {
		return nil
	}
	s.Meta.SideEnded = how
	return s.save()
}

// SideThread is a side thread kept on disk.
type SideThread struct {
	Meta Meta
	Dir  string
}

// SideIdleLimit is how long a fork may lie idle (by its meta.json time) and
// still be listed again after a restart. An older one stays on disk, not
// ended; /resume <id> opens it, and /join and /quit work there as usual.
const SideIdleLimit = 24 * time.Hour

// OpenSideThreads lists the side threads on disk forked from the session
// parent that were neither joined nor closed and not idle for longer than
// SideIdleLimit, oldest first. A fork joined
// before meta.json recorded the ending (no SideTracked) counts as joined when
// its ledger has a join that did not fail and is usable; for the others the
// ledger is not used, as a join charge does not show the note was delivered.
func OpenSideThreads(parent string) []SideThread {
	root := filepath.Join(Home(), "sessions")
	entries, _ := os.ReadDir(root)
	var out []SideThread
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		sum, err := Peek(dir)
		m := sum.Meta
		if err != nil || m.ForkedFrom != parent || m.ID != e.Name() || !strings.HasPrefix(m.Title, ForkTitle) || m.SideEnded != "" {
			continue
		}
		if !m.SideTracked && ledgerJoined(dir) {
			continue
		}
		if !sum.Updated.IsZero() && time.Since(sum.Updated) > SideIdleLimit {
			continue
		}
		out = append(out, SideThread{Meta: m, Dir: dir})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Meta.Created.Before(out[j].Meta.Created) })
	return out
}

// ledgerJoined reports whether the ledger in dir has a join that did not fail
// and was not marked unusable.
func ledgerJoined(dir string) bool {
	f, err := openIn(dir, "ledger.jsonl")
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e struct {
			Kind   string `json:"kind"`
			Error  string `json:"error"`
			Usable *bool  `json:"usable"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Kind == "join" && e.Error == "" && (e.Usable == nil || *e.Usable) {
			return true
		}
	}
	return false
}
