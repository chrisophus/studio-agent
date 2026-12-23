package stats

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/chrisophus/studio-agent/internal/agent"
)

// Confirm sums up the confirm gate's events: what was put to the person and
// how they answered, and what the decision model scored. Nil on a row whose
// event log has none.
type Confirm struct {
	// Prompts counts flagged commands, which were put to the person or
	// answered some other way (see Answers).
	Prompts int `json:"prompts"`
	// By counts the flagged commands by what flagged them: "list", "model" or
	// "model_error".
	By map[string]int `json:"by"`
	// Answers counts them by answer: "allow_once", "allow_session", "reject",
	// "not_asked" (the decision model judged from the conversation that the
	// person need not be asked; "asked" in older sessions: their own message
	// asked for it), "unattended",
	// "no_prompt" (refused, no one to ask), "no_answer" (the client could not
	// be asked) and "cancelled" (the prompt ended mid-question). An event without an answer counts
	// as "none".
	Answers map[string]int `json:"answers"`
	// RejectRate is the share of rejects among the commands a person
	// answered at a prompt (allow_once, allow_session, reject).
	RejectRate float64 `json:"reject_rate"`
	// Rules counts the commands the built-in list flagged by rule name (the
	// event's rule; an older event without one counts by its reason).
	Rules map[string]int `json:"list_rules,omitempty"`
	// Scored counts the commands the decision model scored, flagged or not.
	Scored int `json:"scored"`
	// Bands are the scores in bands around the limit.
	Bands []ConfirmBand `json:"bands"`
}

// ConfirmBand is the decision model's scores within a band of distance from the
// limit. Passed counts the commands that were not flagged; Answers counts the
// flagged ones by answer.
type ConfirmBand struct {
	Band    string         `json:"band"`
	Count   int            `json:"count"`
	Passed  int            `json:"passed"`
	Answers map[string]int `json:"answers,omitempty"`
}

// bandEdges are the lower edges of the bands, as p minus the limit that
// scored it: the limit is a setting, and sessions may differ in it.
var bandEdges = []float64{-1, -0.4, -0.2, -0.1, 0, 0.1}

var bandNames = []string{"below -0.40", "-0.40 to -0.20", "-0.20 to -0.10", "-0.10 to limit", "limit to +0.10", "+0.10 and above"}

func newConfirm() *Confirm {
	c := &Confirm{By: map[string]int{}, Answers: map[string]int{}, Bands: make([]ConfirmBand, len(bandNames))}
	for i, n := range bandNames {
		c.Bands[i].Band = n
	}
	return c
}

// bandOf is the index of the band that p, scored against limit, falls in.
func bandOf(p, limit float64) int {
	d := p - limit
	i := len(bandEdges) - 1
	for i > 0 && d < bandEdges[i]-1e-9 {
		i--
	}
	return i
}

// add counts one confirm event. An event that names no "by" is the session's
// start note, not a command.
func (c *Confirm) add(e agent.Event) {
	if e.By == "" {
		return
	}
	answer := e.Answer
	if answer == "" {
		answer = "none"
	}
	if e.Flagged {
		c.Prompts++
		c.By[e.By]++
		c.Answers[answer]++
		if key := listKey(e); e.By == "list" && key != "" {
			if c.Rules == nil {
				c.Rules = map[string]int{}
			}
			c.Rules[key]++
		}
	}
	if e.By == "model" && e.Threshold > 0 {
		c.Scored++
		b := &c.Bands[bandOf(e.P, e.Threshold)]
		b.Count++
		if !e.Flagged {
			b.Passed++
		} else {
			if b.Answers == nil {
				b.Answers = map[string]int{}
			}
			b.Answers[answer]++
		}
	}
}

func (c *Confirm) finish() {
	if n := c.decided(); n > 0 {
		c.RejectRate = float64(c.Answers["reject"]) / float64(n)
	}
}

// decided counts the commands a person answered at a prompt: the rest ran
// because they asked for it, or were refused with no one to ask.
func (c *Confirm) decided() int {
	return c.Answers["allow_once"] + c.Answers["allow_session"] + c.Answers["reject"]
}

// merge adds o to c.
func (c *Confirm) merge(o *Confirm) {
	c.Prompts += o.Prompts
	c.Scored += o.Scored
	for k, v := range o.By {
		c.By[k] += v
	}
	for k, v := range o.Answers {
		c.Answers[k] += v
	}
	for k, v := range o.Rules {
		if c.Rules == nil {
			c.Rules = map[string]int{}
		}
		c.Rules[k] += v
	}
	for i, b := range o.Bands {
		c.Bands[i].Count += b.Count
		c.Bands[i].Passed += b.Passed
		for k, v := range b.Answers {
			if c.Bands[i].Answers == nil {
				c.Bands[i].Answers = map[string]int{}
			}
			c.Bands[i].Answers[k] += v
		}
	}
	c.finish()
}

// maxRules is how many list rules the text report shows.
const maxRules = 15

var answerOrder = []string{"allow_once", "allow_session", "reject", "not_asked", "asked", "unattended", "no_prompt", "no_answer", "cancelled", "none"}

// countsText prints m in the given key order, then any other keys sorted.
func countsText(m map[string]int, order []string) string {
	var parts []string
	seen := map[string]bool{}
	for _, k := range order {
		seen[k] = true
		if m[k] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] && m[k] > 0 {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

// writeConfirm prints the confirm section; nothing when no session has confirm
// events.
func writeConfirm(w io.Writer, c *Confirm) error {
	if c == nil || (c.Prompts == 0 && c.Scored == 0) {
		return nil
	}
	fmt.Fprintf(w, "\nConfirm gate: %d flagged, reject rate %.0f%% (%d of %d put to a person)\n", c.Prompts, 100*c.RejectRate, c.Answers["reject"], c.decided())
	fmt.Fprintf(w, "  by: %s\n", countsText(c.By, []string{"list", "model", "model_error"}))
	fmt.Fprintf(w, "  answers: %s\n", countsText(c.Answers, answerOrder))
	if len(c.Rules) > 0 {
		rules := make([]string, 0, len(c.Rules))
		for r := range c.Rules {
			rules = append(rules, r)
		}
		sort.Slice(rules, func(i, j int) bool {
			if c.Rules[rules[i]] != c.Rules[rules[j]] {
				return c.Rules[rules[i]] > c.Rules[rules[j]]
			}
			return rules[i] < rules[j]
		})
		fmt.Fprintln(w, "  list flags by rule:")
		for i, r := range rules {
			if i == maxRules {
				fmt.Fprintf(w, "    ... and %d more rules\n", len(rules)-i)
				break
			}
			fmt.Fprintf(w, "    %4d  %s\n", c.Rules[r], r)
		}
	}
	if c.Scored > 0 {
		fmt.Fprintf(w, "  decision model scores (%d commands), p minus the limit:\n", c.Scored)
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "    BAND\tCOMMANDS\tPASSED\tFLAGGED, BY ANSWER")
		for _, b := range c.Bands {
			fmt.Fprintf(tw, "    %s\t%d\t%d\t%s\n", b.Band, b.Count, b.Passed, countsText(b.Answers, answerOrder))
		}
		return tw.Flush()
	}
	return nil
}

// listKey is what a list flag is counted under: its fixed rule name, or its
// reason for an event from before rules were recorded.
func listKey(e agent.Event) string {
	if e.Rule != "" {
		return e.Rule
	}
	return e.Reason
}
