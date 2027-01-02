package agent

import (
	"context"
	"encoding/json"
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
var handoverNote = promptText("handover")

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
		return s.handoffTier(ctx, tier, trim, res)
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

// handoffNote is added to the summarizing instruction of a handoff to a tier
// on another API.
var handoffNote = promptText("handoff")

// handoffTier moves the session to a tier that speaks another API than the
// current one. The transcript is in the wire format of the tier that wrote it
// and cannot be sent to the other API, so the outgoing model writes a
// provider-neutral note (goal, decisions, files, verified results, next
// steps) and the new tier's conversation starts from it, under the system
// prompt built again for that tier. The session keeps its directory and
// working directory; the conversation it leaves is copied to
// edits/<turn>-handoff<n>.json first, and the note names it.
//
// Nothing changes unless all of it succeeds: a tier that cannot be set up, a
// note that cannot be written, a cancelled request or a copy or save that
// fails leave the tier, the conversation and the system prompt as they were.
// keep (trim false) asks for the conversation as it is, which another API
// cannot take, so it is refused before anything is asked of a model.
func (s *Session) handoffTier(ctx context.Context, tier string, trim bool, res *CompactResult) error {
	from := s.Meta.Tier
	carry := s.client != nil && len(s.messages) > 0
	if carry && !trim {
		return fmt.Errorf("the %s tier speaks another API than the %s tier, so the conversation cannot be kept as it is: it can only move as a handoff note. Move without keep to hand it off (the conversation stays in the session's edits folder); nothing was changed", tier, from)
	}
	if _, err := s.newClient(tier); err != nil {
		return err
	}
	if carry {
		// Snapshots from before this tier was left carry no format mark;
		// they are in the format of the tier that is being left.
		s.markSnapshots(s.wireNow())
	}
	var note, by, fromModel string
	var cost float64
	if carry {
		fromModel = s.client.Model().Model
		var err error
		if note, by, cost, err = s.handoffSummary(ctx); err != nil {
			res.Cost = cost
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("no handoff note could be written for the %s tier, so the session stays on the %s tier with its conversation: %w", tier, from, err)
		}
		res.Cost = cost
	}
	before := struct {
		client       llm.Client
		tier, system string
		pinned       bool
		context      int64
		messages     []json.RawMessage
		handoffs     int
		warmPrint    string
	}{s.client, s.Meta.Tier, s.Meta.System, s.Meta.TierPinned, s.Meta.Context, s.messages, s.Meta.Handoffs, s.warmPrint}
	undo := func() {
		s.client = before.client
		s.tierMu.Lock()
		s.Meta.Tier = before.tier
		s.tierMu.Unlock()
		s.Meta.System, s.Meta.TierPinned, s.Meta.Context = before.system, before.pinned, before.context
		s.messages, s.Meta.Handoffs, s.warmPrint = before.messages, before.handoffs, before.warmPrint
		s.publishContext()
	}
	if err := s.setTier(tier, *s.Meta.Setup); err != nil {
		undo()
		return err
	}
	s.Meta.TierPinned = true
	ev := map[string]any{"tier": tier, "from": from, "reason": ReasonDriver}
	if carry {
		s.Meta.Handoffs++
		saved := s.saveConversationAs(before.messages, fmt.Sprintf("-handoff%d", s.Meta.Handoffs), wireFormat(s.cfg.Tiers[from].API))
		if saved == "" {
			undo()
			return fmt.Errorf("the conversation could not be copied to the session's edits folder, so the session stays on the %s tier with it", from)
		}
		toModel := s.client.Model().Model
		text := fmt.Sprintf("[harness] This session just moved from the %s tier (%s) to the %s tier (%s), which speaks another API. None of the earlier turns came with it (no reasoning, tool calls or results): you are the %s model, and the notes the earlier model wrote for you stand in for them:\n\n%s%s",
			from, fromModel, tier, toModel, tier, strings.TrimPrefix(note, compactedNote), savedNote(saved))
		s.messages = []json.RawMessage{s.client.UserMessage(text, nil)}
		s.warmPrint = ""
		s.Meta.Context = int64(totalBytes(s.messages) / 4)
		res.Before, res.After, res.By = before.context, s.Meta.Context, by
		res.Handoff = fmt.Sprintf("the conversation moved to the %s tier as a handoff note (%d bytes, written by the %s model: goal, decisions, files, verified results, next steps); reasoning, tool calls and results were not carried over. The conversation before it is in %s", tier, len(note), by, saved)
		ev["handoff"], ev["saved"], ev["cost"] = true, saved, cost
	} else {
		res.Skipped = "nothing to hand off"
	}
	if err := s.save(); err != nil {
		undo()
		_ = s.save()
		return err
	}
	s.event("tier", ev)
	return nil
}

// handoffSummary writes the note for handoffTier on the whole conversation,
// with the loop's own model, or the cheap tier when that fails. It does not
// ask for the notes in the conversation's own request (see warmNote): the
// conversation is not all of it that note would be asked about.
func (s *Session) handoffSummary(ctx context.Context) (note, by string, cost float64, err error) {
	system := summarySystem + "\n\n" + handoverNote + "\n\n" + handoffNote
	text := summaryInput(s.client.History(s.messages))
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
