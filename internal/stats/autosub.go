package stats

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// ReplayOptions sets the what-if of Replay: every prompt with at least
// MinCalls model calls keeps its first call in the main loop and hands the
// rest to a sub-agent on SubModel.
type ReplayOptions struct {
	MinCalls int
	// SubModel is the model id the sub-agent runs on; its price is the list
	// price (llm.Model.PriceOf).
	SubModel string
	// Extra is how many times the sub needs the calls the main loop made.
	Extra float64
	// SubStart is the tokens of context a sub starts with, and ResultTokens
	// the size of the result it hands back.
	SubStart     int64
	ResultTokens int64
}

// DefaultReplay is the replay of the ticket that proposed the hand-off: 4+
// calls, Haiku 5.5, the same number of calls, a 5k-token start and a 1.5k
// result.
var DefaultReplay = ReplayOptions{MinCalls: 4, SubModel: "claude-haiku-5-5", Extra: 1, SubStart: 5000, ResultTokens: 1500}

// Replay is what `studio-agent stats -autosub` reports: the cost of the
// recorded sessions' main loops with and without the hand-off, and how the
// sub-agents that really ran fared.
type Replay struct {
	Options ReplayOptions `json:"options"`
	// Sessions is how many top-level sessions were read, Prompts and Calls
	// their prompts and model calls, HandedOff the prompts the what-if moved.
	Sessions  int `json:"sessions"`
	Prompts   int `json:"prompts"`
	Calls     int `json:"calls"`
	HandedOff int `json:"handed_off"`
	// Baseline is the main loop's recorded cost; With is the cost after the
	// what-if (main loop, subs, and the cheaper later calls); Change is
	// With/Baseline-1. Models without a known price leave a session out.
	Baseline float64 `json:"baseline"`
	With     float64 `json:"with"`
	Change   float64 `json:"change"`
	// Skipped counts sessions left out for a model with no price.
	Skipped int `json:"skipped,omitempty"`
	// Real are the sub-agents that actually ran in those sessions.
	Real RealSubs `json:"real_subs"`
}

// RealSubs sums up the recorded sub-agents (sub_start and sub_end events).
// A sub that did not end with stop "end" counts as failed: it errored, ran
// out, or was cancelled, and the main agent had to do or redo the work. A
// sub that ended fine but whose work the main agent repeated is not seen:
// the log does not say.
type RealSubs struct {
	Subs      int     `json:"subs"`
	Suggested int     `json:"suggested"`
	Failed    int     `json:"failed"`
	RedoRate  float64 `json:"redo_rate"`
	Cost      float64 `json:"cost"`
	Saved     float64 `json:"saved"`
	// ByTier is the number of subs by the tier they ran on.
	ByTier map[string]int `json:"by_tier,omitempty"`
}

type replayCall struct {
	usage llm.Usage
	cost  float64
	model string
}

// ReplayAutoSub reads the sessions under paths and replays their prompts
// with the hand-off. The model is the one of the ticket: the sub starts with
// SubStart tokens of context and grows by what the main loop added; it hands
// back ResultTokens, which the main loop reads in one more call; the loop's
// output no longer enters the main context, so later calls until the next
// drop in context (a compaction or a trim) read that much less.
func ReplayAutoSub(paths []string, o ReplayOptions) (Replay, error) {
	if o.MinCalls < 2 {
		o.MinCalls = 2
	}
	if o.Extra <= 0 {
		o.Extra = 1
	}
	rep := Replay{Options: o, Real: RealSubs{ByTier: map[string]int{}}}
	subPrice := llm.Model{Model: o.SubModel}
	if !subPrice.PriceKnown() {
		return rep, fmt.Errorf("no price known for %q", o.SubModel)
	}
	dirs, err := SessionDirs(paths)
	if err != nil {
		return rep, err
	}
	for _, dir := range dirs {
		var m agent.Meta
		if data, err := os.ReadFile(filepath.Join(dir, "meta.json")); err != nil || json.Unmarshal(data, &m) != nil || m.Parent != "" {
			continue
		}
		events, err := agent.ReadEvents(dir)
		if err != nil {
			continue
		}
		rep.Sessions++
		rep.real(events)
		prompts := splitPrompts(events)
		var calls []replayCall
		var bounds [][2]int // each prompt's calls as a range of calls
		for _, p := range prompts {
			bounds = append(bounds, [2]int{len(calls), len(calls) + len(p)})
			calls = append(calls, p...)
		}
		rep.Prompts += len(prompts)
		rep.Calls += len(calls)
		base, with, ok := replaySession(calls, bounds, o, subPrice.PriceOf(), &rep.HandedOff)
		if !ok {
			rep.Skipped++
			continue
		}
		rep.Baseline += base
		rep.With += with
	}
	if rep.Baseline > 0 {
		rep.Change = rep.With/rep.Baseline - 1
	}
	if rep.Real.Subs > 0 {
		rep.Real.RedoRate = float64(rep.Real.Failed) / float64(rep.Real.Subs)
	}
	return rep, nil
}

func (r *Replay) real(events []agent.Event) {
	tiers := map[string]string{}
	for _, e := range events {
		switch e.Type {
		case "sub_start":
			tiers[e.Session] = e.Tier
		case "sub_end":
			r.Real.Subs++
			r.Real.ByTier[tiers[e.Session]]++
			if e.Suggested {
				r.Real.Suggested++
			}
			if e.Stop != llm.StopEnd {
				r.Real.Failed++
			}
			r.Real.Cost += e.Cost
			r.Real.Saved += e.Saved
		}
	}
}

// splitPrompts groups the answered model calls of a session by prompt.
func splitPrompts(events []agent.Event) [][]replayCall {
	var out [][]replayCall
	var cur []replayCall
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
		}
		cur = nil
	}
	for _, e := range events {
		switch {
		case e.Type == "prompt" && e.Phase == "start":
			flush()
		case e.Type == "model" && e.Error == "":
			cur = append(cur, replayCall{usage: e.Usage, cost: e.Cost, model: e.Model})
		}
	}
	flush()
	return out
}

func ctxOf(u llm.Usage) int64 { return u.In + u.CacheRead + u.CacheWrite }

// replaySession returns the recorded cost of the calls and their cost with
// the hand-off. ok is false when a model has no known price.
func replaySession(calls []replayCall, bounds [][2]int, o ReplayOptions, subPrice llm.Price, handed *int) (base, with float64, ok bool) {
	price := func(c replayCall) (llm.Price, bool) {
		m := llm.Model{Model: c.model}
		return m.PriceOf(), m.PriceKnown()
	}
	cost := make([]float64, len(calls))
	for i, c := range calls {
		p, known := price(c)
		if !known {
			return 0, 0, false
		}
		cost[i] = c.usage.Cost(p)
		base += cost[i]
	}
	with = base
	for _, b := range bounds {
		lo, hi := b[0], b[1]
		if hi-lo < o.MinCalls {
			continue
		}
		*handed++
		mp, _ := price(calls[lo])
		// The main loop keeps its first call, then makes one call to read the
		// result: the first call's context plus the result, read from cache
		// but for the result itself, and a short reply like the last call's.
		first, last := calls[lo], calls[hi-1]
		read := llm.Usage{CacheRead: ctxOf(first.usage), CacheWrite: o.ResultTokens, Out: last.usage.Out}
		mainNow := cost[lo] + read.Cost(mp)
		// The sub: its first call writes its start context; each later call
		// reads the call before and writes what the main loop added; its
		// outputs are the main loop's.
		var sub float64
		prev := o.SubStart
		sub += llm.Usage{CacheWrite: prev, Out: calls[lo+1].usage.Out}.Cost(subPrice)
		for i := lo + 2; i < hi; i++ {
			add := max(ctxOf(calls[i].usage)-ctxOf(calls[i-1].usage), 0)
			sub += llm.Usage{CacheRead: prev, CacheWrite: add, Out: calls[i].usage.Out}.Cost(subPrice)
			prev += add
		}
		sub *= o.Extra
		var was float64
		for i := lo; i < hi; i++ {
			was += cost[i]
		}
		with += mainNow + sub - was
		// Later calls read less: what the loop added no longer sits in the
		// main context, until the context next drops.
		removed := max(ctxOf(calls[hi-1].usage)-ctxOf(calls[lo].usage)-o.ResultTokens, 0)
		// Calls inside a later handed-off prompt are already replaced above, so
		// the subtraction stops at the next such prompt.
		for j := hi; j < len(calls); j++ {
			if ctxOf(calls[j].usage) < ctxOf(calls[j-1].usage) || inHandedOff(bounds, j, o.MinCalls) {
				break
			}
			p, _ := price(calls[j])
			with -= float64(min(removed, calls[j].usage.CacheRead)) * p.CacheRead / 1e6
		}
	}
	return base, with, true
}

// inHandedOff reports whether call j lies in a prompt that is handed off.
func inHandedOff(bounds [][2]int, j, minCalls int) bool {
	for _, b := range bounds {
		if b[1]-b[0] >= minCalls && j >= b[0] && j < b[1] {
			return true
		}
	}
	return false
}

// WriteReplay prints a replay as text.
func WriteReplay(w io.Writer, r Replay) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	o := r.Options
	fmt.Fprintf(tw, "replay\t%d+ calls to a %s sub, %.2gx the calls\n", o.MinCalls, o.SubModel, o.Extra)
	fmt.Fprintf(tw, "sessions\t%d (%d prompts, %d model calls; %d left out for an unpriced model)\n", r.Sessions, r.Prompts, r.Calls, r.Skipped)
	fmt.Fprintf(tw, "handed off\t%d prompts\n", r.HandedOff)
	fmt.Fprintf(tw, "main loop cost\t$%.2f without, $%.2f with (%+.0f%%)\n", r.Baseline, r.With, r.Change*100)
	s := r.Real
	fmt.Fprintf(tw, "real subs\t%d (%d after a suggestion), cost $%.2f, saved about $%.2f\n", s.Subs, s.Suggested, s.Cost, s.Saved)
	fmt.Fprintf(tw, "redo rate\t%.0f%% (%d of %d subs did not end cleanly)\n", s.RedoRate*100, s.Failed, s.Subs)
	return tw.Flush()
}
