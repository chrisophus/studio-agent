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

// suggestMaxTokens caps a suggestion's output, thinking included.
const suggestMaxTokens = 2048

// SuggestCall is a prepared suggestion: a copy of what the request needs, so
// it can run while the session goes on.
type SuggestCall struct {
	dir    string
	client llm.Client
	system string
	msgs   []json.RawMessage
	prefix int
}

// PrepareSuggest readies the request for the user's likely next message, or
// says why there is none: suggestions off, not an Anthropic model, the prompt
// cache possibly cold (the request would pay for the whole context), fewer
// than two replies, or the last prompt did not end with the model's reply.
// The caller must keep the session idle while it runs; the request itself
// (SuggestCall.Run) need not.
func (s *Session) PrepareSuggest() (*SuggestCall, string) {
	call, why := s.prepareSuggest()
	if why != "" && why != "off" {
		s.event("suggest", map[string]any{"skipped": why})
	}
	return call, why
}

func (s *Session) prepareSuggest() (*SuggestCall, string) {
	switch {
	case !s.cfg.Suggests():
		return nil, "off"
	case s.client == nil || !anthropicAPI(s.client.Model().API):
		return nil, "no prompt cache"
	case !s.lastPromptOK:
		return nil, "last prompt did not end with a reply"
	case s.Meta.LastCallAt.IsZero() || time.Since(s.Meta.LastCallAt) > s.cacheTTL()-idleMargin:
		return nil, "cache cold"
	}
	replies, prefix := 0, 0
	for i := len(s.messages) - 1; i >= 0; i-- {
		var m struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(s.messages[i], &m) == nil && m.Role == "assistant" {
			if replies == 0 {
				if i != len(s.messages)-1 {
					return nil, "conversation does not end with a reply"
				}
				prefix = i
			}
			replies++
		}
	}
	if replies < 2 {
		return nil, "too early"
	}
	// The cache holds exactly the messages the last call sent.
	if prefix == 0 || s.warmPrint != s.printOf(s.messages[:prefix]) {
		return nil, "cache cold"
	}
	msgs := append(append([]json.RawMessage(nil), s.messages...), s.client.UserMessage(suggestAsk, nil))
	return &SuggestCall{dir: s.Dir, client: s.client, system: s.Meta.System, msgs: msgs, prefix: prefix}, ""
}

// Run asks the session's model for the suggestion in the conversation's own
// request, reading the prompt cache and writing nothing to it. The cost goes
// to the session's ledger as "suggest". text is empty when the model had no
// good guess or its reply did not pass suggestionText.
func (c *SuggestCall) Run(ctx context.Context) (text string, cost float64, err error) {
	ctx = llm.CapMaxTokens(llm.CachePrefix(ctx, c.prefix), suggestMaxTokens)
	reply, err := c.client.Send(ctx, c.system, c.msgs, true, llm.Events{})
	m := c.client.Model()
	if err != nil {
		if ctx.Err() == nil {
			charge(c.dir, "suggest", m.Model, llm.Usage{}, 0, err, nil)
		}
		return "", 0, err
	}
	cost = reply.Usage.Cost(m.PriceOf())
	if reply.Stop == llm.StopEnd && len(reply.Calls) == 0 {
		text = suggestionText(reply.Text)
	}
	// The reply and what became of it, to see why a guess was not shown.
	charge(c.dir, "suggest", m.Model, reply.Usage, cost, nil, pricedExtra(m, map[string]any{
		"stop": reply.Stop, "calls": len(reply.Calls), "reply": CutBytes(reply.Text, 300), "shown": text}))
	return text, cost, nil
}

var (
	suggestTag       = regexp.MustCompile(`(?i)</?suggestion>`)
	suggestLabel     = regexp.MustCompile(`(?i)^suggestion:\s*`)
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
