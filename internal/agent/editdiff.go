package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/chrisophus/studio-agent/internal/llm"
)

// editDiff counts what an edit of transcript.json removed. It holds numbers
// only, never the removed content.
type editDiff struct {
	removed, shortened, added int
	// Tool results, assistant text and user text that were removed or
	// shortened: how many, and how many bytes they lost.
	results, resultBytes     int
	assistant, assistantByte int
	user, userBytes          int
	image                    bool
	// resultIDs are the calls whose result was removed or shortened.
	resultIDs []string
}

type resultInfo struct {
	id string
	n  int
}

// msgInfo is the part of a message that an edit can remove. It reads the
// Anthropic, chat completions and Responses formats.
type msgInfo struct {
	role    string
	results []resultInfo
	text    int
	images  int
	raw     int
}

func textLen(raw json.RawMessage) int {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return len(s)
	}
	var parts []struct {
		Text string `json:"text"`
	}
	n := 0
	if json.Unmarshal(raw, &parts) == nil {
		for _, p := range parts {
			n += len(p.Text)
		}
	}
	return n
}

func inspect(m json.RawMessage) msgInfo {
	// The canonical size does not depend on how the writer escaped strings.
	info := msgInfo{raw: len(canonicalJSON(m))}
	var msg struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCallID string          `json:"tool_call_id"`
	}
	if json.Unmarshal(m, &msg) != nil {
		return info
	}
	info.role = msg.Role
	if msg.Role == "tool" {
		info.results = append(info.results, resultInfo{msg.ToolCallID, textLen(msg.Content)})
		return info
	}
	var s string
	if json.Unmarshal(msg.Content, &s) == nil {
		info.text = len(s)
		return info
	}
	var blocks []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return info
	}
	for _, b := range blocks {
		switch b.Type {
		case "text", "input_text":
			// The turn footer is the framework's, not the user's text.
			if !strings.HasPrefix(b.Text, footerMark) {
				info.text += len(b.Text)
			}
		case "tool_result":
			info.results = append(info.results, resultInfo{b.ToolUseID, textLen(b.Content)})
		case "image", "image_url", "input_image":
			info.images++
		}
	}
	return info
}

func (i msgInfo) resultN(id string) (int, bool) {
	for _, r := range i.results {
		if r.id == id {
			return r.n, true
		}
	}
	return 0, false
}

func sharesResult(a, b msgInfo) bool {
	if len(a.results) == 0 && len(b.results) == 0 {
		return true
	}
	for _, r := range a.results {
		if _, ok := b.resultN(r.id); ok {
			return true
		}
	}
	return false
}

// diffMessages compares the conversation before an edit with after it.
func diffMessages(before, after []json.RawMessage) editDiff {
	var d editDiff
	lo := 0
	for lo < len(before) && lo < len(after) && sameJSON(before[lo], after[lo]) {
		lo++
	}
	hiB, hiA := len(before), len(after)
	for hiB > lo && hiA > lo && sameJSON(before[hiB-1], after[hiA-1]) {
		hiB--
		hiA--
	}
	// Messages that only moved are not changes.
	left := map[string]int{}
	for _, m := range after[lo:hiA] {
		left[canonicalJSON(m)]++
	}
	var bs, as []msgInfo
	for _, m := range before[lo:hiB] {
		if k := canonicalJSON(m); left[k] > 0 {
			left[k]--
			continue
		}
		bs = append(bs, inspect(m))
	}
	seen := map[string]int{}
	for _, m := range before[lo:hiB] {
		seen[canonicalJSON(m)]++
	}
	for _, m := range after[lo:hiA] {
		if k := canonicalJSON(m); seen[k] > 0 {
			seen[k]--
			continue
		}
		as = append(as, inspect(m))
	}
	used := make([]bool, len(as))
	ptr := 0
	for _, b := range bs {
		match := -1
		for j := ptr; j < len(as); j++ {
			if !used[j] && as[j].role == b.role && sharesResult(b, as[j]) {
				match = j
				break
			}
		}
		var a msgInfo
		if match < 0 {
			d.removed++
		} else {
			used[match], ptr = true, match+1
			a = as[match]
			if a.raw >= b.raw {
				continue
			}
			d.shortened++
		}
		for _, r := range b.results {
			n, ok := a.resultN(r.id)
			if !ok || n < r.n {
				d.results++
				d.resultBytes += r.n - n
				d.resultIDs = append(d.resultIDs, r.id)
			}
		}
		if lost := b.text - a.text; lost > 0 {
			switch b.role {
			case "assistant":
				d.assistant++
				d.assistantByte += lost
			case "user":
				d.user++
				d.userBytes += lost
			}
		}
		if b.images > a.images {
			d.image = true
		}
	}
	for j := range as {
		if !used[j] {
			d.added++
		}
	}
	return d
}

// commandsOf maps a call's id to its command, for the calls in messages.
func (s *Session) commandsOf(messages []json.RawMessage) map[string]string {
	cmds := map[string]string{}
	for _, p := range s.client.History(messages) {
		if p.Kind == llm.PartCall {
			cmds[p.Call.ID] = p.Call.Command
		}
	}
	return cmds
}

// The watch file, watch.json in the session directory, holds a hash of each
// command whose result an adopted edit removed or shortened, and the turn of
// the edit, so a later identical command can be noticed as a re-read.
const watchFile = "watch.json"

func commandHash(command string) string {
	h := sha256.Sum256([]byte(command))
	return hex.EncodeToString(h[:])
}

func (s *Session) readWatch() map[string]int {
	w := map[string]int{}
	if data, err := readFileIn(s.Dir, watchFile); err == nil {
		_ = json.Unmarshal(data, &w)
	}
	return w
}

func (s *Session) writeWatch(w map[string]int) {
	if data, err := json.Marshal(w); err == nil {
		_ = writeFile(filepath.Join(s.Dir, watchFile), data)
	}
}

// watchEdit starts watching the commands behind an adopted edit's removed
// results.
func (s *Session) watchEdit(commands []string) {
	if len(commands) == 0 {
		return
	}
	w := s.readWatch()
	for _, c := range commands {
		w[commandHash(c)] = s.Meta.Turn
	}
	s.writeWatch(w)
}

// noteRereads records a reread event for each command that repeats one whose
// result an adopted edit removed. Each removal is reported once.
func (s *Session) noteRereads(calls []llm.ToolCall, exits []*int) {
	w := s.readWatch()
	if len(w) == 0 {
		return
	}
	changed := false
	for i, c := range calls {
		if exits[i] == nil {
			continue
		}
		h := commandHash(c.Command)
		if turn, ok := w[h]; ok {
			s.event("reread", map[string]any{"turn": s.Meta.Turn, "calls_since_edit": s.Meta.Turn - turn})
			delete(w, h)
			changed = true
		}
	}
	if changed {
		s.writeWatch(w)
	}
}

// LabelKeys are the keys of session/new's _meta that are kept as labels.
var LabelKeys = []string{"ticket", "sandbox", "project", "repo", "pullRequest", "requester"}

// MaxLabel is the longest label value, in characters.
const MaxLabel = 200

// validLabel holds a label value to at most MaxLabel characters, none of
// them a control character, which would break the rows of stats's table.
func validLabel(v string) bool {
	return utf8.RuneCountInString(v) <= MaxLabel && !strings.ContainsFunc(v, unicode.IsControl)
}

// LabelsFromMeta picks the labels out of a _meta object: each key of
// LabelKeys that is a string validLabel accepts.
func LabelsFromMeta(meta map[string]json.RawMessage) map[string]string {
	var labels map[string]string
	for _, k := range LabelKeys {
		var v string
		if raw, ok := meta[k]; ok && json.Unmarshal(raw, &v) == nil && validLabel(v) {
			if labels == nil {
				labels = map[string]string{}
			}
			labels[k] = v
		}
	}
	return labels
}

// ParseLabels reads `key=value` arguments. Unlike _meta, a bad one is an
// error, since a person typed it.
func ParseLabels(args []string) (map[string]string, error) {
	var labels map[string]string
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || !slices.Contains(LabelKeys, k) {
			return nil, fmt.Errorf("-label %q: want key=value with key one of %s", a, strings.Join(LabelKeys, ", "))
		}
		if !validLabel(v) {
			return nil, fmt.Errorf("-label %s: the value is longer than %d characters or holds a control character", k, MaxLabel)
		}
		if labels == nil {
			labels = map[string]string{}
		}
		labels[k] = v
	}
	return labels, nil
}

// estimateTokens estimates the tokens of added, at the rate of tokens per
// byte of the conversation the model call that reported context had read:
// the messages and the reply. The model API counts no message on its own.
func estimateTokens(messages []json.RawMessage, reply json.RawMessage, context int64, added []json.RawMessage) int64 {
	n := len(reply)
	for _, m := range messages {
		n += len(m)
	}
	a := 0
	for _, m := range added {
		a += len(m)
	}
	if n == 0 {
		return 0
	}
	return int64(float64(a) * float64(context) / float64(n))
}
