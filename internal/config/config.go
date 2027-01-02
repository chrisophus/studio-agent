// Package config reads which models the agent may use.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// Tier names. The strong model runs the loop; the others are there for the
// strong model to call when cheaper work will do.
const (
	Strong = "strong"
	Medium = "medium"
	Cheap  = "cheap"
	// Auto is not a tier: a session started with it starts on medium, or strong
	// when its first prompt says so, and moves to strong on evidence.
	Auto = "auto"
)

// Decision is the decision model: it answers yes/no questions with a
// probability instead of writing text.
type Decision struct {
	// API is "decisions" (POST {url}/v1/decisions) or "systemone"
	// (POST {url}/v1/systemone).
	// A URL ending in /decisions or /systemone is the endpoint itself and
	// is posted to as given (for an LLM relay); any other URL gets /v1/<api>
	// appended. URLEnv names a variable holding the URL; when set and
	// non-empty it wins over URL.
	API    string `json:"api"`
	URL    string `json:"url"`
	URLEnv string `json:"url_env,omitempty"`
	KeyEnv string `json:"key_env"`
	Model  string `json:"model"`
	// PerM is dollars per million input tokens.
	PerM float64 `json:"per_m,omitempty"`
	// Checks are asked when the model finishes a prompt. Nil means the
	// agent's defaults; an empty list turns finish checks off.
	Checks []Check `json:"checks"`
	// AutoThreshold is no longer used: an "auto" session starts on the medium
	// tier. It is still read so that an old config loads; Load says so on stderr.
	AutoThreshold float64 `json:"auto_threshold,omitempty"`
	// ConfirmThreshold is how sure the decision model must be that a command
	// is destructive before the client is asked (see Config.Confirm). Zero
	// means 0.7.
	ConfirmThreshold float64 `json:"confirm_threshold,omitempty"`
	// AutoStrongThreshold is how sure the decision model must be that a
	// mistake in the task is both likely and costly before a session started
	// with tier "auto" starts on the strong tier. Zero means 0.7.
	AutoStrongThreshold float64 `json:"auto_strong_threshold,omitempty"`
	// AutoEscalateTurns is how many model turns one prompt of an "auto"
	// session may take on the medium tier before it moves to strong. Zero
	// means 60.
	AutoEscalateTurns int `json:"auto_escalate_turns,omitempty"`
}

// Defaults of the "auto" tier's settings.
const (
	DefaultAutoStrongThreshold = 0.7
	DefaultAutoEscalateTurns   = 60
)

// StrongThreshold is AutoStrongThreshold or its default.
func (d Decision) StrongThreshold() float64 {
	if d.AutoStrongThreshold == 0 {
		return DefaultAutoStrongThreshold
	}
	return d.AutoStrongThreshold
}

// EscalateTurns is AutoEscalateTurns or its default.
func (d Decision) EscalateTurns() int {
	if d.AutoEscalateTurns <= 0 {
		return DefaultAutoEscalateTurns
	}
	return d.AutoEscalateTurns
}

// ConfirmDestructive is the one value of Config.Confirm that turns the
// gate on.
const ConfirmDestructive = "destructive"

// DefaultConfirmThreshold applies when the decision model gives no
// confirm_threshold.
const DefaultConfirmThreshold = 0.7

// Check is one yes/no question about how the model ended a prompt. A yes at
// or above Threshold sends the model back to look again.
type Check struct {
	Name      string  `json:"name"`
	Ask       string  `json:"ask"`
	Threshold float64 `json:"threshold"`
}

// Config is the agent's settings file.
type Config struct {
	Tiers map[string]llm.Model `json:"tiers"`
	// Main is the tier that runs the loop. Default: strong.
	Main     string    `json:"main,omitempty"`
	Decision *Decision `json:"decision,omitempty"`
	// Instructions are added to every session's system prompt.
	Instructions string `json:"instructions,omitempty"`
	// SkillDirs replaces the default skill directories (~/.claude/skills,
	// <cwd>/.cursor/skills, <cwd>/.claude/skills); later ones win.
	SkillDirs []string `json:"skill_dirs,omitempty"`
	// DefaultTimeoutS is the bash timeout when the model gives none.
	DefaultTimeoutS int `json:"default_timeout_s,omitempty"`
	// MaxParallel is how many bash calls of one model reply run at once.
	// Default: 8; 1 runs them one after another.
	MaxParallel int `json:"max_parallel,omitempty"`
	// HideMemory makes the agent process non-dumpable (Linux), so commands
	// cannot read its keys from /proc. Default: on, except inside OpenShell
	// (see HidesMemory).
	HideMemory *bool `json:"hide_memory,omitempty"`
	// Confirm, "destructive", makes an ACP session ask its client before a
	// command that looks destructive runs. Empty (the default) runs every
	// command at once. A session can override it with _meta.confirm.
	Confirm string `json:"confirm,omitempty"`
	// Mode is the prompt mode of ACP sessions: "task" (default) or
	// "interactive". A session can override it with _meta.mode.
	Mode string `json:"mode,omitempty"`
	// MCPServers are MCP servers every session may use through `studio-agent
	// mcp`. A server a client sends in session/new with the same name wins.
	MCPServers []MCPServer `json:"mcp_servers,omitempty"`
	// ContextLimit is the context size, in tokens, the person is willing to
	// carry: never more than the model's window, when that is known. A tier's
	// own context_limit wins. Default: 300000.
	ContextLimit int `json:"context_limit,omitempty"`
	// NoIdleCompact turns off compaction when the prompt cache has gone cold
	// or the new request is about something else (see agent.compactIdle).
	NoIdleCompact bool `json:"no_idle_compact,omitempty"`
	// CompactWarn is the share of the limit at which the model is told to
	// shorten its transcript (default 0.6); CompactAt the share at which the
	// framework compacts the conversation itself (default 0.85).
	CompactWarn float64 `json:"compact_warn,omitempty"`
	CompactAt   float64 `json:"compact_at,omitempty"`
	// MaxCost is the most one prompt may spend, in dollars, helpers included.
	// Zero (the default) sets no limit. The ACP prompt field _meta.maxCostUSD
	// wins over it.
	MaxCost float64 `json:"max_cost,omitempty"`
	// Suggest lets a client ask for the message the user would likely type
	// next (the terminal client shows it in the empty input). Each costs about
	// one read of the prompt cache. Default: on.
	Suggest *bool `json:"suggest,omitempty"`
	// Recap lets a client ask for a sentence or two on what the session is
	// doing, to show when the person comes back to it (the terminal client
	// does after 5 minutes away). Each costs about one read of the prompt
	// cache. Default: on. A recap the person asks for (/recap) runs anyway.
	Recap *bool `json:"recap,omitempty"`
	// AutoSub turns on the hand-off suggestion: after a prompt's second model
	// call the decision model is asked whether the prompt is an exploration
	// loop whose details are not needed afterwards, and if so the model is
	// told to hand it to `studio-agent sub -tier cheap`. Needs a `decision`
	// block. Default: off, until the cheap tier's quality is measured
	// (`studio-agent stats -autosub`).
	AutoSub bool `json:"auto_sub,omitempty"`
}

// Suggests reports whether next-message suggestions are on.
func (c *Config) Suggests() bool { return c.Suggest == nil || *c.Suggest }

// Recaps reports whether recaps for a returning person are on.
func (c *Config) Recaps() bool { return c.Recap == nil || *c.Recap }

// Defaults of the context limit and its two steps.
const (
	DefaultContextLimit = 300000
	DefaultCompactWarn  = 0.6
	DefaultCompactAt    = 0.85
)

// LimitOf is the context limit in tokens for a model: the tier's own, else
// the config's, never more than the model's window when that is known.
func (c *Config) LimitOf(m llm.Model) int {
	limit := m.ContextLimit
	if limit <= 0 {
		limit = c.ContextLimit
	}
	if limit <= 0 {
		limit = DefaultContextLimit
	}
	if w := m.Window(); w > 0 && limit > w {
		limit = w
	}
	return limit
}

// WarnFraction is CompactWarn or its default.
func (c *Config) WarnFraction() float64 {
	if c.CompactWarn <= 0 {
		return DefaultCompactWarn
	}
	return c.CompactWarn
}

// CompactFraction is CompactAt or its default.
func (c *Config) CompactFraction() float64 {
	if c.CompactAt <= 0 {
		return DefaultCompactAt
	}
	return c.CompactAt
}

// NameValue is an environment variable or an HTTP header, in the shape ACP
// uses for both.
type NameValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer is one MCP server, in the shape of ACP's session/new
// `mcpServers`: a stdio server has a command, its arguments and environment;
// an HTTP server has a url and headers (and "type": "http"). Type is
// inferred when empty: "http" with a url, "stdio" otherwise.
type MCPServer struct {
	Name    string      `json:"name"`
	Type    string      `json:"type,omitempty"`
	Command string      `json:"command,omitempty"`
	Args    []string    `json:"args,omitempty"`
	Env     []NameValue `json:"env,omitempty"`
	URL     string      `json:"url,omitempty"`
	Headers []NameValue `json:"headers,omitempty"`
}

// Transport is "stdio", "http", or another type as the config or client gave
// it ("sse"), which the agent does not speak.
func (m MCPServer) Transport() string {
	switch {
	case m.Type != "":
		return m.Type
	case m.URL != "":
		return "http"
	}
	return "stdio"
}

// MergeMCP joins the config's servers with a session's: a session's server
// replaces the config's of the same name, in its place; the rest of the
// session's follow. The first of equal names within one list is kept.
func MergeMCP(base, session []MCPServer) []MCPServer {
	var out []MCPServer
	at := map[string]int{}
	for _, m := range base {
		if _, dup := at[m.Name]; !dup {
			at[m.Name] = len(out)
			out = append(out, m)
		}
	}
	seen := map[string]bool{}
	for _, m := range session {
		if seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		if i, ok := at[m.Name]; ok {
			out[i] = m
		} else {
			at[m.Name] = len(out)
			out = append(out, m)
		}
	}
	return out
}

// OpenShellDir is the directory whose presence says the agent runs inside an
// OpenShell sandbox. A variable so that a test can point it elsewhere.
var OpenShellDir = "/.openshell"

// InOpenShell reports whether the agent runs inside OpenShell.
func InOpenShell() bool {
	_, err := os.Stat(OpenShellDir)
	return err == nil
}

// HideMemoryEnv reads STUDIO_AGENT_HIDE_MEMORY: 0/1, false/true, off/on or
// no/yes, in any case, around which spaces are ignored. ok is false when the
// variable is unset, empty or not understood.
func HideMemoryEnv() (hide, ok bool) {
	raw := os.Getenv("STUDIO_AGENT_HIDE_MEMORY")
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return false, false
	case "0", "false", "off", "no":
		return false, true
	case "1", "true", "on", "yes":
		return true, true
	}
	return false, false
}

// HidesMemory decides whether the agent makes itself non-dumpable, and
// whether it is inside OpenShell, where it does not by default: the
// supervisor there cannot inspect such a process and refuses its sockets.
// STUDIO_AGENT_HIDE_MEMORY (see HideMemoryEnv) wins over the settings file's
// hide_memory, which wins over the default. A file that cannot be read or
// parsed counts as absent here; Load reports it.
func HidesMemory() (hide, openshell bool) {
	openshell = InOpenShell()
	if v, ok := HideMemoryEnv(); ok {
		return v, openshell
	} else if raw := os.Getenv("STUDIO_AGENT_HIDE_MEMORY"); strings.TrimSpace(raw) != "" {
		fmt.Fprintf(os.Stderr, "studio-agent: ignoring STUDIO_AGENT_HIDE_MEMORY=%q: use 0/1, false/true, off/on or no/yes\n", raw)
	}
	if v := fileHideMemory(); v != nil {
		return *v, openshell
	}
	return !openshell, openshell
}

// HideMemoryChosen reports whether the environment or the settings file
// states hide_memory, so that the result of HidesMemory is not just the
// default.
func HideMemoryChosen() bool {
	if _, ok := HideMemoryEnv(); ok {
		return true
	}
	return fileHideMemory() != nil
}

// fileHideMemory is the settings file's hide_memory, nil when absent or when
// the file cannot be read or parsed.
func fileHideMemory() *bool {
	var c struct {
		HideMemory *bool `json:"hide_memory"`
	}
	if data, err := os.ReadFile(Path()); err == nil && json.Unmarshal(data, &c) == nil {
		return c.HideMemory
	}
	return nil
}

// DefaultMaxParallel is how many bash calls of one reply run at once when
// the config does not say.
const DefaultMaxParallel = 8

// Path is where the settings file is looked for.
func Path() string {
	if p := os.Getenv("STUDIO_AGENT_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "studio-agent", "config.json")
}

// Load reads the settings file. With no file, the three tiers are Anthropic's
// models, reached with ANTHROPIC_API_KEY at ANTHROPIC_BASE_URL.
func Load() (*Config, error) {
	c := &Config{}
	p := Path()
	data, err := os.ReadFile(p)
	switch {
	case err == nil:
		dec := json.NewDecoder(strings.NewReader(string(data)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(c); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	case !os.IsNotExist(err) || os.Getenv("STUDIO_AGENT_CONFIG") != "":
		return nil, err
	}
	if c.Tiers == nil {
		c.Tiers = map[string]llm.Model{}
	}
	for i, m := range c.MCPServers {
		if m.Name == "" || strings.ContainsAny(m.Name, " \t\r\n") {
			return nil, fmt.Errorf("%s: mcp_servers[%d]: a server needs a name without spaces", p, i)
		}
	}
	base := os.Getenv("ANTHROPIC_BASE_URL")
	keyEnv, auth := AnthropicKeyEnv, ""
	if os.Getenv(AnthropicKeyEnv) == "" && os.Getenv(AnthropicTokenEnv) != "" {
		keyEnv, auth = AnthropicTokenEnv, "bearer"
	}
	defaults := map[string]llm.Model{
		Strong: {Model: "claude-opus-5-5", Effort: "high"},
		Medium: {Model: "claude-sonnet-5-5", Effort: "medium"},
		Cheap:  {Model: "claude-haiku-5-5"},
	}
	for name, d := range defaults {
		if _, ok := c.Tiers[name]; ok {
			continue
		}
		d.API, d.BaseURL, d.KeyEnv, d.Auth = "anthropic", base, keyEnv, auth
		c.Tiers[name] = d
	}
	for _, name := range c.TierNames() {
		m := c.Tiers[name]
		if err := m.ResolveBaseURL(name); err != nil {
			return nil, err
		}
		if err := m.CheckCacheTTL(name); err != nil {
			return nil, err
		}
		if err := m.CheckSearch(name); err != nil {
			return nil, err
		}
		if err := m.CheckPrice(name); err != nil {
			return nil, err
		}
		c.Tiers[name] = m
	}
	if c.Decision != nil {
		if err := c.Decision.resolve(); err != nil {
			return nil, err
		}
		if c.Decision.AutoThreshold != 0 {
			fmt.Fprintln(os.Stderr, "studio-agent: decision.auto_threshold is no longer used: an auto session starts on the medium tier (see decision.auto_strong_threshold and decision.auto_escalate_turns)")
		}
	}
	if c.Main == "" {
		c.Main = Strong
	}
	if _, ok := c.Tiers[c.Main]; !ok && c.Main != Auto {
		return nil, fmt.Errorf("main tier %q is not one of the tiers (%s) or auto", c.Main, strings.Join(c.TierNames(), ", "))
	}
	if c.Confirm != "" && c.Confirm != ConfirmDestructive {
		return nil, fmt.Errorf("confirm %q is not supported (want %q or nothing)", c.Confirm, ConfirmDestructive)
	}
	if c.Mode != "" && c.Mode != "task" && c.Mode != "interactive" {
		return nil, fmt.Errorf("mode %q is not supported (want \"task\", \"interactive\" or nothing)", c.Mode)
	}
	if c.ContextLimit < 0 {
		return nil, fmt.Errorf("context_limit %d is negative", c.ContextLimit)
	}
	for _, name := range c.TierNames() {
		if c.Tiers[name].ContextLimit < 0 {
			return nil, fmt.Errorf("tier %s: context_limit %d is negative", name, c.Tiers[name].ContextLimit)
		}
	}
	if c.MaxCost < 0 {
		return nil, fmt.Errorf("max_cost %g is negative", c.MaxCost)
	}
	if c.CompactWarn < 0 || c.CompactAt < 0 || c.CompactAt > 1 || c.WarnFraction() >= c.CompactFraction() {
		return nil, fmt.Errorf("compact_warn (%g) must be above 0 and below compact_at (%g), which may be at most 1", c.WarnFraction(), c.CompactFraction())
	}
	if c.DefaultTimeoutS == 0 {
		c.DefaultTimeoutS = 120
	}
	if c.MaxParallel < 1 {
		c.MaxParallel = DefaultMaxParallel
	}
	return c, nil
}

func (d *Decision) resolve() error {
	if d.URLEnv != "" {
		if v := os.Getenv(d.URLEnv); v != "" {
			d.URL = v
		} else if d.URL == "" {
			return fmt.Errorf("decision: url_env %s is not set and there is no url", d.URLEnv)
		}
	}
	if d.URL == "" {
		return fmt.Errorf("decision: url is empty")
	}
	_, _, err := d.Endpoint()
	return err
}

// Endpoint returns the API and the full address to post to. A URL ending in
// /decisions or /systemone is the endpoint itself; it names the API when
// none is set and must agree with one that is.
func (d Decision) Endpoint() (api, url string, err error) {
	u := strings.TrimRight(d.URL, "/")
	last := u[strings.LastIndex(u, "/")+1:]
	named := last == "decisions" || last == "systemone"
	api = d.API
	if named {
		if api == "" {
			api = last
		} else if api != last {
			return "", "", fmt.Errorf("decision: api %q disagrees with url %s, which ends in /%s", api, d.URL, last)
		}
	}
	if api == "" {
		api = "decisions"
	}
	if api != "decisions" && api != "systemone" {
		return "", "", fmt.Errorf("unknown decision api %q (want decisions or systemone)", api)
	}
	if named {
		return api, u, nil
	}
	return api, strings.TrimSuffix(u, "/v1") + "/v1/" + api, nil
}

// TierNames lists the configured tiers in a stable order.
func (c *Config) TierNames() []string {
	names := make([]string, 0, len(c.Tiers))
	for n := range c.Tiers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Client builds the client for a tier.
func (c *Config) Client(tier string) (llm.Client, error) {
	m, ok := c.Tiers[tier]
	if !ok {
		return nil, fmt.Errorf("no tier %q (have %s)", tier, strings.Join(c.TierNames(), ", "))
	}
	m.Tier, m.ConfigPath = tier, Path()
	return llm.New(m)
}

// The variables the default tiers read their key from: the API key, or
// failing that a token sent as a bearer token. A decision model whose key_env
// is the API key falls back to the token in the same way.
const (
	AnthropicKeyEnv   = "ANTHROPIC_API_KEY"
	AnthropicTokenEnv = "ANTHROPIC_AUTH_TOKEN"
)

// KeyEnvs names every environment variable that holds a model key: each
// tier's and the decision model's. The commands the model runs get none of
// them.
func (c *Config) KeyEnvs() []string {
	seen := map[string]bool{}
	var names []string
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	for _, n := range c.TierNames() {
		add(c.Tiers[n].KeyEnv)
	}
	if c.Decision != nil {
		add(c.Decision.KeyEnv)
		if c.Decision.KeyEnv == AnthropicKeyEnv {
			add(AnthropicTokenEnv) // the decision model may use it instead
		}
	}
	return names
}
