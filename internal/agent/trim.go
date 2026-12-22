package agent

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// The trim check asks the decision model, every few model calls once the
// context is past a floor, whether much of the conversation is command output
// or exploration whose result is recorded later and is no longer needed. The
// model may edit transcript.json to trim its context, but nothing else tells
// it when; only the compaction near the limit ever trimmed.
const (
	// trimFloor is the context, in tokens, below which nothing is asked.
	trimFloor = 30000
	// trimEvery is how many model calls pass between two questions.
	trimEvery = 4
	// trimKeepTurns is how many of the latest turns count as current: only
	// tool results older than that could go.
	trimKeepTurns = 4
	// trimMinTokens is the least tokens in old tool results worth asking about.
	trimMinTokens = 5000
	// trimGrowth is how much the context must grow after a note before the
	// next question, unless the model has edited the transcript since.
	trimGrowth = 15000
	// trimThreshold is the probability of yes at which the note is sent.
	trimThreshold = 0.7
	// trimResultBytes is how much of each command result the question sees.
	trimResultBytes = 500
	// trimInputMax is the most text one question is given; the oldest part is
	// left out beyond it.
	trimInputMax = 100 * 1024
)

const trimName = "trim"

const trimAsk = "Is a large part of this conversation command output or exploration whose result is already recorded later (in a commit, the plan file, a PR, or a summary in a reply) and is no longer needed to continue the work? Count only what the later work does not still depend on."

// oldResultTokens estimates the tokens in the tool results older than the
// last trimKeepTurns turns, scaling their bytes to the context in use.
func (s *Session) oldResultTokens() int64 {
	cut, _ := compactCutKeeping(s.messages, math.MaxInt, trimKeepTurns)
	total := totalBytes(s.messages)
	if cut == 0 || total == 0 {
		return 0
	}
	n := 0
	for _, p := range s.client.History(s.messages[:cut]) {
		if p.Kind == llm.PartResult {
			n += len(withoutFooter(p.Text))
		}
	}
	return int64(float64(n) * float64(s.Meta.Context) / float64(total))
}

// trimInput lays the conversation out for the question, with each command
// result cut short.
func (s *Session) trimInput() string {
	var b strings.Builder
	for _, p := range s.client.History(s.messages) {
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
			t := withoutFooter(p.Text)
			short, _ := llm.CutMiddle(t, trimResultBytes)
			fmt.Fprintf(&b, "RESULT (%d bytes): %s\n\n", len(t), short)
		}
	}
	text := b.String()
	if len(text) > trimInputMax {
		text = "[the earlier part is left out]\n" + strings.ToValidUTF8(text[len(text)-trimInputMax:], "")
	}
	return "A coding agent's conversation so far:\n\n" + text
}

// trimNote asks the decision model whether the transcript is worth trimming
// and returns the note for the model's next tool results, or "". Failures and
// a missing decision model give "": it is guidance, not a gate. After a note
// it is not asked again until the context has grown by trimGrowth from the
// lowest it has been since the note (a compaction can shrink it) or the
// model has edited the transcript.
func (s *Session) trimNote(ctx context.Context) string {
	if s.cfg.Decision == nil || ctx.Err() != nil {
		return ""
	}
	if s.Meta.Context < trimFloor || s.Meta.Turn-s.trimAsked < trimEvery {
		return ""
	}
	if s.trimNoted {
		s.trimNotedAt = min(s.trimNotedAt, s.Meta.Context)
		if s.Meta.Context < s.trimNotedAt+trimGrowth {
			return ""
		}
	}
	old := s.oldResultTokens()
	if old < trimMinTokens {
		return ""
	}
	s.trimAsked = s.Meta.Turn
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probs, tokens, err := decide.Ask(ctx, *s.cfg.Decision, s.trimInput(), []decide.Question{{Name: trimName, Ask: trimAsk}})
	if err != nil {
		s.ledger(trimName, llm.Usage{}, 0, err)
		return ""
	}
	s.ledger(trimName, llm.Usage{In: tokens}, float64(tokens)*s.cfg.Decision.PerM/1e6, nil)
	p := probs[trimName]
	flagged := p >= trimThreshold
	s.event("trim_check", map[string]any{"p": p, "threshold": trimThreshold, "context": s.Meta.Context,
		"old_result_tokens": old, "flagged": flagged})
	if !flagged {
		return ""
	}
	s.trimNoted, s.trimNotedAt = true, s.Meta.Context
	return fmt.Sprintf("[harness] A cheap automatic check (a small decision model, which can be wrong) suggests that much of this conversation is command output or exploration whose result is already recorded later and is no longer needed. About %d of the %d context tokens are command results older than the last %d turns. If you agree, trim them: edit $%s/transcript.json to drop or shorten what you no longer need. Every command's full output stays in $%s/out.\n",
		old, s.Meta.Context, trimKeepTurns, SessionEnv, SessionEnv)
}
