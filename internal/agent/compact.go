package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// The context limit has two steps. A call that reports a context at or above
// the warning share of the limit makes the next status line ask the model to
// shorten its transcript. A call at or above the compaction share makes the
// framework replace everything before the last few turns with a summary
// before the next request.

// compactedNote opens the message that stands in for the compacted turns.
const compactedNote = "[harness] The conversation before this point was compacted to save context. These notes stand in for it:\n\n"

const (
	// compactKeepTurns is how many of the latest turns compaction leaves as
	// they are. A turn is one model reply and the results of its calls.
	compactKeepTurns = 6
	// compactKeepBytes is how much of each end of a command result the
	// fallback keeps.
	compactKeepBytes = 2 * 1024
	// maxSummaryInput is the most text one summary request is given; the
	// oldest part is left out beyond it.
	maxSummaryInput = 400 * 1024
)

const summarySystem = `You compact the earlier part of a coding agent's conversation into notes that the agent continues from in place of it. Write what was asked, what was decided, what was done, and what is still open. Keep every file path, command, temporary tool and its path, identifier, error message and number that later work may need exactly as written. Do not add advice and do not answer the requests yourself. Reply with the summary only.`

// contextLimit is the context size in tokens the session may reach.
func (s *Session) contextLimit() int { return s.cfg.LimitOf(s.client.Model()) }

// watchContext looks at the context the last model call reported. It sets
// the warning for the next status line once per crossing of the warning
// level: not again until the context has dropped below it.
func (s *Session) watchContext() {
	limit, used := float64(s.contextLimit()), float64(s.Meta.Context)
	if used < s.cfg.WarnFraction()*limit {
		s.warned = false
		return
	}
	if s.warned {
		return
	}
	s.warned = true
	pct := int(used / limit * 100)
	s.warning = fmt.Sprintf("[harness] the context is at %d%% of its limit (%d of %d tokens): shorten your transcript now (edit transcript.json: drop or shorten what you no longer need), or the framework will summarize the older part for you at %d%%.\n",
		pct, s.Meta.Context, int64(limit), int(s.cfg.CompactFraction()*100))
	s.event("context_warning", map[string]any{"context_before": s.Meta.Context, "limit": int64(limit),
		"threshold": s.cfg.WarnFraction()})
}

// takeWarning returns the pending warning, once.
func (s *Session) takeWarning() string {
	w := s.warning
	s.warning = ""
	return w
}

// compactCut is the index of the first message compaction keeps, and how many
// turns that keeps. A turn begins at an assistant message, so a call is never
// parted from its result. With compactKeepTurns turns or fewer there is
// nothing to cut and it is 0. Otherwise it keeps compactKeepTurns turns, or
// fewer, down to one, while the kept turns are fit bytes or more: a
// compaction that ends above the warning level runs again before every
// request.
func compactCut(messages []json.RawMessage, fit int) (cut, kept int) {
	return compactCutKeeping(messages, fit, compactKeepTurns)
}

// compactCutKeeping is compactCut for keep turns instead of compactKeepTurns.
func compactCutKeeping(messages []json.RawMessage, fit, keep int) (cut, kept int) {
	var turns []int
	for i, m := range messages {
		var probe struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(m, &probe) == nil && probe.Role == "assistant" {
			turns = append(turns, i)
		}
	}
	if len(turns) <= keep {
		return 0, 0
	}
	for k := keep; ; k-- {
		c := turns[len(turns)-k]
		if k == 1 || totalBytes(messages[c:]) < fit {
			return c, k
		}
	}
}

func totalBytes(messages []json.RawMessage) int {
	n := 0
	for _, m := range messages {
		n += len(m)
	}
	return n
}

// compactIfDue compacts the conversation when the last call reported a
// context at or above the compaction level, and says whether it changed it. A failed attempt is not repeated
// before the next reply.
func (s *Session) compactIfDue(ctx context.Context, ev Events) bool {
	limit := s.contextLimit()
	if float64(s.Meta.Context) < s.cfg.CompactFraction()*float64(limit) || s.compactTried == s.Meta.Turn+1 {
		return false
	}
	s.compactTried = s.Meta.Turn + 1
	_, changed := s.compact(ctx, ev, "", false, "")
	return changed
}

// CompactResult is what a compaction asked for by a driver did. Sizes are
// estimated tokens.
type CompactResult struct {
	Before, After int64
	// By is the model that wrote the note: "main" or "cheap".
	By      string
	Cost    float64
	Skipped string
	Err     error
}

// Compact compacts the conversation now, whatever the context level, as
// compactIfDue does. note, when not empty, is added to what the summarizing
// model is told to keep. The caller makes sure no prompt runs on the session.
// Unlike the automatic one it does not fall back to cutting command results:
// without older turns it is skipped, and when the notes fail it is an error.
func (s *Session) Compact(ctx context.Context, note string) CompactResult {
	if s.client == nil {
		return CompactResult{Skipped: "nothing to compact"}
	}
	res, _ := s.compact(ctx, Events{}, note, true, "")
	return res
}

// compact is the compaction itself. byDriver makes it run at any level, with
// note added to the summary instruction, and marks its event.
func (s *Session) compact(ctx context.Context, ev Events, note string, byDriver bool, reason string) (res CompactResult, changed bool) {
	limit := s.contextLimit()
	before := s.Meta.Context
	bytesBefore := totalBytes(s.messages)
	if before == 0 {
		before = int64(bytesBefore / 4)
	}
	// Tokens are estimated from bytes at the conversation's own rate.
	perByte := float64(before) / float64(max(bytesBefore, 1))
	// The kept turns may take nine tenths of the warning level: the rest is
	// for the note.
	keep := compactKeepTurns
	if s.idleKeep > 0 {
		keep = s.idleKeep
	}
	cut, turnsKept := compactCutKeeping(s.messages, int(0.9*s.cfg.WarnFraction()*float64(limit)/perByte), keep)
	f := map[string]any{"context_before": before, "limit": limit, "messages_before": len(s.messages)}
	res.Before = before
	res.After = before
	if byDriver {
		f["by_driver"] = true
		if reason != "" {
			f["reason"] = reason
		}
		if cut == 0 {
			res.Skipped = "nothing to compact"
			return res, false
		}
	}
	pct := int(float64(before) / float64(limit) * 100)

	var cost float64
	summary, by, err := "", "", error(nil)
	if cut > 0 {
		ev.status("compacting context")
		summary, by, cost, err = s.summarize(ctx, s.messages[:cut], note, turnsKept)
		ev.status("")
		res.Cost = cost
		if ctx.Err() != nil {
			if byDriver {
				f["error"], f["messages_after"], f["cost"] = ctx.Err().Error(), len(s.messages), cost
				s.event("compact", f)
			}
			res.Err = ctx.Err()
			return res, false
		}
		if err != nil && byDriver {
			f["error"], f["messages_after"], f["cost"] = err.Error(), len(s.messages), cost
			s.event("compact", f)
			res.Err = err
			return res, false
		}
	}
	var messages []json.RawMessage
	var thought string
	// Compaction loses the older turns for good unless they are kept. The
	// copy is made before the notes message so that it can name the file.
	saved, savedDone := "", false
	save := func() {
		if !savedDone {
			savedDone = true
			saved = s.saveConversation(s.messages, fmt.Sprintf("-compact%d", s.Meta.Compactions+1))
		}
	}
	switch {
	case cut > 0 && err == nil:
		save()
		first := s.client.UserMessage(summary+savedNote(saved), nil)
		messages = s.client.StripThinking(append([]json.RawMessage{first}, s.messages[cut:]...), 0)
		f["messages_removed"], f["summary_bytes"], f["summary_by"], f["turns_kept"] = cut, len(summary), by, turnsKept
		thought = fmt.Sprintf("The context was at %d of %d tokens (%d%%): the %d earlier messages were replaced by notes of %d bytes (written by the %s model), and the last %d turns kept.\n",
			before, limit, pct, cut, len(summary), by, turnsKept)
		// A compaction must end below the warning level when it can: ending
		// between the warning and compaction levels would compact again
		// before every request, each time breaking the prompt cache. The cut
		// was chosen so that the kept turns fit; when even one turn does not,
		// cut its command results, to less and less of each end, until it does.
		cur := float64(totalBytes(messages)) * perByte
		keep := s.cfg.WarnFraction() * float64(limit)
		savedAll := 0
		for keepBytes := compactKeepBytes; cur >= keep && keepBytes >= 256; keepBytes /= 2 {
			short, first, saved := llm.ShortenResults(messages, keepBytes, func(saved int) bool {
				return cur-float64(saved)*perByte < keep
			})
			if first >= 0 {
				messages = s.client.StripThinking(short, first)
				cur -= float64(saved) * perByte
				savedAll += saved
			}
		}
		if savedAll > 0 {
			f["bytes_saved"] = savedAll
			thought += fmt.Sprintf("The kept turns were still large, so their longest command results were cut in the middle too (%d bytes saved).\n", savedAll)
		}
	default:
		why := "there are no older turns to summarize"
		if err != nil {
			f["error"] = err.Error()
			why = "the notes failed (" + err.Error() + ")"
		}
		f["fallback"] = true
		keep := float64(s.cfg.WarnFraction()) * float64(limit)
		short, first, saved := llm.ShortenResults(s.messages, compactKeepBytes, func(saved int) bool {
			return float64(before)-float64(saved)*perByte < keep
		})
		if first < 0 {
			f["messages_after"], f["cost"] = len(s.messages), cost
			s.event("compact", f)
			if ev.Thought != nil {
				ev.Thought(fmt.Sprintf("The context is at %d of %d tokens (%d%%), but %s and no command result is long enough to shorten.\n", before, limit, pct, why))
			}
			return res, false
		}
		messages = s.client.StripThinking(short, first)
		f["messages_removed"], f["bytes_saved"] = 0, saved
		thought = fmt.Sprintf("The context was at %d of %d tokens (%d%%) and %s: the oldest command results were cut to their first and last %d bytes instead (%d bytes saved).\n",
			before, limit, pct, why, compactKeepBytes, saved)
	}
	save()
	if saved != "" {
		f["saved"] = saved
	}
	s.messages = messages
	s.Meta.Compactions++
	after := int64(float64(before) * float64(totalBytes(messages)) / float64(max(bytesBefore, 1)))
	f["messages_after"], f["context_after"], f["cost"] = len(messages), after, cost
	s.Meta.Context = after
	res.After, res.By = after, by
	if float64(after) < s.cfg.WarnFraction()*float64(limit) {
		s.warned = false
	}
	s.event("compact", f)
	if ev.Thought != nil {
		ev.Thought(thought)
	}
	_ = s.save()
	return res, true
}

// savedNote ends the message that replaces compacted turns: where the
// conversation before the cut is, so that it is searched before anything is
// re-read or re-run. rel is the saved copy relative to the session directory;
// when it is empty (the save failed) no file is named, only out/.
func savedNote(rel string) string {
	where := "Each command's full output stays in $" + SessionEnv + "/out"
	if rel != "" {
		where = "The full conversation before this point is in $" + SessionEnv + "/" + filepath.ToSlash(rel) +
			" (earlier compactions' copies are beside it in $" + SessionEnv + "/edits), and each command's full output stays in $" + SessionEnv + "/out"
	}
	return "\n\n" + where + ". Search them (grep, or studio-agent ask -tier cheap with the file on stdin) before re-reading or re-running something."
}

// summarize writes the note that replaces messages. The loop's own model is
// asked first: one extra call, without tools, on the conversation laid out as
// text (a history that holds tool calls is refused by some APIs when no tools
// are offered). If that fails, the cheap tier is asked for the same note. It
// says which model wrote it. What each call cost is charged to the ledger, a
// failed one too; the error is the last one when both fail.
func (s *Session) summarize(ctx context.Context, messages []json.RawMessage, keep string, turnsKept int) (note, by string, cost float64, err error) {
	text := summaryInput(s.client.History(messages))
	system := summarySystem
	if keep != "" {
		system += "\n\nKeep in particular: " + keep
	}
	if s.handover {
		system += "\n\n" + handoverNote
	}
	if n, c, ok := s.warmNote(ctx, system, turnsKept); ok {
		return n, "main", c, nil
	} else {
		cost += c
	}
	if err := ctx.Err(); err != nil {
		return "", "", cost, err
	}
	note, c, err := s.noteFrom(llm.NoCache(ctx), s.client, system, text)
	cost += c
	if err == nil {
		return note, "main", cost, nil
	}
	if ctx.Err() != nil {
		return "", "", cost, err
	}
	cheap, cerr := s.cfg.Client(config.Cheap)
	if cerr != nil {
		return "", "", cost, fmt.Errorf("%v; the cheap tier: %v", err, cerr)
	}
	note, c, cerr = s.noteFrom(llm.NoCache(ctx), cheap, system, text)
	cost += c
	if cerr != nil {
		return "", "", cost, fmt.Errorf("%v; the cheap tier: %v", err, cerr)
	}
	return note, "cheap", cost, nil
}

// warmSummary lets summarize ask for the notes in the conversation's own
// request (see warmNote). Tests that look at the stand-alone summary request
// turn it off.
var warmSummary = true

// anthropicAPI reports whether api names Anthropic; an empty one does.
func anthropicAPI(api string) bool { return api == "" || api == "anthropic" }

// printOf identifies the model and the messages a request sends, to tell
// whether the prompt cache of the last call still holds them. It hashes the
// raw bytes on purpose: the prompt cache matches bytes, not JSON values.
func (s *Session) printOf(msgs []json.RawMessage) string {
	h := sha256.New()
	h.Write([]byte(s.client.Model().Model + "\x00"))
	for _, m := range msgs {
		h.Write(m)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// warmNote asks for the notes as the next message of the conversation, in the
// same request the last call made: same system prompt, tools and messages,
// then the instruction. While the prompt cache is warm the model reads the
// whole history from it at a tenth of the input price; the separate request
// summarize otherwise makes shares no prefix with the conversation and pays
// for all of it. The cache mark stays where the last call left it, so
// nothing is written for a request that will not be repeated. ok is false
// when the cache may be cold, the API has no such cache, or the reply is not
// usable; cost is then what a failed attempt cost.
func (s *Session) warmNote(ctx context.Context, instruction string, turnsKept int) (note string, cost float64, ok bool) {
	if !warmSummary || s.client == nil || !anthropicAPI(s.client.Model().API) || s.Meta.LastCallAt.IsZero() || len(s.messages) == 0 ||
		time.Since(s.Meta.LastCallAt) > s.cacheTTL()-idleMargin {
		return "", 0, false
	}
	// The last call ended at the message before the last reply of the model.
	prefix := 0
	for i := len(s.messages) - 1; i >= 0; i-- {
		var m struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(s.messages[i], &m) == nil && m.Role == "assistant" {
			prefix = i
			break
		}
	}
	// The cache is this model's, for exactly the messages the last call sent.
	if prefix == 0 || s.warmPrint != s.printOf(s.messages[:prefix]) {
		return "", 0, false
	}
	ask := "[harness] Stop here and do not run any command. " + instruction +
		"\n\nThe conversation to compact is everything above this message." +
		fmt.Sprintf(" The last %d turns stay in the conversation word for word, so give them little room.", turnsKept)
	msgs := append(append([]json.RawMessage(nil), s.messages...), s.client.UserMessage(ask, nil))
	reply, err := s.client.Send(llm.CachePrefix(ctx, prefix), s.Meta.System, msgs, true, llm.Events{})
	if err != nil {
		charge(s.Dir, "compact", s.client.Model().Model, llm.Usage{}, 0, err, map[string]any{"warm": true})
		return "", 0, false
	}
	cost = reply.Usage.Cost(s.client.Model().PriceOf())
	charge(s.Dir, "compact", s.client.Model().Model, reply.Usage, cost, nil, pricedExtra(s.client.Model(), map[string]any{"warm": true}))
	out := strings.TrimSpace(reply.Text)
	if reply.Stop != llm.StopEnd || out == "" || len(reply.Calls) > 0 {
		return "", cost, false
	}
	return compactedNote + out, cost, true
}

// noteFrom asks one client for the note on text, with no tools.
func (s *Session) noteFrom(ctx context.Context, c llm.Client, system, text string) (string, float64, error) {
	reply, err := c.Send(ctx, system, []json.RawMessage{c.UserMessage(text, nil)}, false, llm.Events{})
	if err != nil {
		charge(s.Dir, "compact", c.Model().Model, llm.Usage{}, 0, err, nil)
		return "", 0, err
	}
	cost := reply.Usage.Cost(c.Model().PriceOf())
	charge(s.Dir, "compact", c.Model().Model, reply.Usage, cost, nil, pricedExtra(c.Model(), nil))
	out := strings.TrimSpace(reply.Text)
	if reply.Stop != llm.StopEnd || out == "" {
		return "", cost, fmt.Errorf("the note came back unusable (stop %q, %d bytes)", reply.Stop, len(out))
	}
	return compactedNote + out, cost, nil
}

// summaryInput lays the conversation out as text for the summary request.
func summaryInput(parts []llm.Part) string {
	var b strings.Builder
	for _, p := range parts {
		switch p.Kind {
		case llm.PartUser:
			b.WriteString("USER: " + p.Text + "\n\n")
		case llm.PartNote:
			if t := withoutFooter(p.Text); t != "" {
				b.WriteString("FRAMEWORK NOTE: " + t + "\n\n")
			}
		case llm.PartText:
			b.WriteString("ASSISTANT: " + p.Text + "\n\n")
		case llm.PartCall:
			b.WriteString("COMMAND: " + p.Call.Command + "\n\n")
		case llm.PartResult:
			text, _ := llm.CutMiddle(withoutFooter(p.Text), compactKeepBytes)
			b.WriteString("RESULT: " + text + "\n\n")
		}
	}
	text := b.String()
	if len(text) > maxSummaryInput {
		text = "[the earlier part is left out]\n" + strings.ToValidUTF8(text[len(text)-maxSummaryInput:], "")
	}
	return text
}

// ContextPart is one share of the transcript: its bytes, and tokens scaled so
// that the parts sum to the context in use.
type ContextPart struct {
	Bytes  int   `json:"bytes"`
	Tokens int64 `json:"tokens"`
}

// ContextInfo is what the context holds, as _studio-agent/context answers.
type ContextInfo struct {
	Used        int64                  `json:"used"`
	Limit       int64                  `json:"limit"`
	Window      int64                  `json:"window"`
	WarnAt      int64                  `json:"warnAt"`
	CompactAt   int64                  `json:"compactAt"`
	Messages    int                    `json:"messages"`
	Compactions int                    `json:"compactions"`
	Parts       map[string]ContextPart `json:"parts"`
}

// Context says what the conversation holds, without a model call. It is
// answered while a prompt runs: it returns what the loop last published
// (publishContext), never reading the conversation itself.
func (s *Session) Context() ContextInfo {
	s.ctxMu.Lock()
	defer s.ctxMu.Unlock()
	info := s.ctxInfo
	info.Parts = make(map[string]ContextPart, len(s.ctxInfo.Parts))
	for k, v := range s.ctxInfo.Parts {
		info.Parts[k] = v
	}
	return info
}

// publishContext computes the context's contents from the conversation and
// keeps them for Context. The session's own goroutine calls it whenever the
// conversation or Meta.Context changes.
func (s *Session) publishContext() {
	info := s.computeContext()
	s.ctxMu.Lock()
	s.ctxInfo = info
	s.ctxMu.Unlock()
}

func (s *Session) computeContext() ContextInfo {
	info := ContextInfo{Used: s.Meta.Context, Messages: len(s.messages), Compactions: s.Meta.Compactions,
		Parts: map[string]ContextPart{}}
	var bytes = map[string]int{"system": len(s.Meta.System), "user": 0, "assistant": 0, "toolOutput": 0, "reasoning": 0}
	if s.client != nil {
		limit := s.contextLimit()
		info.Limit, info.Window = int64(limit), int64(s.client.Model().Window())
		info.WarnAt = int64(s.cfg.WarnFraction() * float64(limit))
		info.CompactAt = int64(s.cfg.CompactFraction() * float64(limit))
		for _, p := range s.client.History(s.messages) {
			switch p.Kind {
			case llm.PartUser, llm.PartNote:
				bytes["user"] += len(p.Text)
			case llm.PartText:
				bytes["assistant"] += len(p.Text)
			case llm.PartCall:
				bytes["assistant"] += len(p.Call.Command)
			case llm.PartResult:
				bytes["toolOutput"] += len(p.Text)
			case llm.PartThought:
				bytes["reasoning"] += len(p.Text)
			}
		}
	}
	// Tokens by largest remainder, so that they sum to used.
	names := []string{"system", "user", "assistant", "toolOutput", "reasoning"}
	total := 0
	for _, n := range names {
		total += bytes[n]
	}
	tok := map[string]int64{}
	rem := map[string]float64{}
	var sum int64
	for _, n := range names {
		if total > 0 {
			exact := float64(info.Used) * float64(bytes[n]) / float64(total)
			tok[n] = int64(exact)
			rem[n] = exact - float64(tok[n])
			sum += tok[n]
		}
	}
	for ; total > 0 && sum < info.Used; sum++ {
		best := names[0]
		for _, n := range names {
			if rem[n] > rem[best] {
				best = n
			}
		}
		tok[best]++
		rem[best] = -1
	}
	for _, n := range names {
		info.Parts[n] = ContextPart{Bytes: bytes[n], Tokens: tok[n]}
	}
	return info
}

// status calls ev.Status when it is set.
func (ev Events) status(st string) {
	if ev.Status != nil {
		ev.Status(st)
	}
}
