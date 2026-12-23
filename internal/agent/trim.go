package agent

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// The trim check asks the decision model, once per prompt, whether much of
// the old part of the conversation is command output or exploration whose
// result is recorded later and is no longer needed. The model may edit
// transcript.json to trim its context, but nothing else tells it when; only
// the compaction near the limit ever trimmed.
//
// It runs only at the start of a prompt whose prompt cache has gone cold:
// trimming in the middle of a turn breaks a warm cache, and the saving takes
// many calls to pay that back, while a cold cache is rebuilt anyway.
const (
	// trimFloor is the context, in tokens, below which nothing is asked.
	trimFloor = 30000
	// trimKeepTurns is how many of the latest turns count as current: only
	// tool results older than that could go.
	trimKeepTurns = 4
	// trimMinTokens is the least tokens in old tool results worth asking about.
	trimMinTokens = 5000
	// trimThreshold is the probability of yes at which the note is sent.
	trimThreshold = 0.7
	// trimResultBytes is how much of each command result the question sees.
	trimResultBytes = 500
	// trimWindowBytes is the size of one question's input: 24k tokens, well
	// under the decision input cap. The old part is split into windows of
	// this size less trimLatestBytes, each sent with the latest turns.
	trimWindowBytes = 24_000 * decide.BytesPerToken
	// trimLatestBytes is how much of the latest turns each window carries.
	trimLatestBytes = 8 * 1024
	// trimMaxWindows caps the questions of one check; of a longer old part
	// the newest windows are asked about.
	trimMaxWindows = 8
)

const trimName = "trim"

const trimAsk = "The text has a coding agent's conversation: an old part to judge, then its latest turns, which are still in use. " +
	"Is a large part of the OLD part command output or exploration whose result is already recorded later (in a commit, the plan file, a PR, or a summary in a reply) and is no longer needed to continue the work? " +
	"Count only what the latest turns and the later work do not still depend on."

// trimResultTokens estimates the tokens in the tool results older than the
// last trimKeepTurns turns, scaling their bytes to the context in use. It
// also returns the index of the first message of the latest turns.
func (s *Session) trimResultTokens() (old int64, cut int) {
	cut, _ = compactCutKeeping(s.messages, math.MaxInt, trimKeepTurns)
	total := totalBytes(s.messages)
	if cut == 0 || total == 0 {
		return 0, cut
	}
	n := 0
	for _, p := range s.client.History(s.messages[:cut]) {
		if p.Kind == llm.PartResult {
			n += len(withoutFooter(p.Text))
		}
	}
	return int64(float64(n) * float64(s.Meta.Context) / float64(total)), cut
}

// trimWindows splits the old entries into questions' inputs: each the old
// part (a run of entries) followed by the latest turns. The inputs together
// cover the whole old part, up to trimMaxWindows of its newest windows; the
// number left out is returned.
func trimWindows(old, latest []string, qs []decide.Question) (inputs []string, skipped int) {
	latestText := strings.Join(newestEntries(latest, trimLatestBytes), "")
	room := min(trimWindowBytes, decide.InputBytes(qs)) - len(latestText) - 200
	room = max(room, 1000)
	var windows []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			windows = append(windows, b.String())
			b.Reset()
		}
	}
	for _, e := range old {
		if b.Len() > 0 && b.Len()+len(e) > room {
			flush()
		}
		b.WriteString(e)
	}
	flush()
	if len(windows) > trimMaxWindows {
		skipped = len(windows) - trimMaxWindows
		windows = windows[skipped:]
	}
	for _, w := range windows {
		inputs = append(inputs, decide.Fit("A coding agent's conversation.\n\nOLD part, to judge:\n",
			w+"\nLATEST turns, still in use:\n"+latestText, qs))
	}
	return inputs, skipped
}

// checkTrim is the trim check, run before the first model call of a prompt
// (see the constants). It leaves a note for the model's next tool results in
// s.trimPending when a window of the old part looks spent. Failures and a
// missing decision model leave none: it is guidance, not a gate. Every check
// is logged as a trim_check event, a failed one with its error.
func (s *Session) checkTrim(ctx context.Context) {
	s.trimPending = ""
	if s.cfg.Decision == nil || s.client == nil || ctx.Err() != nil || s.Meta.LastCallAt.IsZero() {
		return
	}
	if s.Meta.Context < trimFloor || time.Since(s.Meta.LastCallAt) <= s.cacheTTL()-idleMargin {
		return
	}
	old, cut := s.trimResultTokens()
	if old < trimMinTokens {
		return
	}
	qs := []decide.Question{{Name: trimName, Ask: trimAsk}}
	inputs, skipped := trimWindows(s.entriesOf(s.messages[:cut], true, trimResultBytes), s.entriesOf(s.messages[cut:], true, trimResultBytes), qs)
	type answer struct {
		p      float64
		tokens int64
		err    error
	}
	answers := make([]answer, len(inputs))
	var wg sync.WaitGroup
	for i, in := range inputs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			probs, tokens, err := decide.Ask(cctx, *s.cfg.Decision, in, qs)
			answers[i] = answer{probs[trimName], tokens, err}
		}()
	}
	wg.Wait()

	var ps []float64
	var errs []string
	var tokens int64
	var inBytes, maxP = 0, 0.0
	for i, a := range answers {
		inBytes += len(inputs[i])
		if a.err != nil {
			s.ledger(trimName, llm.Usage{}, 0, a.err)
			errs = append(errs, a.err.Error())
			continue
		}
		s.ledger(trimName, llm.Usage{In: a.tokens}, float64(a.tokens)*s.cfg.Decision.PerM/1e6, nil)
		tokens += a.tokens
		ps = append(ps, a.p)
		maxP = max(maxP, a.p)
	}
	flagged := maxP >= trimThreshold
	fields := map[string]any{"p": maxP, "window_p": ps, "windows": len(inputs), "windows_skipped": skipped,
		"threshold": trimThreshold, "context": s.Meta.Context, "old_result_tokens": old,
		"input_bytes": inBytes, "input_tokens": tokens, "flagged": flagged}
	if len(errs) > 0 {
		fields["errors"] = errs
		fields["error"] = errs[0]
	}
	s.event("trim_check", fields)
	if !flagged {
		return
	}
	s.trimPending = fmt.Sprintf("[harness] A cheap automatic check (a small decision model, which can be wrong) suggests that part of the old conversation is command output or exploration whose result is already recorded later and is no longer needed. About %d of the %d context tokens (%d%%) are command results older than the last %d turns. If you agree, trim them: edit $%s/transcript.json to drop or shorten what you no longer need. Every command's full output stays in $%s/out.\n",
		old, s.Meta.Context, old*100/max(s.Meta.Context, 1), trimKeepTurns, SessionEnv, SessionEnv)
}

// takeTrimNote returns the trim note for the next tool results, once.
func (s *Session) takeTrimNote() string {
	n := s.trimPending
	s.trimPending = ""
	return n
}
