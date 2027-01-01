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

// Setup is what the system prompt is built from. A session started with tier
// "auto" keeps it in meta.json: the prompt names the tier's image block, so it
// cannot be written until the tier is known, and is written again when the
// session moves to the strong tier.
type Setup struct {
	Instructions string `json:"instructions,omitempty"`
	NoHelpers    bool   `json:"no_helpers,omitempty"`
	// Project is the instruction files' text, read once when the session
	// started.
	Project string `json:"project,omitempty"`
}

// ReasonStart is the reason of a session's first tier choice.
const ReasonStart = "start"

// TierChoice is a choice of tier made for a session started with tier "auto":
// where it starts, and the move to strong.
type TierChoice struct {
	Tier string `json:"tier"`
	// From is the tier a move left; empty for the start.
	From string `json:"from,omitempty"`
	// Reason is "start", or "escalate: ..." for a move.
	Reason string `json:"reason,omitempty"`
	// P is the decision model's probability that the task is large,
	// open-ended or high risk.
	P         float64 `json:"p"`
	Threshold float64 `json:"threshold"`
	// Error is set when the decision model failed and the session started on
	// the medium tier without its answer.
	Error string `json:"error,omitempty"`
}

// String puts the choice on one line for a driver to show.
func (c TierChoice) String() string {
	switch {
	case c.From != "":
		return fmt.Sprintf("[tier] %s -> %s (%s)", c.From, c.Tier, c.Reason)
	case c.Error != "":
		return fmt.Sprintf("[tier] %s (the decision model failed: %s)", c.Tier, c.Error)
	}
	return fmt.Sprintf("[tier] %s (large, open-ended or high-risk task: p=%.2f, threshold %.2f)", c.Tier, c.P, c.Threshold)
}

const largeTaskQuestion = "This is a task given to a coding agent. Is the task large, open-ended or high risk: a change that spans many files or places, has open design choices, is hard to undo, or needs deep investigation?"

// failuresToEscalate is how many times one command may fail in a prompt before
// an auto session moves to the strong tier.
const failuresToEscalate = 3

// setTier fixes the tier that runs the loop and writes the system prompt for
// it. It is called when the session starts or, for an auto session, when it
// picks its first tier and again when it moves to strong.
func (s *Session) setTier(tier string, setup Setup) error {
	client, err := s.newClient(tier)
	if err != nil {
		return err
	}
	var tiers []string
	if !setup.NoHelpers {
		tiers = s.cfg.TierNames()
	}
	var mcp []string
	if !setup.NoHelpers {
		mcp = mcpNames(s.mcpServers)
	}
	s.client = client
	s.tierMu.Lock()
	s.Meta.Tier = tier
	s.tierMu.Unlock()
	previous := ""
	if s.Meta.Previous != "" {
		previous = fmt.Sprintf(previousPrompt, PreviousEnv)
	}
	// A client that keeps the conversation in a shape of its own says so,
	// or the model edits the file as if it were the API's input.
	layout := ""
	if l, ok := client.(llm.Layouter); ok {
		layout = l.Layout(transcriptRef)
	}
	s.Meta.System = systemPrompt(s.Meta.Mode, transcriptRef, client.ImagePart(), selfName(), tiers,
		s.cfg.Decision != nil && !setup.NoHelpers, !setup.NoHelpers && SearchTier(s.cfg) != "", mcp, layout, previous, setup.Project, s.cfg.Instructions, setup.Instructions)
	s.Meta.System = s.fitPromptToSandbox(s.Meta.System)
	return nil
}

// chooseTier settles where a session started with tier "auto" begins, from
// its first task: on the medium tier, unless the decision model says the task
// is plainly large or risky. Without a decision model (say the config changed
// since the session began) the main tier runs it.
func (s *Session) chooseTier(ctx context.Context, task string, ev Events) error {
	setup := Setup{}
	if s.Meta.Setup != nil {
		setup = *s.Meta.Setup
	}
	d := s.cfg.Decision
	if d == nil {
		tier := s.cfg.Main
		if tier == config.Auto {
			tier = config.Strong
		}
		if err := s.setTier(tier, setup); err != nil {
			return err
		}
		return nil
	}
	choice := TierChoice{Tier: config.Medium, Reason: ReasonStart, Threshold: d.StrongThreshold()}
	dctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	probs, tokens, err := decide.Ask(dctx, *d, task, []decide.Question{{Name: "large_task", Ask: largeTaskQuestion}})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		choice.Error = err.Error()
		s.ledger("tier", llm.Usage{}, 0, err)
	} else {
		s.ledger("tier", llm.Usage{In: tokens}, float64(tokens)*d.PerM/1e6, nil)
		choice.P = probs["large_task"]
		if choice.P >= choice.Threshold {
			choice.Tier = config.Strong
		}
	}
	if err := s.setTier(choice.Tier, setup); err != nil {
		return err
	}
	s.Meta.TierChoice = &choice
	f := map[string]any{"tier": choice.Tier, "reason": choice.Reason, "p": choice.P, "threshold": choice.Threshold}
	if choice.Error != "" {
		f["error"] = choice.Error
	}
	s.event("tier", f)
	if ev.Tier != nil {
		ev.Tier(choice)
	}
	return nil
}

// escalation decides, between two model calls of a prompt, whether an auto
// session on the medium tier moves to strong: because one command has failed
// three times (failures counts them by command text) or because the prompt has
// taken the configured number of model turns. It returns the reason, or "".
func (s *Session) escalation(failures map[string]int, promptTurns int) string {
	// Only a session that picked its tier itself moves, and only up. One saved
	// by older code has no Setup (it was cleared once the tier was chosen), so
	// the strong prompt could not be rebuilt faithfully: it stays where it is.
	if s.Meta.TierPinned || s.Meta.TierChoice == nil || s.Meta.Setup == nil || s.Meta.Tier == config.Strong || s.cfg.Decision == nil {
		return ""
	}
	// The transcript is in the wire format of the tier that wrote it, so it
	// moves only between tiers that speak the same one; and the strong tier
	// must exist, or the move would fail in the middle of a prompt.
	strong, ok := s.cfg.Tiers[config.Strong]
	cur, curOK := s.cfg.Tiers[s.Meta.Tier]
	if !ok || !curOK || wireFormat(strong.API) != wireFormat(cur.API) {
		return ""
	}
	for _, n := range failures {
		if n >= failuresToEscalate {
			return fmt.Sprintf("escalate: check failed %d times", failuresToEscalate)
		}
	}
	if turns := s.cfg.Decision.EscalateTurns(); promptTurns >= turns {
		return fmt.Sprintf("escalate: %d turns", turns)
	}
	return ""
}

// keepsReasoning says whether the reasoning in the conversation can stay after
// a move from a tier that had the system prompt system. Claude's API takes the
// blocks of another Claude model: the new model reads those it can (Opus 5.5
// reads Sonnet 5.5's and Haiku 5.5's) and the API drops the rest without
// charge. But a block is tied to all that came before it, so a system prompt
// that changed in the move makes them invalid.
func (s *Session) keepsReasoning(system string) bool {
	return anthropicAPI(s.client.Model().API) && s.Meta.System == system
}

// escalate moves the session to the strong tier. The conversation carries
// over, with its reasoning blocks when kept is true (see keepsReasoning).
func (s *Session) escalate(reason string, ev Events) (kept bool, err error) {
	setup := Setup{}
	if s.Meta.Setup != nil {
		setup = *s.Meta.Setup
	}
	from, system := s.Meta.Tier, s.Meta.System
	if err := s.setTier(config.Strong, setup); err != nil {
		return false, err
	}
	kept = s.keepsReasoning(system)
	reasoning := "You may not be shown all of its reasoning"
	if !kept {
		s.messages = s.client.StripThinking(s.messages, 0)
		reasoning = "Its reasoning was removed"
	}
	s.Meta.Escalated = reason
	// Neither model would know otherwise: the new one inherits plans that are
	// not its own (asked for by the agent itself, 2026-12-06).
	// It goes in as a message, before the new model's first call: a status
	// line would only reach it one call later.
	s.messages = append(s.messages, s.client.UserMessage(fmt.Sprintf(
		"[harness] this session just moved from the %s model to the %s model (%s). You are the %s model, and the turns above are the other model's. %s, so check a half-finished step before you continue it.",
		from, config.Strong, strings.TrimPrefix(reason, "escalate: "), config.Strong, reasoning), nil))
	s.event("tier", map[string]any{"tier": config.Strong, "from": from, "reason": reason})
	if ev.Tier != nil {
		ev.Tier(TierChoice{Tier: config.Strong, From: from, Reason: reason})
	}
	return kept, s.save()
}

// wireFormat names the API a tier speaks; an empty one is "anthropic".
func wireFormat(api string) string {
	if api == "" {
		return "anthropic"
	}
	return api
}
