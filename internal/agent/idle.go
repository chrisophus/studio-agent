package agent

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// What compactIdle does, in tokens of context and in time.
const (
	// compactDefault is the context at which Anthropic's own compaction starts
	// when it is given no trigger. The four levels below were 20k, 30k, 60k and
	// 100k. None has a measurement on the current models, so they start from
	// the API's value, which is not measured here yet either.
	compactDefault = 150_000
	// idleMin: below this nothing is worth a summary call.
	idleMin = compactDefault
	// idleWarmMin: a warm cache is only given up for a topic change above this.
	idleWarmMin = compactDefault
	// idleRelatedMin: a cold cache and a related request compact above this.
	idleRelatedMin = compactDefault
	// idleFailOpen: when the decision model fails, a cold cache above this compacts.
	idleFailOpen = compactDefault
	// idleUnrelated: the request continues the work when p is at least this.
	idleUnrelated = 0.3
	// idleMargin: the cache counts as cold this long before its TTL ends,
	// as the prompt then takes a moment to reach the API.
	idleMargin = 30 * time.Second
	// idleTask: a request about something else only compacts when the
	// decision model puts the chance that it asks for work at least this; a
	// greeting or a test message is unrelated but starts nothing.
	idleTask = 0.5
	// idleKeepTurns: turns kept when the request is about something else.
	idleKeepTurns = 2
	// topicResultBytes is how much of each command result the topic question sees.
	topicResultBytes = 300
)

const relatedQuestion = "The text has a new request from a user and, after it, the recent conversation between the user and a coding agent (the user's messages, the agent's replies, its commands with short results), oldest first. " +
	"Does the new request continue the same work as that conversation (the same task, files, bug or topic, a follow-up, a correction, an answer to or a question about the agent's last reply)? " +
	"A short reply to what the agent last said continues the work. Answer no when it is about something different."

const taskQuestion = "Does the new request ask for work: a task, a question to answer, or a change to make? " +
	"Answer no when it is only a greeting, a test message, thanks, an acknowledgement or small talk."

// cacheTTL is how long the prompt cache of the session's tier lives.
func (s *Session) cacheTTL() time.Duration {
	if s.client != nil && s.client.Model().CacheTTL == "1h" {
		return time.Hour
	}
	return 5 * time.Minute
}

// compactIdle runs before the first model call of a prompt. A cache that has
// gone cold makes the next call pay the whole context again, so that is the
// cheapest moment to shrink it; and a request about something else does not
// need the old work in the context at all. Cold cache and a related request:
// compact above idleRelatedMin. Unrelated request: compact keeping the last
// idleKeepTurns turns, above idleMin (cold) or idleWarmMin (warm); a request
// that asks for no work counts as related. When the
// decision model fails, only a cold cache above idleFailOpen compacts.
// The request is passed to the summary as what to keep.
func (s *Session) compactIdle(ctx context.Context, text string, ev Events) {
	if s.cfg.NoIdleCompact || s.client == nil || s.Meta.LastCallAt.IsZero() || s.Meta.Context < idleMin {
		return
	}
	cold := time.Since(s.Meta.LastCallAt) > s.cacheTTL()-idleMargin
	size := s.Meta.Context
	if !cold && size < idleWarmMin {
		return
	}
	// The question is only worth asking when a path it decides could compact.
	// A turn the harness starts (a job's news) continues the work that began
	// the job: it is never a change of topic, and the model is not asked.
	harness := strings.HasPrefix(text, "[harness]")
	canTopic := !harness && cutsAny(s.messages, idleKeepTurns)
	canRelated := cold && size >= idleRelatedMin && cutsAny(s.messages, compactKeepTurns)
	if !canTopic && !canRelated {
		return
	}
	p, task, known := -1.0, -1.0, false
	if harness {
		p, known = 1, true
	} else if s.cfg.Decision != nil && strings.TrimSpace(text) != "" {
		ev.status("checking context")
		p, task = s.related(ctx, text)
		ev.status("")
		known = true
		if ctx.Err() != nil {
			return
		}
		if p < 0 {
			known = false
		}
	}
	var reason string
	keep := 0
	// A request that asks for nothing (a greeting, a test message) is not a
	// change of topic: it is treated like a related one.
	topic := p < idleUnrelated && (task < 0 || task >= idleTask)
	switch {
	case known && topic && canTopic:
		reason, keep = "topic", idleKeepTurns
	case known && !topic && canRelated:
		reason = "idle"
	case !known && canRelated && size >= idleFailOpen:
		reason = "idle"
	default:
		return
	}
	s.idleKeep = keep
	defer func() { s.idleKeep = 0 }()
	note := "The user's next request is: " + cut(text, 2000) + "\nKeep what is needed for it."
	res, changed := s.compact(ctx, ev, note, true, reason)
	fields := map[string]any{"reason": reason, "cold": cold, "context": size, "changed": changed}
	if known {
		fields["p_related"] = p
	}
	if task >= 0 {
		fields["p_task"] = task
	}
	if res.Err != nil {
		fields["error"] = res.Err.Error()
	}
	s.event("idle_compact", fields)
}

// cutsAny says whether compacting and keeping keep turns would cut anything.
func cutsAny(messages []json.RawMessage, keep int) bool {
	c, _ := compactCutKeeping(messages, 1<<60, keep)
	return c > 0
}

// idleWindowBytes is how much recent conversation the topic question sees:
// 24k tokens at the decision input's bytes-per-token estimate.
const idleWindowBytes = 24_000 * decide.BytesPerToken

// relatedInput is the new request followed by the recent conversation,
// newest turns first in priority: as many of the latest messages (the user's,
// the agent's replies, its commands with short results) as fit in
// idleWindowBytes and under the decision input cap with qs, oldest first.
func (s *Session) relatedInput(text string, qs []decide.Question) string {
	head := "New request:\n" + cut(text, 2000) + "\n\nThe conversation so far, oldest first:\n"
	room := min(idleWindowBytes, decide.InputBytes(qs)-len(head))
	return decide.Fit(head, strings.Join(newestEntries(s.conversationEntries(false, topicResultBytes), room), ""), qs)
}

// related is the decision model's probability that text continues the recent
// conversation, and that it asks for work at all; each is -1 when it could
// not tell.
func (s *Session) related(ctx context.Context, text string) (continues, task float64) {
	// Sized for up to ~24k tokens of input, like one trim-check window.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	qs := []decide.Question{{Name: "continues", Ask: relatedQuestion}, {Name: "task", Ask: taskQuestion}}
	probs, tokens, err := decide.Ask(ctx, *s.cfg.Decision, s.relatedInput(text, qs), qs)
	if err != nil {
		s.ledger("idle", llm.Usage{}, 0, err)
		return -1, -1
	}
	s.ledger("idle", llm.Usage{In: tokens}, float64(tokens)*s.cfg.Decision.PerM/1e6, nil)
	continues, task = -1, -1
	if p, ok := probs["continues"]; ok {
		continues = p
	}
	if p, ok := probs["task"]; ok {
		task = p
	}
	return continues, task
}
