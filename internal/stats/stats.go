// Package stats sums up sessions from what they left on disk: meta.json,
// ledger.jsonl and the event log, events.jsonl.
package stats

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	TierP      *float64 `json:"tier_p,omitempty"`
	Prompts    *int     `json:"prompts"`
	ModelCalls *int     `json:"model_calls"`
	Commands   *int     `json:"commands"`
	// Cost is everything spent, helpers included; HelperCost is the
	// helpers' and the decision model's part of it.
	Cost           float64 `json:"cost"`
	HelperCost     float64 `json:"helper_cost"`
	CacheReadShare float64 `json:"cache_read_share"`
	OutTokens      int64   `json:"out_tokens"`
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
	LastStop string `json:"last_stop,omitempty"`
	// Commit is the build that ran the session's last prompt, when the log has it.
	Commit     string    `json:"commit,omitempty"`
	Created    time.Time `json:"created,omitzero"`
	LastActive time.Time `json:"last_active,omitzero"`

	usage llm.Usage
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
	r := Row{ID: m.ID, Dir: dir, Tier: m.Tier, Cost: m.Cost + helpers, HelperCost: helpers,
		CacheReadShare: m.Usage.CacheReadShare(), OutTokens: m.Usage.Out, FinalContext: &final,
		Created: m.Created, usage: m.Usage}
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
	for _, e := range events {
		switch e.Type {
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
				peak = max(peak, e.Usage.In+e.Usage.CacheRead+e.Usage.CacheWrite+e.Usage.Out)
			}
		case "command":
			commands++
			commandS += e.Seconds
		case "edit":
			if e.Outcome == "adopted" {
				edits++
			}
		case "checks":
			for _, a := range e.Answers {
				if a.Flagged {
					flagged++
				}
			}
		}
	}
	r.Prompts, r.ModelCalls, r.Commands = &prompts, &calls, &commands
	r.ModelSeconds, r.CommandSeconds = &modelS, &commandS
	r.PeakContext, r.EditsAdopted, r.ChecksFlagged = &peak, &edits, &flagged
	if n := len(events); n > 0 && events[n-1].Time.After(r.LastActive) {
		r.LastActive = events[n-1].Time
	}
	return r, nil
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
		t.HelperCost += r.HelperCost
		t.OutTokens += r.OutTokens
		t.usage.Add(r.usage)
		addInt(&t.Prompts, r.Prompts)
		addInt(&t.ModelCalls, r.ModelCalls)
		addInt(&t.Commands, r.Commands)
		addInt(&t.EditsAdopted, r.EditsAdopted)
		addInt(&t.ChecksFlagged, r.ChecksFlagged)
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
	fmt.Fprintln(tw, "SESSION\tTIER\tPROMPTS\tCALLS\tCMDS\tCOST\tHELPERS\tCACHED\tOUT\tMODEL_S\tCMD_S\tPEAK_CTX\tCTX\tEDITS\tFLAGGED\tLAST\tCOMMIT")
	rows := append(append([]Row(nil), rep.Sessions...), rep.Totals)
	for i, r := range rows {
		id, tier := r.ID, r.Tier
		if i == len(rows)-1 {
			id = fmt.Sprintf("total (%d)", r.Sessions)
		}
		if r.TierP != nil {
			tier += fmt.Sprintf(" (p=%.2f)", *r.TierP)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t$%.2f\t$%.2f\t%.0f%%\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			id, tier, intCell(r.Prompts), intCell(r.ModelCalls), intCell(r.Commands),
			r.Cost, r.HelperCost, 100*r.CacheReadShare, r.OutTokens,
			secCell(r.ModelSeconds), secCell(r.CommandSeconds), int64Cell(r.PeakContext), int64Cell(r.FinalContext),
			intCell(r.EditsAdopted), intCell(r.ChecksFlagged), r.LastStop, r.Commit)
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
