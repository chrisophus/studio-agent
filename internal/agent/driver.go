package agent

import (
	"fmt"
	"slices"
	"strings"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// Efforts are the effort levels a driver may set, besides EffortDefault.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// EffortDefault is the choice that sends what the tier configures.
const EffortDefault = "default"

// Effort is the effort a driver set for this session, or EffortDefault.
func (s *Session) Effort() string {
	if s.Meta.Effort == "" {
		return EffortDefault
	}
	return s.Meta.Effort
}

// Tier is the tier that runs the session. For an "auto" session that has not
// picked yet it is "auto".
func (s *Session) Tier() string { return s.Meta.Tier }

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
	s.Meta.Effort = effort
	if effort == EffortDefault {
		s.Meta.Effort = ""
	}
	if s.client != nil {
		c, err := s.newClient(s.Meta.Tier)
		if err != nil {
			s.Meta.Effort = prev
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
// is kept; reasoning blocks are dropped, as they belong to the other model.
func (s *Session) SetTier(tier string) error {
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
		return fmt.Errorf("this session was saved without the setup its prompt is built from, so its model cannot change")
	}
	if cur, ok := s.cfg.Tiers[s.Meta.Tier]; ok && wireFormat(cur.API) != wireFormat(s.cfg.Tiers[tier].API) {
		return fmt.Errorf("the %s tier speaks another API than the %s tier, so the conversation cannot move to it", tier, s.Meta.Tier)
	}
	from := s.Meta.Tier
	if err := s.setTier(tier, *s.Meta.Setup); err != nil {
		return err
	}
	s.Meta.TierPinned = true
	if s.client != nil {
		s.messages = s.client.StripThinking(s.messages, 0)
	}
	s.event("tier", map[string]any{"tier": tier, "from": from, "reason": ReasonDriver})
	return s.save()
}
