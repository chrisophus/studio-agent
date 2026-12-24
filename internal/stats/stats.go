// Package stats sums up sessions from what they left on disk: meta.json,
// ledger.jsonl and the event log, events.jsonl.
package stats

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// Row is one session's numbers, or the totals of several. A field that only
// the event log can give is nil for a session written before the log existed.
type Row struct {
	ID  string `json:"id"`
	Dir string `json:"dir,omitempty"`
	// Sessions is how many sessions a totals row adds up.
	Sessions int    `json:"sessions,omitempty"`
	Tier     string `json:"tier,omitempty"`
	// TierP is the decision model's probability when it chose the tier.
	TierP *float64 `json:"tier_p,omitempty"`
	// Escalated is why an auto session moved to the strong tier, when it did;
	// Tier is then the tier it finished on.
	Escalated  string `json:"escalated,omitempty"`
	Prompts    *int   `json:"prompts"`
	ModelCalls *int   `json:"model_calls"`
	Commands   *int   `json:"commands"`
	// Cost is everything spent, helpers included; HelperCost is the
	// helpers' and the decision model's part of it.
	Cost       float64 `json:"cost"`
	HelperCost float64 `json:"helper_cost"`
	// CostUnknown says Cost leaves out calls to a model with no price: it is
	// then a lower bound, and the text report shows $? for it.
	CostUnknown bool `json:"cost_unknown,omitempty"`
	// HelperTiers is the `ask` and `sub` part of HelperCost by the tier the
	// helper ran on.
	HelperTiers    map[string]float64 `json:"helper_cost_by_tier,omitempty"`
	CacheReadShare float64            `json:"cache_read_share"`
	OutTokens      int64              `json:"out_tokens"`
	// ModelSeconds is the time spent waiting for the loop's model, and
	// CommandSeconds the time spent running commands.
	ModelSeconds   *float64 `json:"model_seconds"`
	CommandSeconds *float64 `json:"command_seconds"`
	PeakContext    *int64   `json:"peak_context"`
	FinalContext   *int64   `json:"final_context"`
	EditsAdopted   *int     `json:"edits_adopted"`
	ChecksFlagged  *int     `json:"checks_flagged"`
	// LastStop is how the last prompt ended: a stop reason, "cancelled",
	// "error", or "unfinished" when it has no end (still running, or the
	// process died).
	// TokensRemoved, EditCost, EditSaved and EditNet add up the session's
	// adopted edits (see Edit). The saving counts only the model calls made
	// so far. Nil for a session written before edits were measured.
	TokensRemoved *int64   `json:"tokens_removed"`
	EditCost      *float64 `json:"edit_cost"`
	EditSaved     *float64 `json:"edit_saved"`
	EditNet       *float64 `json:"edit_net"`
	// Rereads counts commands that repeated one an edit had removed the
	// result of.
	Rereads *int `json:"rereads"`
	// ToolUse counts commands by the known tool they ran (see ToolNames).
	// Nil for a session written before the event log.
	ToolUse map[string]int `json:"tool_use,omitempty"`
	// Edits are the adopted edits one by one.
	Edits []Edit `json:"edits,omitempty"`
	// Confirm sums up the confirm gate's events; nil when there are none.
	Confirm *Confirm `json:"confirm,omitempty"`
	// Ticket is the session's ticket label; Labels are all of them.
	Ticket   string            `json:"ticket,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	LastStop string            `json:"last_stop,omitempty"`
	// Commit is the build that ran the session's last prompt, when the log has it.
	Commit     string    `json:"commit,omitempty"`
	Created    time.Time `json:"created,omitzero"`
	LastActive time.Time `json:"last_active,omitzero"`

	usage llm.Usage
}

// Edit is what one adopted transcript edit cost and saved, in dollars. Cost
// is the first later call's cache-write tokens at the cache-write rate, less
// reading the same tokens from the cache. Saved is the tokens removed, for
// each later model call so far, at the cache-read rate.
type Edit struct {
	TokensRemoved int64   `json:"tokens_removed"`
	LaterCalls    int     `json:"later_calls"`
	Cost          float64 `json:"cost"`
	Saved         float64 `json:"saved"`
	Net           float64 `json:"net"`
}

// Report is what `studio-agent stats -json` prints.
type Report struct {
	Sessions []Row `json:"sessions"`
	Totals   Row   `json:"totals"`
}

// SessionDirs finds the sessions under each path: a path is a session
// directory (it holds meta.json) or a directory of sessions.
func SessionDirs(paths []string) ([]string, error) {
	var dirs []string
	for _, p := range paths {
		if isSession(p) {
			dirs = append(dirs, p)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if d := filepath.Join(p, e.Name()); e.IsDir() && isSession(d) {
				dirs = append(dirs, d)
			}
		}
	}
	return dirs, nil
}

func isSession(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "meta.json"))
	return err == nil && st.Mode().IsRegular()
}

// Read sums up the session in dir.
func Read(dir string) (Row, error) {
	data, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return Row{}, err
	}
	var m agent.Meta
	if err := json.Unmarshal(data, &m); err != nil {
		return Row{}, fmt.Errorf("%s: meta.json: %w", dir, err)
	}
	helpers := agent.LedgerCost(dir)
	final := m.Context
	r := Row{ID: m.ID, Dir: dir, Tier: m.Tier, Cost: m.Cost + helpers, HelperCost: helpers, CostUnknown: m.CostUnknown || agent.LedgerCostUnknown(dir), HelperTiers: agent.LedgerTiers(dir),
		CacheReadShare: m.Usage.CacheReadShare(), OutTokens: m.Usage.Out, FinalContext: &final,
		Created: m.Created, usage: m.Usage, Labels: m.Labels, Ticket: m.Labels["ticket"], Escalated: m.Escalated}
	if c := m.TierChoice; c != nil && c.Error == "" {
		p := c.P
		r.TierP = &p
	}
	if st, err := os.Stat(filepath.Join(dir, "meta.json")); err == nil {
		r.LastActive = st.ModTime().UTC()
	}
	events, err := agent.ReadEvents(dir)
	if err != nil {
		// A session from before the event log: meta.json and the ledger
		// are all there is.
		return r, nil
	}
	var prompts, calls, commands, edits, flagged int
	var modelS, commandS float64
	var peak int64
	var rereads int
	var toolUse map[string]int
	var lastModel llm.Usage
	var adopted []adoptedEdit
	oldEdit := false
	var conf *Confirm
	for _, e := range events {
		switch e.Type {
		case "confirm":
			if e.By != "" {
				if conf == nil {
					conf = newConfirm()
				}
				conf.add(e)
			}
		case "prompt":
			if e.Phase == "start" {
				prompts++
				if e.Commit != "" {
					r.Commit = e.Commit
				}
				r.LastStop = "unfinished"
			} else {
				r.LastStop = e.Stop
			}
		case "model":
			calls++
			modelS += e.Seconds
			if e.Error == "" {
				lastModel = e.Usage
				for i := range adopted {
					adopted[i].later++
				}
				peak = max(peak, e.Usage.In+e.Usage.CacheRead+e.Usage.CacheWrite+e.Usage.Out)
			}
		case "command":
			if e.By == "person" {
				// Typed by the person with no model call: not the model's work.
				continue
			}
			commands++
			commandS += e.Seconds
			for _, name := range ToolNames(e.Command) {
				if toolUse == nil {
					toolUse = map[string]int{}
				}
				toolUse[name]++
			}
		case "edit":
			if e.Outcome == "adopted" {
				edits++
				if e.ContextBefore == 0 || e.ContextAfter == 0 {
					oldEdit = true
				} else {
					adopted = append(adopted, adoptedEdit{e: e, first: lastModel})
				}
			}
		case "reread":
			rereads++
		case "checks":
			for _, a := range e.Answers {
				if a.Flagged {
					flagged++
				}
			}
		}
	}
	if !oldEdit {
		var removed int64
		var cost, saved float64
		for _, a := range adopted {
			ed := a.edit()
			r.Edits = append(r.Edits, ed)
			removed += ed.TokensRemoved
			cost += ed.Cost
			saved += ed.Saved
		}
		net := saved - cost
		r.TokensRemoved, r.EditCost, r.EditSaved, r.EditNet, r.Rereads = &removed, &cost, &saved, &net, &rereads
	}
	r.ToolUse = toolUse
	if conf != nil {
		conf.finish()
		r.Confirm = conf
	}
	r.Prompts, r.ModelCalls, r.Commands = &prompts, &calls, &commands
	r.ModelSeconds, r.CommandSeconds = &modelS, &commandS
	r.PeakContext, r.EditsAdopted, r.ChecksFlagged = &peak, &edits, &flagged
	if n := len(events); n > 0 && events[n-1].Time.After(r.LastActive) {
		r.LastActive = events[n-1].Time
	}
	return r, nil
}

// adoptedEdit is an adopted edit's event, the usage of the first model call
// after it and the number of model calls made later.
type adoptedEdit struct {
	e     agent.Event
	first llm.Usage
	later int
}

func (a adoptedEdit) edit() Edit {
	// Without the edit, the first call after it would have read the context
	// before it plus the command results that followed; its own reply is
	// not input.
	removed := a.e.ContextBefore + a.e.ResultsTokens - (a.e.ContextAfter - a.first.Out)
	// Writing the tokens to the cache cost the write rate instead of the
	// read rate. The results would have been written either way.
	written := max(a.first.CacheWrite-a.e.ResultsTokens, 0)
	cost := float64(written) * (a.e.PriceCacheWrite - a.e.PriceCacheRead) / 1e6
	saved := float64(removed) * float64(a.later) * a.e.PriceCacheRead / 1e6
	return Edit{TokensRemoved: removed, LaterCalls: a.later, Cost: cost, Saved: saved, Net: saved - cost}
}

// Collect reads every session under paths that was active within since (all
// of them when since is 0), oldest first, and adds them up.
func Collect(paths []string, since time.Duration) (Report, error) {
	dirs, err := SessionDirs(paths)
	if err != nil {
		return Report{}, err
	}
	rep := Report{Sessions: []Row{}}
	for _, d := range dirs {
		r, err := Read(d)
		if err != nil {
			return Report{}, err
		}
		if since > 0 && time.Since(r.LastActive) > since {
			continue
		}
		rep.Sessions = append(rep.Sessions, r)
	}
	sort.SliceStable(rep.Sessions, func(i, j int) bool { return rep.Sessions[i].Created.Before(rep.Sessions[j].Created) })
	rep.Totals = total(rep.Sessions)
	return rep, nil
}

// total adds rows up. A sum that only the event log gives is left out when
// no row has it, and counts only the rows that have it otherwise.
func total(rows []Row) Row {
	t := Row{ID: "total", Sessions: len(rows)}
	addInt := func(sum **int, v *int) {
		if v != nil {
			if *sum == nil {
				*sum = new(int)
			}
			**sum += *v
		}
	}
	addFloat := func(sum **float64, v *float64) {
		if v != nil {
			if *sum == nil {
				*sum = new(float64)
			}
			**sum += *v
		}
	}
	for _, r := range rows {
		t.Cost += r.Cost
		t.CostUnknown = t.CostUnknown || r.CostUnknown
		t.HelperCost += r.HelperCost
		for k, v := range r.HelperTiers {
			if t.HelperTiers == nil {
				t.HelperTiers = map[string]float64{}
			}
			t.HelperTiers[k] += v
		}
		t.OutTokens += r.OutTokens
		t.usage.Add(r.usage)
		addInt(&t.Prompts, r.Prompts)
		addInt(&t.ModelCalls, r.ModelCalls)
		addInt(&t.Commands, r.Commands)
		addInt(&t.EditsAdopted, r.EditsAdopted)
		addInt(&t.ChecksFlagged, r.ChecksFlagged)
		addInt(&t.Rereads, r.Rereads)
		if r.Confirm != nil {
			if t.Confirm == nil {
				t.Confirm = newConfirm()
			}
			t.Confirm.merge(r.Confirm)
		}
		for name, n := range r.ToolUse {
			if t.ToolUse == nil {
				t.ToolUse = map[string]int{}
			}
			t.ToolUse[name] += n
		}
		if r.TokensRemoved != nil {
			if t.TokensRemoved == nil {
				t.TokensRemoved = new(int64)
			}
			*t.TokensRemoved += *r.TokensRemoved
		}
		addFloat(&t.EditCost, r.EditCost)
		addFloat(&t.EditSaved, r.EditSaved)
		addFloat(&t.EditNet, r.EditNet)
		addFloat(&t.ModelSeconds, r.ModelSeconds)
		addFloat(&t.CommandSeconds, r.CommandSeconds)
		if r.PeakContext != nil && (t.PeakContext == nil || *r.PeakContext > *t.PeakContext) {
			p := *r.PeakContext
			t.PeakContext = &p
		}
	}
	t.CacheReadShare = t.usage.CacheReadShare()
	return t
}

// Since reads a -since value: a Go duration such as "24h" or "90m", or a
// number of days such as "7d".
func Since(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseFloat(days, 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("-since %q: want a duration such as 24h or 7d", s)
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("-since %q: want a duration such as 24h or 7d", s)
	}
	return d, nil
}

// WriteText prints the report as a table, one row per session and a totals
// row. An empty cell is a number the session's files do not give.
func WriteText(w io.Writer, rep Report) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tTIER\tPROMPTS\tCALLS\tCMDS\tCOST\tHELPERS\tCACHED\tOUT\tMODEL_S\tCMD_S\tPEAK_CTX\tCTX\tEDITS\tTOK_REMOVED\tEDIT_COST\tEDIT_SAVED\tEDIT_NET\tREREADS\tFLAGGED\tLAST\tTICKET\tCOMMIT")
	rows := append(append([]Row(nil), rep.Sessions...), rep.Totals)
	for i, r := range rows {
		id, tier := r.ID, r.Tier
		if i == len(rows)-1 {
			id = fmt.Sprintf("total (%d)", r.Sessions)
		}
		if r.TierP != nil {
			tier += fmt.Sprintf(" (p=%.2f)", *r.TierP)
		}
		if r.Escalated != "" {
			tier += " [" + r.Escalated + "]"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t$%.2f\t%.0f%%\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			id, tier, intCell(r.Prompts), intCell(r.ModelCalls), intCell(r.Commands),
			costCell(r), r.HelperCost, 100*r.CacheReadShare, r.OutTokens,
			secCell(r.ModelSeconds), secCell(r.CommandSeconds), int64Cell(r.PeakContext), int64Cell(r.FinalContext),
			intCell(r.EditsAdopted), int64Cell(r.TokensRemoved), dollarCell(r.EditCost), dollarCell(r.EditSaved), dollarCell(r.EditNet), intCell(r.Rereads), intCell(r.ChecksFlagged), r.LastStop, r.Ticket, r.Commit)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(rep.Totals.ToolUse) > 0 {
		if _, err := fmt.Fprintf(w, "Tool use by name (commands): %s\n", toolUseText(rep.Totals.ToolUse)); err != nil {
			return err
		}
	}
	if by := rep.Totals.HelperTiers; len(by) > 0 {
		tiers := make([]string, 0, len(by))
		for k := range by {
			tiers = append(tiers, k)
		}
		sort.Strings(tiers)
		parts := make([]string, len(tiers))
		for i, k := range tiers {
			parts[i] = fmt.Sprintf("%s $%.2f", k, by[k])
		}
		if _, err := fmt.Fprintln(w, "Helper cost by tier: "+strings.Join(parts, ", ")); err != nil {
			return err
		}
	}
	if err := writeConfirm(w, rep.Totals.Confirm); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w, "Edit saving counts only the model calls made so far: tokens removed times later calls, at the cache-read rate.")
	return err
}

// costCell is the session's cost, or $? when part of it could not be priced.
func costCell(r Row) string {
	if r.CostUnknown {
		return "$?"
	}
	return fmt.Sprintf("$%.2f", r.Cost)
}

func dollarCell(v *float64) string {
	if v == nil {
		return ""
	}
	return fmt.Sprintf("$%.4f", *v)
}

// WriteCurve prints one line for each successful model call of the session in
// dir: turn, context tokens, share of input read from the cache, and "edit"
// on a call that follows an adopted edit of the transcript.
func WriteCurve(w io.Writer, dir string) error {
	events, err := agent.ReadEvents(dir)
	if err != nil {
		return fmt.Errorf("%s: no event log: %w", dir, err)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TURN\tCONTEXT\tCACHED\tAFTER_EDIT")
	for i, e := range events {
		if e.Type != "model" || e.Error != "" {
			continue
		}
		u := e.Usage
		mark := ""
		if i+1 < len(events) && events[i+1].Type == "edit" && events[i+1].Outcome == "adopted" {
			mark = "edit"
		}
		fmt.Fprintf(tw, "%d\t%d\t%.0f%%\t%s\n", e.Turn, u.In+u.CacheRead+u.CacheWrite+u.Out, 100*u.CacheReadShare(), mark)
	}
	return tw.Flush()
}

func intCell(v *int) string {
	if v == nil {
		return ""
	}
	return strconv.Itoa(*v)
}

func int64Cell(v *int64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatInt(*v, 10)
}

func secCell(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'f', 1, 64)
}

// toolNames are the tools whose commands are counted. A subcommand of
// studio-agent counts under its own name: "studio-agent edit".
var toolNames = []string{"gorefactor", "tsrefactor", "redline", "gh"}

var selfSubs = []string{"edit", "sub", "ask", "search", "decide"}

// ToolNames lists the known tools a command runs, one entry per use. A tool
// is the first word of a command, where commands are split at ; & | ( ) { } a
// backquote or a newline outside quotes. Quoted text and heredoc bodies are
// skipped; a leading path, VAR=value words, shell keywords (do, then, ...) and
// wrappers (sudo, xargs, time, ...) with their flags are ignored. The event
// log keeps a command's first 200 bytes, so a use later in a long command is missed.
func ToolNames(command string) []string {
	var out []string
	for _, f := range shellCommands(command) {
		for len(f) > 0 && strings.Contains(f[0], "=") && !strings.HasPrefix(f[0], "-") {
			f = f[1:]
		}
		for len(f) > 0 && slices.Contains(wrapperWords, f[0]) {
			f = f[1:]
			for len(f) > 0 && strings.HasPrefix(f[0], "-") {
				f = f[1:]
			}
		}
		if len(f) == 0 {
			continue
		}
		name := filepath.Base(f[0])
		if name == "studio-agent" {
			if len(f) > 1 && slices.Contains(selfSubs, f[1]) {
				out = append(out, name+" "+f[1])
			}
			continue
		}
		if slices.Contains(toolNames, name) {
			out = append(out, name)
		}
	}
	return out
}

// wrapperWords start a command without being the tool: shell keywords and
// commands that run their argument.
var wrapperWords = []string{"do", "then", "else", "elif", "if", "while", "until", "!",
	"time", "sudo", "xargs", "env", "exec", "nohup", "command", "nice"}

// shellCommands splits a shell command line into commands of words. It
// understands single and double quotes, backslashes and heredocs well enough
// to not read their text as commands; it does not expand anything.
func shellCommands(s string) [][]string {
	var cmds [][]string
	var cur []string
	var word strings.Builder
	inWord := false
	var pending []string // heredoc delimiters waiting for the next newline
	endWord := func() {
		if inWord {
			cur = append(cur, word.String())
			word.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		if len(cur) > 0 {
			cmds = append(cmds, cur)
			cur = nil
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && s[i+1] == '\n':
			i++ // line continuation
		case c == '\\' && i+1 < len(s):
			i++
			word.WriteByte(s[i])
			inWord = true
		case c == '\'' || c == '"':
			inWord = true
			j := i + 1
			for j < len(s) && s[j] != c {
				if c == '"' && s[j] == '\\' {
					j++
				}
				j++
			}
			if j > len(s) {
				j = len(s)
			}
			word.WriteString(s[i+1 : j])
			i = j
		case c == '\n':
			endCmd()
			for _, d := range pending {
				i = skipHeredoc(s, i+1, d) - 1
			}
			pending = nil
		case c == '<' && strings.HasPrefix(s[i:], "<<<"):
			endWord() // here-string: its operand is an ordinary word
			i += 2
		case c == '<' && i+1 < len(s) && s[i+1] == '<':
			endWord()
			i += 2
			if i < len(s) && s[i] == '-' {
				i++
			}
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			var d strings.Builder
			for ; i < len(s) && !strings.ContainsRune(" \t\n;&|()<>", rune(s[i])); i++ {
				if s[i] != '\'' && s[i] != '"' && s[i] != '\\' {
					d.WriteByte(s[i])
				}
			}
			i--
			pending = append(pending, d.String())
		case strings.ContainsRune(";&|(){}`", rune(c)):
			endCmd()
		case c == ' ' || c == '\t':
			endWord()
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	endCmd()
	return cmds
}

// skipHeredoc returns the index after the heredoc body that starts at i and
// ends at a line equal to delim (leading tabs allowed), or len(s).
func skipHeredoc(s string, i int, delim string) int {
	for i < len(s) {
		end := strings.IndexByte(s[i:], '\n')
		line := s[i:]
		next := len(s)
		if end >= 0 {
			line = s[i : i+end]
			next = i + end + 1
		}
		if strings.TrimLeft(line, "\t") == delim {
			return next
		}
		i = next
	}
	return len(s)
}

func toolUseText(m map[string]int) string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = fmt.Sprintf("%s %d", n, m[n])
	}
	return strings.Join(parts, ", ")
}
