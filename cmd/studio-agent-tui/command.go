package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// rawCommand is the command a tool call was started with, from its raw
// input ("" when the input has none). The title is only the first line of it.
func rawCommand(raw json.RawMessage) string {
	var in struct {
		Command string `json:"command"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Command)
}

// scriptStart matches a first line that only starts a script: a heredoc, or
// an interpreter reading its program from stdin or an argument.
var scriptStart = regexp.MustCompile(`<<|\b(python3?|node|ruby|perl)\s+(-\S+\s+)*-(\s|$)|\b(ba|z)?sh\s+-[sc]\b`)

// bodyLine is the first line of a script that says what it does: not blank,
// a comment, an import or the heredoc's end. "" when there is none.
func bodyLine(lines []string) string {
	for _, l := range lines {
		l = strings.TrimSpace(l)
		switch {
		case l == "", strings.HasPrefix(l, "#"), strings.HasPrefix(l, "//"):
		case strings.HasPrefix(l, "import "), strings.HasPrefix(l, "from ") && strings.Contains(l, " import "):
		case strings.HasPrefix(l, "set -"), l == "E", l == "EOF":
		default:
			return l
		}
	}
	return ""
}

// collapsedCommand is the one line a multi-line command shows: the title,
// with the first line of the body when the first line only starts a script,
// and the number of lines. A one-line command is its title.
func collapsedCommand(title, command string) string {
	lines := strings.Split(command, "\n")
	if len(lines) < 2 {
		return title
	}
	out := title
	if !strings.HasSuffix(out, " …") {
		out += " …"
	}
	if scriptStart.MatchString(lines[0]) {
		if b := bodyLine(lines[1:]); b != "" {
			if r := []rune(b); len(r) > 60 {
				b = string(r[:60]) + "…"
			}
			out += " " + b
		}
	}
	return out + fmt.Sprintf(" (%d lines)", len(lines))
}
