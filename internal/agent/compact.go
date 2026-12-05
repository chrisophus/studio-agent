package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// The context limit has two steps. A call that reports a context at or above
// the warning share of the limit makes the next status line ask the model to
// shorten its transcript. A call at or above the compaction share makes the
// framework replace everything before the last few turns with a summary
// before the next request.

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
	var turns []int
	for i, m := range messages {
		var probe struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(m, &probe) == nil && probe.Role == "assistant" {
			turns = append(turns, i)
		}
	}
	if len(turns) <= compactKeepTurns {
		return 0, 0
	}
	for k := compactKeepTurns; ; k-- {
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
	before := s.Meta.Context
	bytesBefore := totalBytes(s.messages)
	// Tokens are estimated from bytes at the conversation's own rate.
	perByte := float64(before) / float64(max(bytesBefore, 1))
	// The kept turns may take nine tenths of the warning level: the rest is
	// for the note.
	cut, turnsKept := compactCut(s.messages, int(0.9*s.cfg.WarnFraction()*float64(limit)/perByte))
	f := map[string]any{"context_before": before, "limit": limit, "messages_before": len(s.messages)}
	pct := int(float64(before) / float64(limit) * 100)

	var cost float64
	summary, by, err := "", "", error(nil)
	if cut > 0 {
		summary, by, cost, err = s.summarize(ctx, s.messages[:cut])
		if ctx.Err() != nil {
			return false
		}
	}
	var messages []json.RawMessage
	var thought string
	switch {
	case cut > 0 && err == nil:
		first := s.client.UserMessage(summary, nil)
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
			return false
		}
		messages = s.client.StripThinking(short, first)
		f["messages_removed"], f["bytes_saved"] = 0, saved
		thought = fmt.Sprintf("The context was at %d of %d tokens (%d%%) and %s: the oldest command results were cut to their first and last %d bytes instead (%d bytes saved).\n",
			before, limit, pct, why, compactKeepBytes, saved)
	}
	s.messages = messages
	after := int64(float64(before) * float64(totalBytes(messages)) / float64(max(bytesBefore, 1)))
	f["messages_after"], f["context_after"], f["cost"] = len(messages), after, cost
	s.Meta.Context = after
	if float64(after) < s.cfg.WarnFraction()*float64(limit) {
		s.warned = false
	}
	s.event("compact", f)
	if ev.Thought != nil {
		ev.Thought(thought)
	}
	_ = s.save()
	return true
}

// summarize writes the note that replaces messages. The loop's own model is
// asked first: one extra call, without tools, on the conversation laid out as
// text (a history that holds tool calls is refused by some APIs when no tools
// are offered). If that fails, the cheap tier is asked for the same note. It
// says which model wrote it. What each call cost is charged to the ledger, a
// failed one too; the error is the last one when both fail.
func (s *Session) summarize(ctx context.Context, messages []json.RawMessage) (note, by string, cost float64, err error) {
	text := summaryInput(s.client.History(messages))
	note, c, err := s.noteFrom(ctx, s.client, text)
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
	note, c, cerr = s.noteFrom(ctx, cheap, text)
	cost += c
	if cerr != nil {
		return "", "", cost, fmt.Errorf("%v; the cheap tier: %v", err, cerr)
	}
	return note, "cheap", cost, nil
}

// noteFrom asks one client for the note on text, with no tools.
func (s *Session) noteFrom(ctx context.Context, c llm.Client, text string) (string, float64, error) {
	reply, err := c.Send(ctx, summarySystem, []json.RawMessage{c.UserMessage(text, nil)}, false, llm.Events{})
	if err != nil {
		charge(s.Dir, "compact", c.Model().Model, llm.Usage{}, 0, err, nil)
		return "", 0, err
	}
	cost := reply.Usage.Cost(c.Model().PriceOf())
	charge(s.Dir, "compact", c.Model().Model, reply.Usage, cost, nil, nil)
	out := strings.TrimSpace(reply.Text)
	if reply.Stop != llm.StopEnd || out == "" {
		return "", cost, fmt.Errorf("the note came back unusable (stop %q, %d bytes)", reply.Stop, len(out))
	}
	return "[harness] The conversation before this point was compacted to save context. These notes stand in for it:\n\n" + out, cost, nil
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
