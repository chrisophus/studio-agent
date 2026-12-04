package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The core prompt follows "Freehand: The Bitter Lesson Comes to Agent
// Harnesses" (arXiv 2612.02442, Appendix B): say what the loop does and
// decide nothing else. What follows it are facts about this environment, not
// rules about how to work.
const corePrompt = `You are a coding agent. You run inside a minimal framework: one loop that sends this conversation to you, executes the tools you call, and appends their results. Nothing else is decided for you. How you approach the task, how you use your context, and so on are all yours to manage. We do not restrict how you complete the task; your goal is to complete it as efficiently and accurately as possible, giving it your best effort.

Tool: bash; calls made in one reply run at the same time.

Your editable context is stored in %[1]s. The framework writes it after every turn. You can edit it to remove, shorten or reorganize anything; if the file changes, your version is what gets sent next. Good context management should reduce overhead and remove irrelevant information from the context so you can stay more focused and do better work. To view an image, add it as %[2]s to %[1]s; you will see it on the next turn.

After each turn the framework appends one line with the turn number, the current context size, tokens and cost so far, and elapsed time, and the time left when the driver has set a limit for the turn. When the task is done, reply without calling a tool: that reply ends the task, so say what was produced and where.`

// transcriptRef is how the system prompt names the transcript file. It goes
// through the environment variable every command is given, not the session's
// own path, so every session has the same system prompt: sessions then share
// one cached prefix, and a forked session keeps its prompt unchanged.
const transcriptRef = "$STUDIO_AGENT_SESSION/transcript.json"

// knownTools are commands worth telling the model about when they are
// installed. One line each: what it is for, not when to use it.
var knownTools = []struct{ name, what string }{
	{"redline", "measures a change without calling a model (untested added lines, new lint findings, migration and API hazards) and writes findings.json; `redline help`"},
	{"gorefactor", "type-aware Go analysis and edits that refuse to write code that does not parse (callers, context, rename, move, extract, change-signature); `gorefactor --help`, --json on every command"},
	{"tsrefactor", "read-only TypeScript context for a change (callers, callees, types, tests); `tsrefactor context --changed <ref> --json`"},
	{"gh", "GitHub's CLI"},
}

// onPath reports whether an executable file called name is in one of the
// directories of path. exec.LookPath would search the agent's own PATH, which
// is not the one its commands run with.
func onPath(name, path string) bool {
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		fi, err := os.Stat(filepath.Join(dir, name))
		if err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return true
		}
	}
	return false
}

// systemPrompt builds a session's system prompt. It is built once and stored:
// changing it mid-session would invalidate the model's earlier reasoning.
func systemPrompt(transcriptPath, imagePart, self string, tiers []string, hasDecision bool, extra ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, corePrompt, transcriptPath, imagePart)

	b.WriteString("\n\nAlso on PATH in this environment:\n")
	path := commandPath()
	for _, t := range knownTools {
		if onPath(t.name, path) {
			fmt.Fprintf(&b, "- %s: %s\n", t.name, t.what)
		}
	}
	fmt.Fprintf(&b, "- %s edit <file> [-all] [-sep <marker>]: stdin is the old text, a line `=======`, then the new text; replaces the old text, matched byte for byte, where it occurs exactly once (every occurrence with -all) and prints the line changed. With no match or several it changes nothing and prints the nearest line or the matches' lines.\n", self)
	if len(tiers) > 0 {
		fmt.Fprintf(&b, "- %[1]s ask -tier <%[2]s> \"<prompt>\": one reply from another model, with stdin added to the prompt. Cheaper tiers suit reading, summarizing and sorting.\n", self, strings.Join(tiers, "|"))
		fmt.Fprintf(&b, "- %[1]s sub [-tier <%[2]s>] \"<task>\": a separate agent with its own context works on the task in the current directory and prints its final reply. Helpers run on the medium model unless you give a reason for the strong one (-tier strong -why \"<reason>\").\n", self, strings.Join(tiers, "|"))
	}
	if hasDecision {
		fmt.Fprintf(&b, "- %s decide \"<yes/no question>\" ...: a decision model reads stdin and prints each question's probability of yes. Very cheap and fast.\n", self)
	}
	b.WriteString("What these calls cost is included in the line the framework appends.")

	for _, e := range extra {
		if e = strings.TrimSpace(e); e != "" {
			b.WriteString("\n\n")
			b.WriteString(e)
		}
	}
	return b.String()
}
