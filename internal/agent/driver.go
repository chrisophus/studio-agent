package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// Efforts are the effort levels a driver may set, besides EffortDefault.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// EffortDefault is the choice that sends what the tier configures.
const EffortDefault = "default"

// Effort is the effort a driver set for this session, or EffortDefault.
func (s *Session) Effort() string {
	s.tierMu.Lock()
	defer s.tierMu.Unlock()
	if s.Meta.Effort == "" {
		return EffortDefault
	}
	return s.Meta.Effort
}

// Tier is the tier that runs the session. For an "auto" session that has not
// picked yet it is "auto".
func (s *Session) Tier() string {
	s.tierMu.Lock()
	defer s.tierMu.Unlock()
	return s.Meta.Tier
}

// noteEffort writes Meta.Effort. The goroutine that owns the session calls it.
func (s *Session) noteEffort(effort string) {
	s.tierMu.Lock()
	defer s.tierMu.Unlock()
	s.Meta.Effort = effort
}

// newClient builds the client for a tier with the session's effort, if a
// driver set one, in place of the tier's.
func (s *Session) newClient(tier string) (llm.Client, error) {
	m, ok := s.cfg.Tiers[tier]
	if !ok {
		return s.cfg.Client(tier)
	}
	if s.Meta.Effort != "" {
		m.Effort = s.Meta.Effort
	}
	m.Tier, m.ConfigPath = tier, config.Path()
	return llm.New(m)
}

// SetEffort sets the session's effort ("default" for the tier's own). It
// applies to every tier the session later moves to.
func (s *Session) SetEffort(effort string) error {
	if effort != EffortDefault && !slices.Contains(Efforts, effort) {
		return fmt.Errorf("no effort %q (have %s, %s)", effort, EffortDefault, strings.Join(Efforts, ", "))
	}
	from := s.Effort()
	if effort == from {
		return nil
	}
	prev := s.Meta.Effort
	if effort == EffortDefault {
		s.noteEffort("")
	} else {
		s.noteEffort(effort)
	}
	if s.client != nil {
		c, err := s.newClient(s.Meta.Tier)
		if err != nil {
			s.noteEffort(prev)
			return err
		}
		s.client = c
	}
	s.event("effort", map[string]any{"from": from, "to": effort})
	return s.save()
}

// ReasonDriver is the reason of a tier move a driver asked for.
const ReasonDriver = "driver"

// SetTier moves the session to a tier at a driver's request. The conversation
// is kept; its reasoning blocks are dropped when the new model's API cannot
// take them (see keepsReasoning).
//
// Unless trim is false, the outgoing model first compacts the conversation
// (as Compact does, with a note written for a hand-over) when the context is
// over TrimOver tokens and there are turns before the kept ones. The result
// says what happened; a failed trim (Err) does not stop the move.
func (s *Session) SetTier(ctx context.Context, tier string, trim bool) (CompactResult, error) {
	var res CompactResult
	err := s.setTierTrim(ctx, tier, trim, &res)
	return res, err
}

// TrimOver is the context size in tokens above which a model change trims.
const TrimOver = 20000

// handoverNote is added to the summarizing instruction of a trim.
const handoverNote = "Another model takes over this conversation next. Write what it needs to continue without asking again: the task, decisions and their reasons, what was done and verified, what is still open, and exact file paths, commands and names."

func (s *Session) setTierTrim(ctx context.Context, tier string, trim bool, res *CompactResult) error {
	if _, ok := s.cfg.Tiers[tier]; !ok {
		return fmt.Errorf("no tier %q (have %s)", tier, strings.Join(s.cfg.TierNames(), ", "))
	}
	// What the driver picked stays: the session does not escalate by itself.
	if tier == s.Meta.Tier {
		if s.Meta.TierPinned {
			return nil
		}
		s.Meta.TierPinned = true
		return s.save()
	}
	if s.Meta.Setup == nil {
		s.Meta.Setup = s.rebuiltSetup()
	}
	if cur, ok := s.cfg.Tiers[s.Meta.Tier]; ok && wireFormat(cur.API) != wireFormat(s.cfg.Tiers[tier].API) {
		return fmt.Errorf("the %s tier speaks another API than the %s tier, so the conversation cannot move to it", tier, s.Meta.Tier)
	}
	// Fail before the trim, which costs money and cannot be undone, when
	// the new tier's client cannot be built.
	if _, err := s.newClient(tier); err != nil {
		return err
	}
	from, system := s.Meta.Tier, s.Meta.System
	switch {
	case s.client == nil:
	case !trim:
		res.Skipped = "turned off"
	case s.Meta.Context <= TrimOver:
		res.Skipped = fmt.Sprintf("the context is under %d tokens", TrimOver)
	default:
		*res = s.trimForHandover(ctx)
		// A cancelled request does not move the session.
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if err := s.setTier(tier, *s.Meta.Setup); err != nil {
		return err
	}
	s.Meta.TierPinned = true
	if s.client != nil && !s.keepsReasoning(system) {
		s.messages = s.client.StripThinking(s.messages, 0)
	}
	s.event("tier", map[string]any{"tier": tier, "from": from, "reason": ReasonDriver})
	return s.save()
}

// trimForHandover compacts the conversation with a note written for the
// model that takes over.
func (s *Session) trimForHandover(ctx context.Context) CompactResult {
	s.handover = true
	defer func() { s.handover = false }()
	res, _ := s.compact(ctx, Events{}, "", true, "model_change")
	return res
}

// rebuiltSetup stands in for the setup of a session written before it was
// kept: the instruction files are read again from the session's directory and
// the skills are the ones it stored. What the session was started with
// (Options.Instructions, NoHelpers) was not kept and is lost; a session that
// had either moves to the new model without it.
func (s *Session) rebuiltSetup() *Setup {
	setup := &Setup{}
	setup.Project, _ = instructionFiles(s.Meta.Cwd)
	if sp := skillsPrompt(s.Meta.Skills, len(s.Meta.Skills)); sp != "" {
		if setup.Project != "" {
			setup.Project += "\n\n"
		}
		setup.Project += sp
	}
	return setup
}
