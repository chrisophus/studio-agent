package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Up and down in an empty or one-row input walk the messages the user sent,
// as in a shell. They are kept in a file so the next run has them too.

const historyMax = 500

// historyState is the model's part that concerns sent-message history.
type historyState struct {
	sent  []string
	pos   int    // index into sent while browsing; len(sent) when not
	draft string // what was typed before browsing began
	file  string
}

// defaultHistoryFile is where history is kept, or "" if there is no config dir.
func defaultHistoryFile() string {
	d, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "studio-agent", "tui-history")
}

// loadHistory reads the file (one JSON string per line); a bad line is skipped.
func (h *historyState) load(file string) {
	h.file = file
	if file == "" {
		return
	}
	f, err := os.Open(file)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var s string
		if json.Unmarshal(sc.Bytes(), &s) == nil && s != "" {
			h.sent = append(h.sent, s)
		}
	}
	h.sent = trimHistory(h.sent)
	h.pos = len(h.sent)
}

func trimHistory(s []string) []string {
	if len(s) > historyMax {
		return s[len(s)-historyMax:]
	}
	return s
}

// add records a sent message (not a repeat of the last) and ends browsing.
func (h *historyState) add(text string) {
	h.pos, h.draft = len(h.sent), ""
	text = strings.TrimSpace(text)
	if text == "" || (len(h.sent) > 0 && h.sent[len(h.sent)-1] == text) {
		h.pos = len(h.sent)
		return
	}
	h.sent = trimHistory(append(h.sent, text))
	h.pos = len(h.sent)
	if h.file == "" {
		return
	}
	if os.MkdirAll(filepath.Dir(h.file), 0o700) != nil {
		return
	}
	f, err := os.OpenFile(h.file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(text)
	f.Write(append(b, '\n'))
}

func (h *historyState) browsing() bool { return h.pos < len(h.sent) }

// recalled says whether the input still holds the history entry being browsed.
func (h *historyState) recalled(value string) bool {
	return h.browsing() && value == h.sent[h.pos]
}

// historyKey handles up and down for history. It says whether it used the key.
func (m *model) historyKey(key string) bool {
	h := &m.hist
	if !h.recalled(m.input.Value()) && (strings.Contains(m.input.Value(), "\n") || m.input.LineInfo().Height > 1) {
		return false
	}
	switch key {
	case "up":
		if len(h.sent) == 0 || h.pos == 0 {
			return len(h.sent) > 0 // at the oldest: keep the key, change nothing
		}
		if !h.browsing() {
			h.pos, h.draft = len(h.sent), m.input.Value()
		}
		h.pos--
		m.input.SetValue(h.sent[h.pos])
	case "down":
		if !h.browsing() {
			return false
		}
		h.pos++
		if h.pos >= len(h.sent) {
			h.pos = len(h.sent)
			m.input.SetValue(h.draft)
		} else {
			m.input.SetValue(h.sent[h.pos])
		}
	default:
		return false
	}
	m.input.CursorEnd()
	m.layout()
	return true
}
