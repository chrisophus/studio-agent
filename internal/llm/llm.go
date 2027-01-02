// Package llm talks to model APIs in their own wire formats.
//
// The agent keeps its conversation as the provider's native message JSON,
// because the model is allowed to edit that file directly. So nothing here
// converts messages into a common shape: a Client builds and reads the few
// messages the loop itself has to write, and passes everything else through.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
)

// Model is one configured model: where it lives, how to pay for it.
type Model struct {
	// API is the wire format: "anthropic" (POST {base}/v1/messages),
	// "openai" (POST {base}/chat/completions) or "responses" (POST
	// {base}/responses, OpenAI's Responses format).
	API     string `json:"api"`
	BaseURL string `json:"base_url"`
	// BaseURLEnv names an environment variable holding the address. When
	// it is set and non-empty it wins over BaseURL, which is then the
	// fallback. The address is not a secret: commands keep the variable.
	BaseURLEnv string `json:"base_url_env,omitempty"`
	// KeyEnv names the environment variable holding the key. The key itself
	// is never stored in config.
	KeyEnv string `json:"key_env"`
	// Auth is "x-api-key" or "bearer". Empty picks the API's usual one.
	Auth      string `json:"auth,omitempty"`
	Model     string `json:"model"`
	Effort    string `json:"effort,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	// Thinking "off" leaves the thinking field out of Anthropic requests and
	// the reasoning fields out of Responses requests, and sends no reasoning
	// back on chat completions. Current Claude models
	// still think without the field: lower Effort to get less of it.
	Thinking string `json:"thinking,omitempty"`
	// Stream "off" asks the chat completions and Responses formats for the
	// reply whole, for a proxy that cannot stream. Anthropic replies always
	// stream.
	Stream string `json:"stream,omitempty"`
	// ThinkingDisplay is "off" to leave reasoning summaries out of the
	// replies; by default an Anthropic tier asks for them, so a client can
	// show what the model is thinking. A Responses tier asks for them only
	// when this is "on": some accounts are refused them. Chat completions
	// tiers do not take it.
	ThinkingDisplay string `json:"thinking_display,omitempty"`
	// CacheTTL is how long Anthropic keeps the prompt cache: "5m" (the
	// default) or "1h", for sessions whose commands run longer than five
	// minutes. Only Anthropic tiers take it.
	CacheTTL string `json:"cache_ttl,omitempty"`
	// Search is "openrouter" to let an "api": "openai" or "responses" tier on
	// OpenRouter search the web with its web_search server tool.
	Search string `json:"search,omitempty"`
	// ContextLimit is this tier's own context limit in tokens; it wins over
	// the config's context_limit. Zero means the config's.
	ContextLimit int               `json:"context_limit,omitempty"`
	Price        *Price            `json:"price,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
	// Extra is merged into every request body, for proxy-specific fields.
	Extra map[string]json.RawMessage `json:"extra,omitempty"`

	// Tier and ConfigPath are set by whoever builds the client, only to
	// word the error for a tier that sent no key.
	Tier       string `json:"-"`
	ConfigPath string `json:"-"`
}

// Price is dollars per million tokens.
type Price struct {
	In         float64 `json:"in"`
	Out        float64 `json:"out"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
	// CacheWrite1h is the cache write price with a one-hour cache. Zero
	// means twice In.
	CacheWrite1h float64 `json:"cache_write_1h,omitempty"`
	// Long, when set, holds the rates for a reply whose prompt is over
	// Long.Over tokens.
	Long *LongPrice `json:"long,omitempty"`
}

// LongPrice is the rates for a request whose prompt (input plus cache read
// plus cache write tokens) is over Over tokens. The whole request, output
// included, pays them.
type LongPrice struct {
	Over         int64   `json:"over"`
	In           float64 `json:"in"`
	Out          float64 `json:"out"`
	CacheRead    float64 `json:"cache_read"`
	CacheWrite   float64 `json:"cache_write"`
	CacheWrite1h float64 `json:"cache_write_1h,omitempty"`
}

// Usage counts tokens. In is input that was neither read from nor written to
// the cache.
type Usage struct {
	In         int64 `json:"in"`
	Out        int64 `json:"out"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

func (u *Usage) Add(o Usage) {
	u.In += o.In
	u.Out += o.Out
	u.CacheRead += o.CacheRead
	u.CacheWrite += o.CacheWrite
}

// Minus is what u counts beyond o.
func (u Usage) Minus(o Usage) Usage {
	return Usage{In: u.In - o.In, Out: u.Out - o.Out, CacheRead: u.CacheRead - o.CacheRead, CacheWrite: u.CacheWrite - o.CacheWrite}
}

// CacheReadShare is the share of input tokens read from the cache, 0 when
// there was no input.
func (u Usage) CacheReadShare() float64 {
	in := u.In + u.CacheRead + u.CacheWrite
	if in == 0 {
		return 0
	}
	return float64(u.CacheRead) / float64(in)
}

// For is the rates a request with usage u pays: the long-prompt rates when
// its prompt is over the limit, else p itself.
func (p Price) For(u Usage) Price {
	if l := p.Long; l != nil && u.In+u.CacheRead+u.CacheWrite > l.Over {
		return Price{In: l.In, Out: l.Out, CacheRead: l.CacheRead, CacheWrite: l.CacheWrite, CacheWrite1h: l.CacheWrite1h}
	}
	return p
}

// CheckPrice refuses a configured long-prompt price without a positive
// limit or without input, output, cache-read and cache-write rates.
func (m Model) CheckPrice(tier string) error {
	if m.Price == nil || m.Price.Long == nil {
		return nil
	}
	if l := m.Price.Long; l.Over <= 0 || l.In <= 0 || l.Out <= 0 || l.CacheRead <= 0 || l.CacheWrite <= 0 {
		return fmt.Errorf("tier %q: price.long needs over, in, out, cache_read and cache_write above zero", tier)
	}
	return nil
}

// Cost is the price of u in dollars.
func (u Usage) Cost(p Price) float64 {
	p = p.For(u)
	return (float64(u.In)*p.In + float64(u.Out)*p.Out +
		float64(u.CacheRead)*p.CacheRead + float64(u.CacheWrite)*p.CacheWrite) / 1e6
}

// knownPrices are list prices for models whose config gives none. A model not
// listed here has no known price until its config sets one.
var knownPrices = []struct {
	prefix string
	p      Price
}{
	{"claude-opus-5-5", Price{In: 4, Out: 20, CacheRead: 0.20, CacheWrite: 5, CacheWrite1h: 8}},
	{"claude-sonnet-5-5", Price{In: 2, Out: 10, CacheRead: 0.10, CacheWrite: 2.5, CacheWrite1h: 4}},
	{"claude-haiku-5-5", Price{In: 0.10, Out: 0.50, CacheRead: 0.01, CacheWrite: 0.125, CacheWrite1h: 0.20,
		Long: &LongPrice{Over: 100_000, In: 0.50, Out: 2.50, CacheRead: 0.05, CacheWrite: 0.625, CacheWrite1h: 1.00}}},
	{"claude-fable-5-2", Price{In: 8, Out: 40, CacheRead: 0.20, CacheWrite: 10, CacheWrite1h: 16}},
	{"gpt-6-luna", Price{In: 0.10, Out: 0.50, CacheRead: 0.01}},
}

// knownWindows are the context windows, in tokens, of models whose window is
// known. A model not listed here has no known window.
var knownWindows = []struct {
	prefix string
	tokens int
}{
	{"claude-opus-5-5", 1_000_000},
	{"claude-sonnet-5-5", 1_000_000},
	{"claude-haiku-5-5", 1_000_000},
	{"claude-fable-5-2", 1_000_000},
	{"gpt-6-luna", 256_000},
}

// Window is the model's context window in tokens, or 0 when it is not known.
func (m Model) Window() int {
	name := m.Model
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimPrefix(name, "anthropic.")
	for _, k := range knownWindows {
		if strings.HasPrefix(name, k.prefix) {
			return k.tokens
		}
	}
	return 0
}

// PriceOf is the model's configured price, or the list price if known. With
// a one-hour cache, CacheWrite is the one-hour write price.
func (m Model) PriceOf() Price {
	p := m.basePrice()
	if m.CacheTTL == "1h" {
		p.CacheWrite = write1h(p.CacheWrite, p.CacheWrite1h, p.In)
		if l := p.Long; l != nil {
			c := *l
			c.CacheWrite = write1h(c.CacheWrite, c.CacheWrite1h, c.In)
			p.Long = &c
		}
	}
	return p
}

func write1h(w, w1h, in float64) float64 {
	if w1h != 0 {
		return w1h
	}
	return 2 * in
}

func (m Model) basePrice() Price {
	p, _ := m.lookupPrice()
	return p
}

// PriceKnown says whether the model has a price: one in its config or a list
// price. Without one its calls are counted as $0, which is not what they cost.
func (m Model) PriceKnown() bool {
	_, ok := m.lookupPrice()
	return ok
}

func (m Model) lookupPrice() (Price, bool) {
	if m.Price != nil {
		return *m.Price, true
	}
	name := m.Model
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimPrefix(name, "anthropic.")
	for _, k := range knownPrices {
		if strings.HasPrefix(name, k.prefix) {
			return k.p, true
		}
	}
	return Price{}, false
}

// DefaultMaxTokens is the output limit an Anthropic request carries when the
// tier configures none.
const DefaultMaxTokens = 64000

// OutputLimit is the most output tokens a request to the model may produce.
func (m Model) OutputLimit() int {
	if m.MaxTokens > 0 {
		return m.MaxTokens
	}
	return DefaultMaxTokens
}

// CheckCacheTTL refuses a cache_ttl other than "5m" or "1h", and any
// cache_ttl on a tier whose format has no cache marks.
func (m Model) CheckCacheTTL(tier string) error {
	if m.CacheTTL == "" {
		return nil
	}
	if m.API != "" && m.API != "anthropic" {
		return fmt.Errorf(`tier %s: cache_ttl applies only to "api": "anthropic" tiers (this one is %q)`, tier, m.API)
	}
	if m.CacheTTL != "5m" && m.CacheTTL != "1h" {
		return fmt.Errorf(`tier %s: cache_ttl %q is not "5m" or "1h"`, tier, m.CacheTTL)
	}
	return nil
}

// ResolveBaseURL takes the tier's address from BaseURLEnv when that
// variable is set and non-empty, keeping BaseURL as the fallback. A tier
// whose variable is unset with no BaseURL to fall back on is refused.
func (m *Model) ResolveBaseURL(tier string) error {
	if m.BaseURLEnv == "" {
		return nil
	}
	if v := os.Getenv(m.BaseURLEnv); v != "" {
		m.BaseURL = v
		return nil
	}
	if m.BaseURL == "" {
		return fmt.Errorf("tier %s: %s is not set (its base_url_env) and the tier has no base_url", tier, m.BaseURLEnv)
	}
	return nil
}

// Key reads the model's key from its environment variable.
func (m Model) Key() (string, error) {
	if m.KeyEnv == "" {
		return "", nil
	}
	k := os.Getenv(m.KeyEnv)
	if k == "" {
		msg := fmt.Sprintf("%s is not set (the key for model %s)", m.KeyEnv, m.Model)
		if note, _ := keptNote.Load().(string); note != "" {
			msg += "; " + note
		}
		return "", errors.New(msg)
	}
	return k, nil
}

var keptNote atomic.Value

// SetKeptNote sets a sentence added to the missing-key error: a kept agent
// uses the environment it was started with, which a client that attached
// later may not know. "" clears it. It must not hold a key's value.
func SetKeptNote(note string) { keptNote.Store(note) }

// ToolCall is one bash call the model asked for.
type ToolCall struct {
	ID       string
	Command  string
	TimeoutS int
	// Bad is set when the call could not be read (unknown tool, broken
	// arguments). The loop answers it with this text instead of running it.
	Bad string
}

// Stop reasons, common to both APIs.
const (
	StopEnd       = "end"
	StopTool      = "tool"
	StopMaxTokens = "max_tokens"
	StopRefusal   = "refusal"
	StopContext   = "context"
)

// Reply is one model response.
type Reply struct {
	// Message is the assistant message in the API's own format, ready to
	// append to the conversation.
	Message json.RawMessage
	Text    string
	Calls   []ToolCall
	Stop    string
	Usage   Usage
	// Detail explains a refusal or an unusual stop.
	Detail string
	// Searches is how many web searches the API ran for the reply.
	Searches int
}

// Context is how many tokens the conversation held after this reply.
func (r *Reply) Context() int64 {
	return r.Usage.In + r.Usage.CacheRead + r.Usage.CacheWrite + r.Usage.Out
}

// Events receives output as it streams. Any field may be nil.
type Events struct {
	Text    func(delta string)
	Thought func(delta string)
	// FirstByte is called when the first byte of a successful answer's body
	// arrives, once for each try.
	FirstByte func()
	// Retry is called each time a failed try is about to be made again.
	Retry func(err error)
	// Discard is called, before the retry, when a failed try had already
	// shown chars characters of text and reasoning: the reply so far is
	// discarded and is being sent again.
	Discard func(chars int)

	// blockDone is set inside post: the reader calls it when the try has
	// delivered a complete content block.
	blockDone func()
}

// Image is an image attached to a user message.
type Image struct {
	MediaType string
	Data      string // base64
}

// Client is one model behind one wire format.
type Client interface {
	Model() Model
	// Send posts the conversation and returns the reply. withBash offers the
	// bash tool.
	Send(ctx context.Context, system string, messages []json.RawMessage, withBash bool, ev Events) (*Reply, error)
	UserMessage(text string, images []Image) json.RawMessage
	// ToolResults builds the message or messages that answer calls. note is
	// appended after the results, where the model reads it with them.
	ToolResults(calls []ToolCall, outputs []string, note string) []json.RawMessage
	// StripThinking removes reasoning blocks from messages[from:]. An edited
	// history makes later reasoning blocks invalid on some models.
	StripThinking(messages []json.RawMessage, from int) []json.RawMessage
	// ImagePart describes, for the system prompt, the block that shows the
	// model an image when added to the transcript.
	ImagePart() string
	// History reads messages, stored in this client's wire format, back as
	// Parts, so the conversation can be shown again.
	History(messages []json.RawMessage) []Part
}

// Layouter is a Client that keeps the conversation in a shape other than its
// API's own input. Layout describes that shape, for the system prompt of a
// model that may edit the file at path.
type Layouter interface {
	Layout(path string) string
}

// WebSearchTool is the type of Anthropic's web search server tool.
const WebSearchTool = "web_search_20260318"

// SearchFee is what one web search costs, in dollars ($10 per 1000).
const SearchFee = 0.01

// OpenRouterSearch is the value of a tier's "search" that turns on
// OpenRouter's web search server tool.
const OpenRouterSearch = "openrouter"

// OpenRouterSearchFee is what one search through OpenRouter's web_search
// tool costs, in dollars: its default engine, Exa's auto mode, charges
// $0.007 a request.
const OpenRouterSearchFee = 0.007

// Searcher is a Client that can answer with the web search server tool.
type Searcher interface {
	Search(ctx context.Context, system, query string, maxUses int) (*Reply, error)
}

// CanSearch says whether a model has a web search server tool: Anthropic's
// API has one, and so does OpenRouter's when the tier sets "search":
// "openrouter".
func (m Model) CanSearch() bool {
	return m.API == "" || m.API == "anthropic" || m.Search == OpenRouterSearch
}

// FeePerSearch is what one web search on this tier costs in dollars, beyond
// the tokens.
func (m Model) FeePerSearch() float64 {
	if m.Search == OpenRouterSearch {
		return OpenRouterSearchFee
	}
	return SearchFee
}

// CheckSearch refuses a search setting other than "openrouter", and that on
// any tier but an "api": "openai" or "responses" one.
func (m Model) CheckSearch(tier string) error {
	if m.Search == "" {
		return nil
	}
	if m.Search != OpenRouterSearch {
		return fmt.Errorf("tier %s: search %q is not %q", tier, m.Search, OpenRouterSearch)
	}
	if m.API != "openai" && m.API != "responses" {
		return fmt.Errorf(`tier %s: search %q applies only to "api": "openai" and "responses" tiers (this one is %q)`, tier, m.Search, m.API)
	}
	return nil
}

// APIError is a non-2xx answer from a model API.
type APIError struct {
	Status int
	Body   string
	// NoKey is set for a 401 or 403 answered to a tier that sent no key.
	NoKey string
	// Who names the model that answered, as the start of a sentence ("The
	// strong tier (claude-opus-5-5)"). Empty when not known.
	Who string
	// RetryAfter is the provider's Retry-After hint, in whole seconds; 0 when
	// it sent none.
	RetryAfter int
}

// Class is how a provider's answer is told apart: what it means for a retry
// and what to tell the user.
type Class string

const (
	// ClassUsageLimit: the key's usage limit or quota is spent. Waiting a few
	// seconds does not help, so it is never retried.
	ClassUsageLimit Class = "usage_limit"
	// ClassRateLimit: too many requests for now. Retried, honouring retry-after.
	ClassRateLimit Class = "rate_limit"
	// ClassOverloaded: the provider is overloaded (529, 503). Retried.
	ClassOverloaded Class = "overloaded"
	// ClassInFlightBudget: OpenRouter's 402 with metadata.reason
	// "in_flight_budget_exhausted", temporary capacity tied to requests still
	// in flight, not a spent balance. Not retried by the client: the turn
	// stops, the session stays resumable, and the error carries the
	// provider's retry hint.
	ClassInFlightBudget Class = "in_flight_budget"
)

// inFlightReason is the metadata.reason OpenRouter gives for ClassInFlightBudget.
const inFlightReason = "in_flight_budget_exhausted"

// metadataReason reads error.metadata.reason out of an error body.
func metadataReason(body string) string {
	var j struct {
		Error struct {
			Metadata struct {
				Reason string `json:"reason"`
			} `json:"metadata"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(body), &j) != nil {
		return ""
	}
	return j.Error.Metadata.Reason
}

// errorFields reads the message, type and code out of an error body in either
// wire format; a body that is not JSON is the message.
func errorFields(body string) (msg, typ, code string) {
	var j struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(body), &j) != nil || len(j.Error) == 0 {
		return body, "", ""
	}
	var o struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	}
	if json.Unmarshal(j.Error, &o) == nil {
		c, _ := o.Code.(string)
		return o.Message, o.Type, c
	}
	var s string
	if json.Unmarshal(j.Error, &s) == nil {
		return s, "", ""
	}
	return body, "", ""
}

// Class says what kind of answer this is: ClassUsageLimit, ClassRateLimit,
// ClassOverloaded, or "" for any other.
func (e *APIError) Class() Class {
	msg, typ, code := errorFields(e.Body)
	text := strings.ToLower(msg + " " + typ + " " + code)
	switch {
	case e.Status == 402 && metadataReason(e.Body) == inFlightReason:
		return ClassInFlightBudget
	case e.Status == 402:
		return ClassUsageLimit // depleted credits
	case typ == "insufficient_quota" || code == "insufficient_quota":
		return ClassUsageLimit
	case (e.Status == 400 || e.Status == 429) && strings.Contains(text, "usage limit"):
		return ClassUsageLimit
	case e.Status == 429 && (strings.Contains(text, "quota") || strings.Contains(text, "billing")):
		return ClassUsageLimit
	case e.Status == 429:
		return ClassRateLimit
	case e.Status == 529 || e.Status == 503:
		return ClassOverloaded
	}
	return ""
}

// ToolBlocked says whether the answer is a 403 permission_error: a proxy in
// front of the model refuses a tool (such as web search) for that model.
func (e *APIError) ToolBlocked() bool {
	if e.Status != 403 || e.NoKey != "" {
		return false
	}
	_, typ, _ := errorFields(e.Body)
	return typ == "permission_error"
}

// ToolBlocked is whether err's chain holds an APIError for which
// (*APIError).ToolBlocked is true.
func ToolBlocked(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.ToolBlocked()
}

var regainRe = regexp.MustCompile(`(?i)regain access on (.+?)(?:\.(?:\s|$)|$)`)

// Until is the date access returns, when the provider says.
func (e *APIError) Until() string {
	msg, _, _ := errorFields(e.Body)
	if m := regainRe.FindStringSubmatch(msg); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// ClassOf is the class of the API error in err's chain, or "".
func ClassOf(err error) Class {
	var e *APIError
	if errors.As(err, &e) {
		return e.Class()
	}
	return ""
}

// NewAPIError builds the error for a non-2xx answer from the model who.
func NewAPIError(status int, body, who string) *APIError {
	return &APIError{Status: status, Body: strings.TrimSpace(body), Who: who}
}

// usageLimitSentence names the cause of a spent usage limit.
func (e *APIError) usageLimitSentence() string {
	who := e.Who
	if who == "" {
		who = "The model API key"
	}
	s := who + " has reached its usage limit with the provider, so requests are refused"
	if u := e.Until(); u != "" {
		return s + "; access returns on " + u + "."
	}
	return s + "; the provider did not say when access returns."
}

// inFlightSentence words ClassInFlightBudget without the provider's raw
// metadata.
func (e *APIError) inFlightSentence() string {
	who := e.Who
	if who == "" {
		who = "The model API"
	}
	s := who + " refused the request: the provider's budget for requests in flight is used up for now (HTTP 402, in_flight_budget_exhausted). This is temporary and is not an empty account balance"
	if e.RetryAfter > 0 {
		s += fmt.Sprintf("; the provider asks you to retry in %d seconds (Retry-After: %d)", e.RetryAfter, e.RetryAfter)
	} else {
		s += "; the provider gave no retry hint"
	}
	return s + ". Nothing was replayed: wait, then resume the session and send a message to continue."
}

// hasAuthHeader says whether the tier's own headers carry credentials, so a
// missing key_env is not the reason for a 401.
func (m Model) hasAuthHeader() bool {
	for k := range m.Headers {
		if k = strings.ToLower(k); k == "authorization" || k == "x-api-key" {
			return true
		}
	}
	return false
}

// noKeyError words a 401 or 403 for a tier without key_env.
func noKeyError(m Model, e *APIError) *APIError {
	msg := e.Body
	var j struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(e.Body), &j) == nil && len(j.Error) > 0 {
		var o struct {
			Message string `json:"message"`
		}
		var str string
		if json.Unmarshal(j.Error, &o) == nil && o.Message != "" {
			msg = o.Message
		} else if json.Unmarshal(j.Error, &str) == nil && str != "" {
			msg = str
		}
	}
	where := m.ConfigPath
	if where == "" {
		where = "the config file"
	}
	return &APIError{Status: e.Status, Body: e.Body, Who: e.Who, RetryAfter: e.RetryAfter, NoKey: fmt.Sprintf(
		"the %s tier (%s) sent no key and the API answered %d: set \"key_env\" on that tier in %s (for the Anthropic API: \"key_env\": \"ANTHROPIC_API_KEY\")\n%s",
		m.Tier, m.Model, e.Status, where, msg)}
}

// InvalidHistoryHint follows the API's refusal of the conversation's tool-call
// pairing: no retry or repair made it valid, so the conversation needs a
// different start. It names only slash commands that the terminal app and the
// web page both have and that help here: /compact summarizes the older turns
// (so it helps when the broken pair is not in the last few it keeps) and
// /clear starts a new session. /undo puts back files, not the conversation,
// and a fork copies the whole conversation, so neither is named.
const InvalidHistoryHint = "The conversation's tool calls and results no longer match, and the harness could not repair it. " +
	"Type /compact to summarize the older turns (this helps when the broken part is not in the last few turns, which it keeps), " +
	"or /clear to start a new session in this directory and paste in what it needs."

func (e *APIError) Error() string {
	if e.NoKey != "" {
		return e.NoKey
	}
	b := e.Body
	if len(b) > 2000 {
		b = b[:2000] + "…"
	}
	raw := fmt.Sprintf("model API returned %d: %s", e.Status, b)
	switch e.Class() {
	case ClassInFlightBudget:
		return e.inFlightSentence()
	case ClassUsageLimit:
		return e.usageLimitSentence() + "\n" + raw
	}
	if e.Status == 400 && invalidHistory(e.Body) {
		return raw + "\n" + InvalidHistoryHint
	}
	return raw
}

// New builds the client for m.
func New(m Model) (Client, error) {
	switch m.API {
	case "", "anthropic":
		return &anthropicClient{m: m}, nil
	case "openai":
		return &openaiClient{m: m}, nil
	case "responses":
		return &responsesClient{m: m}, nil
	}
	return nil, fmt.Errorf("unknown api %q for model %s (want anthropic, openai or responses)", m.API, m.Model)
}

// BashTool is the one tool the agent has.
const (
	BashName = "bash"
	BashDesc = "Run a command with bash -lc. Each call is a new shell in the working directory: a cd or an exported variable does not carry over to the next call, and standard input is empty. " +
		"Returns stdout and stderr together, then the exit code. Of output over 60,000 bytes only the first and last 30,000 come back, with the path of the file that holds all of it."
)

// BashSchema is the tool's JSON schema.
var BashSchema = json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"The shell command or script to run."},"timeout_s":{"type":"integer","minimum":1,"maximum":86400,"description":"Seconds until the command is killed and its output so far returned. Left out, the configured default applies: 120 unless it was changed. Set it for longer work."}},"required":["command"]}`)

func parseBashInput(raw []byte) (cmd string, timeout int, bad string) {
	var in struct {
		Command  *string  `json:"command"`
		TimeoutS *float64 `json:"timeout_s"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", 0, "the tool arguments were not valid JSON: " + err.Error()
	}
	if in.Command == nil || strings.TrimSpace(*in.Command) == "" {
		return "", 0, "the tool call had no command"
	}
	if in.TimeoutS != nil {
		timeout = int(*in.TimeoutS)
	}
	return *in.Command, timeout, ""
}

type cacheKey struct{}

type maxTokensKey struct{}

// CapMaxTokens makes a request sent with ctx ask for at most n output tokens,
// when that is less than the tier's own limit.
func CapMaxTokens(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, maxTokensKey{}, n)
}

// outputLimit is the output limit of a request sent with ctx: the tier's own
// (0 for none), lowered by CapMaxTokens.
func outputLimit(ctx context.Context, own int) int {
	n, ok := ctx.Value(maxTokensKey{}).(int)
	if !ok || (own > 0 && own <= n) {
		return own
	}
	return n
}

type cacheMode struct {
	off    bool
	prefix int
}

// NoCache makes the Anthropic client send the request with no cache marks: a
// call whose prefix nothing will read again should not pay the 25% premium
// that writing the cache costs.
func NoCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, cacheKey{}, cacheMode{off: true})
}

// CachePrefix makes the Anthropic client mark the cache at the end of the
// first n messages, not at the end of the last one, and so read the prefix an
// earlier request left in the cache without writing the messages that follow
// it. The system prompt keeps its mark.
func CachePrefix(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, cacheKey{}, cacheMode{prefix: n})
}
