package agent

import (
	"context"
	"fmt"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// Setup is what the system prompt is built from. A session whose tier is
// still open keeps it in meta.json, because the prompt names the tier's image
// block and so cannot be written until the tier is known.
type Setup struct {
	Instructions string `json:"instructions,omitempty"`
	NoHelpers    bool   `json:"no_helpers,omitempty"`
}

// TierChoice is how a session started with tier "auto" picked its tier.
type TierChoice struct {
	Tier string `json:"tier"`
	// P is the decision model's probability that the task is small, fully
	// specified and low risk.
	P         float64 `json:"p"`
	Threshold float64 `json:"threshold"`
	// Error is set when the decision model failed and the strong tier was
	// taken as the safe default.
	Error string `json:"error,omitempty"`
}

// String puts the choice on one line for a driver to show.
func (c TierChoice) String() string {
	if c.Error != "" {
		return fmt.Sprintf("[tier] %s (the decision model failed: %s)", c.Tier, c.Error)
	}
	return fmt.Sprintf("[tier] %s (small, specified, low-risk task: p=%.2f, threshold %.2f)", c.Tier, c.P, c.Threshold)
}

const smallTaskQuestion = "This is a task given to a coding agent. Is the task small, fully specified and low risk: a contained change with no open design choices, nothing hard to undo, and nothing that needs deep investigation?"

// setTier fixes the tier that runs the loop and writes the system prompt for
// it. It is called once per session, before the first request, so the system
// prompt never changes after the model has seen it.
func (s *Session) setTier(tier string, setup Setup) error {
	client, err := s.cfg.Client(tier)
	if err != nil {
		return err
	}
	var tiers []string
	if !setup.NoHelpers {
		tiers = s.cfg.TierNames()
	}
	s.client = client
	s.Meta.Tier = tier
	s.Meta.Setup = nil
	s.Meta.System = systemPrompt(transcriptRef, client.ImagePart(), selfName(), tiers,
		s.cfg.Decision != nil && !setup.NoHelpers, s.cfg.Instructions, setup.Instructions)
	return nil
}

// chooseTier settles a session started with tier "auto" from its first task.
// Without a decision model (say the config changed since the session began)
// the main tier runs it.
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
		return s.setTier(tier, setup)
	}
	choice := TierChoice{Tier: config.Strong, Threshold: d.AutoThreshold}
	if choice.Threshold == 0 {
		choice.Threshold = 0.8
	}
	dctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	probs, tokens, err := decide.Ask(dctx, *d, task, []decide.Question{{Name: "small_task", Ask: smallTaskQuestion}})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		choice.Error = err.Error()
		s.ledger("tier", llm.Usage{}, 0, err)
	} else {
		s.ledger("tier", llm.Usage{In: tokens}, float64(tokens)*d.PerM/1e6, nil)
		choice.P = probs["small_task"]
		if choice.P >= choice.Threshold {
			choice.Tier = config.Medium
		}
	}
	if err := s.setTier(choice.Tier, setup); err != nil {
		return err
	}
	s.Meta.TierChoice = &choice
	f := map[string]any{"tier": choice.Tier, "p": choice.P, "threshold": choice.Threshold}
	if choice.Error != "" {
		f["error"] = choice.Error
	}
	s.event("tier", f)
	if ev.Tier != nil {
		ev.Tier(choice)
	}
	return nil
}
