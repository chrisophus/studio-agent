package agent

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// suggestAsk is the instruction of a suggestion, after Claude Code's prompt
// suggestions: the model guesses the user's next message, not its own advice.
const suggestAsk = `[harness] SUGGESTION MODE. Do not run any command and do not continue the work. Guess what the user will most likely type next to you, the agent, in this session.

Predict what THEY would type, not what you think they should do. The test: would they think "I was just about to type that"?

Good guesses follow from the conversation: after code was written, "run the tests"; after a fix, "try it out"; after you offered options, the option they would pick; after you asked to go on, "yes" or "go ahead"; after work is done and checked, "commit this" or "push it". After an error or a misunderstanding, say nothing: let them assess.

Never suggest praise or thanks, a question to them, something only you would say ("Let me…", "I'll…", "Here's…"), or a new idea they did not ask for. If the next step is not obvious, or could be unsafe, say nothing.

Format: 2 to 12 words, in the user's own style and language. Reply with ONLY the suggestion, no quotes or explanation, or with nothing at all.`

// recapAsk is the instruction of a recap, after Claude Code's session recap:
// what the person sees when they come back to the session.
const recapAsk = `[harness] RECAP MODE. Do not run any command and do not continue the work. The user stepped away and is coming back. Recap in under 40 words, 1-2 plain sentences, no markdown. Lead with the overall goal and current task, then the one next action. Skip root-cause narrative, fix internals, secondary to-dos, and tangents.`

// suggestMaxTokens caps a suggestion's or a recap's output, thinking included.
const suggestMaxTokens = 2048

// SuggestCall is a prepared suggestion: a copy of what the request needs, so
// it can run while the session goes on.
type SuggestCall struct {
	kind   string // "suggest" or "recap", the ledger's kind
	dir    string
	client llm.Client
	system string
	msgs   []json.RawMessage
	prefix int  // the cached messages; 0 with cold
	cold   bool // a recap asked for although the cache may be cold: sent with no cache marks
	filter func(string) string
}

// PrepareSuggest readies the request for the user's likely next message, or
// says why there is none: suggestions off, no prompt cache (non-Anthropic
// tiers must have seen cached tokens on the last call), the prompt cache
// possibly cold (the request would pay for the whole context), fewer than two
// replies, or the last prompt did not end with the model's reply.
// The caller must keep the session idle while it runs; the request itself
// (SuggestCall.Run) need not.
func (s *Session) PrepareSuggest() (*SuggestCall, string) {
	var call *SuggestCall
	why := "off"
	if s.cfg.Suggests() {
		call, why = s.prepareAside("suggest", suggestAsk, 2, true, false)
		if call != nil {
			call.filter = suggestionText
		}
	}
	if why != "" && why != "off" {
		s.event("suggest", map[string]any{"skipped": why})
	}
	return call, why
}

// PrepareRecap readies the request for a recap of the session (the goal, the
// current task and the next step, in a sentence or two), as PrepareSuggest
// does, from the first reply on and whatever the last prompt's end. With
// force (the person asked for it) a cold cache does not stop it: the request
// then reads the whole context at the full input price.
func (s *Session) PrepareRecap(force bool) (*SuggestCall, string) {
	var call *SuggestCall
	why := "off"
	if s.cfg.Recaps() || force {
		call, why = s.prepareAside("recap", recapAsk, 1, false, force)
		if call != nil {
			call.filter = recapText
		}
	}
	if why != "" && why != "off" {
		s.event("recap", map[string]any{"skipped": why, "force": force})
	}
	return call, why
}

// hasPromptCache reports whether the session's model has a prompt cache we can
// reuse: Anthropic tiers mark the cache explicitly, while OpenAI and Responses
// tiers cache prefixes automatically and count only once the last call
// actually read cached tokens.
func (s *Session) hasPromptCache() bool {
	return s.client != nil && (anthropicAPI(s.client.Model().API) || s.lastUsage.CacheRead > 0)
}

// prepareAside is a request in the conversation's own words with ask added:
// a suggestion or a recap. minReplies is how many replies there must be,
// needOK whether the last prompt must have ended with one, cold whether it
// may go out with the cache cold.
func (s *Session) prepareAside(kind, ask string, minReplies int, needOK, cold bool) (*SuggestCall, string) {
	if s.client == nil {
		return nil, "no model"
	}
	cached := s.hasPromptCache()
	warm := cached && !s.Meta.LastCallAt.IsZero() && time.Since(s.Meta.LastCallAt) <= s.cacheTTL()-idleMargin
	switch {
	case !cold && !cached:
		return nil, "no prompt cache"
	case needOK && !s.lastPromptOK:
		return nil, "last prompt did not end with a reply"
	}
	replies, prefix := 0, 0
	for i := len(s.messages) - 1; i >= 0; i-- {
		var m struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(s.messages[i], &m) == nil && m.Role == "assistant" {
			if replies == 0 {
				// A suggestion follows a reply. A recap may follow a turn that
				// failed or was cancelled after commands ran, which leaves the
				// conversation ending with their results: the ask is then a
				// second user message, which the API joins to the first.
				if i != len(s.messages)-1 && needOK {
					return nil, "conversation does not end with a reply"
				}
				prefix = i
			}
			replies++
		}
	}
	if replies < minReplies {
		return nil, "too early"
	}
	// The cache holds exactly the messages the last call sent.
	if prefix == 0 || s.warmPrint != s.printOf(s.messages[:prefix]) {
		warm = false
	}
	if !warm && !cold {
		return nil, "cache cold"
	}
	msgs := append(append([]json.RawMessage(nil), s.messages...), s.client.UserMessage(ask, nil))
	call := &SuggestCall{kind: kind, dir: s.Dir, client: s.client, system: s.Meta.System, msgs: msgs, prefix: prefix, cold: !warm}
	if call.cold {
		call.prefix = 0
	}
	return call, ""
}

// Run asks the session's model in the conversation's own request, reading the
// prompt cache and writing nothing to it (a cold recap marks nothing at all).
// The cost goes to the session's ledger as the call's kind. text is empty when
// the model had nothing good to say or its reply did not pass the filter.
func (c *SuggestCall) Run(ctx context.Context) (text string, cost float64, err error) {
	if c.cold {
		ctx = llm.NoCache(ctx)
	} else {
		ctx = llm.CachePrefix(ctx, c.prefix)
	}
	ctx = llm.CapMaxTokens(ctx, suggestMaxTokens)
	reply, err := c.client.Send(ctx, c.system, c.msgs, true, llm.Events{})
	m := c.client.Model()
	if err != nil {
		if ctx.Err() == nil {
			charge(c.dir, c.kind, m.Model, llm.Usage{}, 0, err, nil)
		}
		return "", 0, err
	}
	cost = reply.Usage.Cost(m.PriceOf())
	if reply.Stop == llm.StopEnd && len(reply.Calls) == 0 {
		text = c.filter(reply.Text)
	}
	// The reply and what became of it, to see why nothing was shown.
	charge(c.dir, c.kind, m.Model, reply.Usage, cost, nil, pricedExtra(m, map[string]any{
		"stop": reply.Stop, "calls": len(reply.Calls), "reply": CutBytes(reply.Text, 300), "shown": text, "cold": c.cold}))
	return text, cost, nil
}

// recapText is the model's reply as a recap: plain text, or "" when there is
// none or it is far longer than asked.
func recapText(reply string) string {
	t := strings.TrimSpace(suggestTag.ReplaceAllString(reply, ""))
	t = strings.TrimSpace(recapLabel.ReplaceAllString(t, ""))
	if t == "" || len(t) > 600 {
		return ""
	}
	return strings.Join(strings.Fields(t), " ")
}

var (
	suggestTag       = regexp.MustCompile(`(?i)</?(suggestion|recap)>`)
	suggestLabel     = regexp.MustCompile(`(?i)^suggestion:\s*`)
	recapLabel       = regexp.MustCompile(`(?i)^(recap|summary):\s*`)
	suggestSentences = regexp.MustCompile(`[.!?]\s+[A-Z]`)
	suggestPrefixed  = regexp.MustCompile(`^\w+:\s`)
	suggestPraise    = regexp.MustCompile(`(?i)^(thanks|thank you|looks good|sounds good|that works|that worked|that's all|nice|great|perfect|makes sense|awesome|excellent)\b`)
	suggestOwnVoice  = regexp.MustCompile(`(?i)^(let me|i'll|i've|i'm|i can|i would|i think|i notice|here's|here is|here are|that's|this is|this will|you can|you should|you could|sure,|of course|certainly)\b`)
)

// suggestOneWord are the single words a suggestion may be.
var suggestOneWord = map[string]bool{"yes": true, "yeah": true, "yep": true, "yea": true, "yup": true, "sure": true, "ok": true, "okay": true,
	"push": true, "commit": true, "deploy": true, "stop": true, "continue": true, "check": true, "exit": true, "quit": true, "no": true}

// suggestionText is the model's reply as a suggestion, or "" when it is not
// one: Claude Code's filters, which drop non-answers, labels, praise, the
// agent's own voice and anything longer than a short message.
func suggestionText(reply string) string {
	t := strings.TrimSpace(suggestLabel.ReplaceAllString(strings.TrimSpace(suggestTag.ReplaceAllString(reply, "")), ""))
	t = strings.Trim(t, "\"“”")
	lower := strings.ToLower(strings.TrimRight(t, "."))
	switch lower {
	case "", "done", "nothing", "none", "nothing found", "nothing to suggest", "no suggestion", "silence":
		return ""
	}
	words := strings.Fields(t)
	switch {
	case strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")"), strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]"):
		return ""
	case strings.Contains(lower, "api error"), strings.HasPrefix(lower, "error"):
		return ""
	case strings.ContainsAny(t, "\n*"), len(t) >= 100, len(words) > 12, suggestSentences.MatchString(t):
		return ""
	case len(words) < 2 && !strings.HasPrefix(t, "/") && !suggestOneWord[strings.Trim(lower, "!,")]:
		return ""
	case suggestPrefixed.MatchString(t) && !strings.HasPrefix(t, "/"):
		return ""
	case suggestPraise.MatchString(lower), suggestOwnVoice.MatchString(lower):
		return ""
	}
	return t
}

// warmPrefix says how many of the conversation's messages the prompt cache
// holds, or why it may not: no prompt cache, the cache possibly cold, or the
// conversation does not end with the model's reply (the cache holds exactly the
// messages the last call sent, which is all but that reply). A request that
// sends the conversation as it is, plus a message, reads them from the cache.
func (s *Session) warmPrefix() (int, string) {
	switch {
	case !s.hasPromptCache():
		return 0, "no prompt cache"
	case s.Meta.LastCallAt.IsZero() || time.Since(s.Meta.LastCallAt) > s.cacheTTL()-idleMargin:
		return 0, "cache cold"
	}
	last := len(s.messages) - 1
	var m struct {
		Role string `json:"role"`
	}
	if last < 1 || json.Unmarshal(s.messages[last], &m) != nil || m.Role != "assistant" {
		return 0, "conversation does not end with a reply"
	}
	if s.warmPrint != s.printOf(s.messages[:last]) {
		return 0, "cache cold"
	}
	return last, ""
}
