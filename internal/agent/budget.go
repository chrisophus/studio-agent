package agent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// MinOutputTokens is the least output a model call is worth making for: when
// the spend limit leaves room for fewer, the call is not made.
const MinOutputTokens = 4096

// budget is what a prompt knows about its spend limit. The zero value means no
// limit.
type budget struct {
	// limit is the most the prompt may spend, in dollars; base is what the
	// session had spent when the prompt began.
	limit, base float64
	// noted is set once the note about the money left has been shown.
	noted bool
}

func (b *budget) known() bool { return b.limit > 0 }

func (b *budget) left(cost float64) float64 { return max(b.limit-(cost-b.base), 0) }

// field is the footer's addition: " | $X.XX left", or "" without a limit.
func (b *budget) field(cost float64) string {
	if !b.known() {
		return ""
	}
	return fmt.Sprintf(" | $%.2f left", b.left(cost))
}

// note returns the line to show once when 20% or less of the limit is left,
// and "" at every other call.
func (b *budget) note(cost float64) string {
	if !b.known() || b.noted || b.left(cost) > b.limit/5 {
		return ""
	}
	b.noted = true
	return fmt.Sprintf("[harness] about $%.2f of this prompt's $%.2f spend limit is left: leave the work in a state the next prompt can continue from, and say where you are. When the limit is reached the prompt ends.\n", b.left(cost), b.limit)
}

// callPlan is how the next model call fits the limit: its output cap in
// tokens (0 for the tier's own), or stop when not even MinOutputTokens fit.
type callPlan struct {
	cap  int
	stop bool
}

// plan works out the worst case of a call with context tokens of input: all of
// it at the dearer of the input and cache write prices, plus the whole output
// limit. When the spend so far plus that passes the limit, the output is cut
// to what the rest pays for.
func (b *budget) plan(m llm.Model, context int64, cost float64) callPlan {
	if !b.known() {
		return callPlan{}
	}
	p := m.PriceOf().For(llm.Usage{In: context})
	in := float64(context) * max(p.In, p.CacheWrite) / 1e6
	remain := b.left(cost)
	out := m.OutputLimit()
	if in+float64(out)*p.Out/1e6 <= remain {
		return callPlan{}
	}
	var fit int
	if p.Out > 0 {
		fit = int(max(remain-in, 0) * 1e6 / p.Out)
	}
	if fit < MinOutputTokens {
		return callPlan{stop: true}
	}
	return callPlan{cap: fit}
}

// limitReply is what the harness answers when the limit is reached.
func (b *budget) limitReply(cost float64, unknown bool) string {
	spent := fmt.Sprintf("$%.2f", cost-b.base)
	if unknown {
		spent += " (some models have no price, so the real figure is higher)"
	}
	return fmt.Sprintf("[harness] The spend limit of $%.2f for this prompt was reached: %s spent. The work is unfinished; send another prompt to continue it.", b.limit, spent)
}

// CostUnknown says that something the session spent could not be priced: a
// model with no price in the config or in the list of known ones.
func (s *Session) CostUnknown() bool { return s.Meta.CostUnknown || LedgerCostUnknown(s.Dir) }

// LedgerCostUnknown says whether the ledger of the session in dir holds a call
// to a model with no price.
func LedgerCostUnknown(dir string) bool {
	f, err := os.Open(filepath.Join(dir, "ledger.jsonl"))
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l struct {
			Unknown bool `json:"cost_unknown"`
		}
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.Unknown {
			return true
		}
	}
	return false
}

// pricedExtra adds cost_unknown to a ledger entry's extra fields when m has no price.
func pricedExtra(m llm.Model, extra map[string]any) map[string]any {
	if m.PriceKnown() {
		return extra
	}
	out := map[string]any{"cost_unknown": true}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// checkPriced refuses a limit for a tier whose price is not known: its spend
// would count as $0 and the limit would bind nothing.
func (s *Session) checkPriced() error {
	m := s.client.Model()
	if m.PriceKnown() {
		return nil
	}
	return fmt.Errorf("a spend limit is set but the %s tier (model %s) has no price, so its spend cannot be counted: set tiers.%s.price (in, out, cache_read, cache_write; dollars per million tokens) in %s",
		s.Meta.Tier, m.Model, s.Meta.Tier, config.Path())
}

// CostText is the session's spend for a status line: "$1.23", or "$?" when
// part of it could not be priced.
func (s *Session) CostText() string {
	if s.CostUnknown() {
		return "$?"
	}
	return fmt.Sprintf("$%.2f", s.Cost())
}

// subLimit is the limit for a sub-agent started now: what is left of this
// prompt's, or 0 when the prompt has none. It is never 0 for a prompt with a
// limit, so a sub started with nothing left stops at once.
func (s *Session) subLimit() float64 {
	s.budMu.Lock()
	b := s.bud
	s.budMu.Unlock()
	if !b.known() {
		return 0
	}
	return max(b.left(s.Cost()), 1e-9)
}
