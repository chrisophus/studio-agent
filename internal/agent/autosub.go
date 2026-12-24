package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// The hand-off check asks the decision model, once per prompt and after the
// loop's second model call (the prompt's text alone does not say how long it
// will run), whether the prompt is an exploration loop whose details will not
// be needed afterwards: watching CI, polling, digging through logs, searching
// history, reading code to answer a question. If so the model's next tool
// results carry a note suggesting `studio-agent sub -tier cheap`. The saving
// comes from the price gap between models, so the suggestion names the cheap
// tier. It is guidance: the model decides, and the harness starts nothing.
// Off unless the config sets "auto_sub".
const (
	// autoSubAfter is the model call of a prompt after which the check runs.
	autoSubAfter = 2
	// autoSubThreshold is the probability of yes at which the note is sent.
	autoSubThreshold = 0.7
	// autoSubInputBytes is how much of the prompt so far the question sees.
	autoSubInputBytes = 12 * 1024
	// autoSubResultBytes is how much of each command result the question sees.
	autoSubResultBytes = 500
)

const autoSubName = "autosub"

const autoSubAsk = "The text is the start of a coding agent's work on one request. " +
	"Is the rest of it likely a loop of exploration, such as watching CI or polling, digging through logs, searching history, or reading code to answer a question, " +
	"whose details will not be needed afterwards, only a short result? " +
	"Answer no when the work involves merging, judging a review, changing code, or anything that needs the conversation's earlier context."

// checkAutoSub is the hand-off check, called after a model call with the
// number of the prompt's model calls so far (n) and the index in s.messages
// of the prompt's first message. It leaves a note in s.autoSubPending when the
// decision model says yes. Failures leave none; each check is logged as an
// autosub_check event.
func (s *Session) checkAutoSub(ctx context.Context, n, start int) {
	if n != autoSubAfter || !s.cfg.AutoSub || s.cfg.Decision == nil || s.client == nil ||
		s.Meta.Parent != "" || s.noHelpers != "" || ctx.Err() != nil || start < 0 || start >= len(s.messages) {
		return
	}
	text := strings.Join(newestEntries(s.entriesOf(s.messages[start:], false, autoSubResultBytes), autoSubInputBytes), "")
	qs := []decide.Question{{Name: autoSubName, Ask: autoSubAsk}}
	in := decide.Fit("A coding agent's conversation.\n\n", text, qs)
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	probs, tokens, err := decide.Ask(cctx, *s.cfg.Decision, in, qs)
	fields := map[string]any{"threshold": autoSubThreshold, "turn": s.Meta.Turn, "input_bytes": len(in)}
	if err != nil {
		s.ledger(autoSubName, llm.Usage{}, 0, err)
		fields["error"] = err.Error()
		s.event("autosub_check", fields)
		return
	}
	cost := float64(tokens) * s.cfg.Decision.PerM / 1e6
	s.ledger(autoSubName, llm.Usage{In: tokens}, cost, nil)
	p := probs[autoSubName]
	flagged := p >= autoSubThreshold
	fields["p"], fields["input_tokens"], fields["cost"], fields["flagged"] = p, tokens, cost, flagged
	s.event("autosub_check", fields)
	if !flagged {
		return
	}
	s.autoSubOffered.Store(true)
	s.autoSubPending = fmt.Sprintf("[harness] A cheap automatic check (a small decision model, which can be wrong) suggests the rest of this request is an exploration loop whose details you will not need afterwards. If you agree, hand it to a sub-agent on the cheap tier, which returns only its final reply: studio-agent sub -tier %s \"<the task, with the facts it needs>\". Keep merges, review judgements and code changes with you.\n", config.Cheap)
}

// takeAutoSubNote returns the hand-off note for the next tool results, once.
func (s *Session) takeAutoSubNote() string {
	n := s.autoSubPending
	s.autoSubPending = ""
	return n
}

// subSaving is what a sub-agent's tokens would have cost at the parent's
// prices (mainCost) and what the hand-off saved (mainCost less cost). ok is
// false when either price is unknown.
func subSaving(parent, sub *Session) (mainCost, saved float64, ok bool) {
	if parent == nil || parent.client == nil || sub.CostUnknown() || !parent.client.Model().PriceKnown() {
		return 0, 0, false
	}
	// Priced per call by the long-prompt rule would need the calls one by one;
	// the totals are close enough for an estimate.
	mainCost = sub.Meta.Usage.Cost(parent.client.Model().PriceOf())
	return mainCost, mainCost - sub.Cost(), true
}
