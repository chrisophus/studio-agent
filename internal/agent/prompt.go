package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// The core prompt follows "Freehand: The Bitter Lesson Comes to Agent
// Harnesses" (arXiv 2612.02442, Appendix B): say what the loop does and
// decide nothing else. What follows it are facts about this environment, and
// one paragraph on approach (approachPrompt).
const taskPrompt = `You are a coding agent. You run inside a minimal framework: one loop that sends this conversation to you, executes the tools you call, and appends their results. Near the context limit or between prompts, it may replace older turns with a summary. How you approach the task, how you use your context, and so on are all yours to manage. We do not restrict how you complete the task; your goal is to complete it as efficiently and accurately as possible.`

const interactivePrompt = `You are an agent working with a person, who can see your work and interrupt it. You run inside a minimal framework: one loop that sends this conversation to you, executes the tools you call, and appends their results. Near the context limit or between prompts, it may replace older turns with a summary. How you approach the request and how you use your context are yours to manage. Ask when the request is ambiguous or before something hard to undo; otherwise carry on.`

const contextPrompt = `

Tool: bash; calls made in one reply run at the same time.

Your editable context is stored in %[1]s. The framework writes it after every turn. You can edit it to remove, shorten or reorganize anything; if the file changes, your version is what gets sent next. Good context management should reduce overhead and remove irrelevant information from the context so you can stay more focused and do better work. To view an image, add it as %[2]s to %[1]s; you will see it on the next turn.

`

// The two modes differ in what the framework adds after a command round (see
// modelFooter).
const taskLine = `After each turn the framework appends one line with the turn number, tokens and cost so far, and elapsed time, and the time and the money left when the driver has set a limit for the turn. `
const interactiveLine = `Text that starts with [harness] is the framework's, not the person's. It is added when there is something to tell you, such as news of a background job, or the context, the time or the money nearing its limit. `

// approachPrompt says how to approach five kinds of work. Kept sessions
// showed the agent opening every task the same way: it never showed a bug
// failing before fixing it, never checked a fix the ticket proposed, never
// searched, and never planned, even on tasks cut off at the turn limit. It
// also answered questions about itself from guesses. The model can tell
// which kind of work it has; it had not been asked to work differently.
//
// The sentence on specs comes from the benchmark's spec-to-code task. Without
// it Sonnet 5.5 wrote tests of its own in 4 of 18 runs and passed 13; all 5
// failures accepted a value the spec rejects by name. With it, given as the
// config's instructions, it wrote tests in all 18 and passed all 18.
const approachPrompt = `

How to approach the work: for a reported bug, first show it failing (a test or a command), then show the same check passing after the fix. When you implement a spec, write a test for each rule it states, and run them before you finish. For a proposed fix or design, check that it is right before building it, and say so if it is not. When the work depends on facts outside the repository (APIs, versions, current practice), look them up and say where. For work over many steps or files, keep a plan in $%[1]s/plan.md and update it as you go: it outlasts context trims and restarts. For questions about yourself or this environment, run ` + "`%[2]s about`" + `.`

// previousPrompt is said to a session that continues an earlier one
// (Options.Previous). A driver starts a fresh session for a later round of the
// same work so the round does not pay to send the whole earlier conversation
// again; the earlier one stays on disk to be read from, not carried. It names
// the directory through PreviousEnv, as transcriptRef does, so the prompt is
// the same for every such session.
const previousPrompt = `This session continues an earlier one, which is not in your context. Its directory is $%[1]s: transcript.json is that conversation, out/ holds each command's full output and edits/ the conversation before each of its transcript edits. The request and notes you are given say where the work stands; when you need something they leave out, read just that from the earlier session (grep, or jq on the transcript), not the whole transcript.`

const taskEnd = `When the task is done, reply without calling a tool: that reply ends the task, so say what was produced and where.`

const interactiveEnd = `A reply without a tool call hands the turn back to the person; it does not end anything, so say what you did and what you need from them.`

// Prompt modes. A driver picks one for a session; ModeTask is the default.
const (
	// ModeTask is for a ticket: nobody is there, so the agent works to the end.
	ModeTask = "task"
	// ModeInteractive is for a person at an ACP client who sees and steers the
	// work.
	ModeInteractive = "interactive"
)

// ValidMode reports whether mode is "", "task" or "interactive".
func ValidMode(mode string) bool {
	return mode == "" || mode == ModeTask || mode == ModeInteractive
}

// transcriptRef is how the system prompt names the transcript file. It goes
// through the environment variable every command is given, not the session's
// own path, so every session has the same system prompt: sessions then share
// one cached prefix, and a forked session keeps its prompt unchanged.
const transcriptRef = "$STUDIO_AGENT_SESSION/transcript.json"

// knownTools are commands worth telling the model about when they are
// installed. One line each: what it is for, not when to use it. With the
// studio-agent lines in systemPrompt, the whole list stays under 160 words.
var knownTools = []struct{ name, what string }{
	{"tsrefactor", "read-only TypeScript context for a change (callers, callees, types, tests)"},
	{"redline", "measured evidence about a change (`redline run`)"},
	{"gh", "GitHub's CLI"},
	{"agent-browser", "drive web pages"},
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
func systemPrompt(mode, transcriptPath, imagePart, self string, tiers []string, hasDecision, hasSearch bool, mcp []string, extra ...string) string {
	var b strings.Builder
	head, line, end := taskPrompt, taskLine, taskEnd
	if mode == ModeInteractive {
		head, line, end = interactivePrompt, interactiveLine, interactiveEnd
	}
	b.WriteString(head)
	fmt.Fprintf(&b, contextPrompt, transcriptPath, imagePart)
	b.WriteString(line)
	b.WriteString(end)

	b.WriteString("\n\nAlso on PATH in this environment:\n")
	path := commandPath()
	for _, t := range knownTools {
		if onPath(t.name, path) {
			fmt.Fprintf(&b, "- %s: %s\n", t.name, t.what)
		}
	}
	fmt.Fprintf(&b, "- %s job start [-watch \"<what, in words>\"] -- <cmd> / job wait / job stop <id>: background jobs that outlast the command, maybe not your turn; you hear when one is ready, fails, waits or exits.\n", self)
	fmt.Fprintf(&b, "- %s edit <file> [-all] [-sep <marker>]: replace one exact block of text; for a small change to one file. Stdin: old, a line `=======`, new; old must occur once (-all: each).\n", self)
	if len(tiers) > 0 {
		fmt.Fprintf(&b, "- %[1]s ask -tier <%[2]s> \"<prompt>\": one reply from another model; stdin is added.\n", self, strings.Join(tiers, "|"))
		fmt.Fprintf(&b, "- %[1]s sub [-nowait] [-tier <%[2]s>] \"<task>\": another agent does it, -nowait as a job. Medium unless -tier strong -why \"<reason>\".\n", self, strings.Join(tiers, "|"))
	}
	fmt.Fprintf(&b, "- %[1]s sessions / send [-nowait] <n|id> \"<msg>\": message your forks and sub-agents; replies come back.\n", self)
	if hasSearch {
		fmt.Fprintf(&b, "- %s search [-n 5] \"<query>\": web search: title, URL, summary.\n", self)
	}
	if hasDecision {
		fmt.Fprintf(&b, "- %s decide \"<yes/no question>\" ...: probability of yes per question, about stdin.\n", self)
	}
	if len(mcp) > 0 {
		fmt.Fprintf(&b, "- %[1]s mcp list [server] / mcp call <server> <tool> '<json>': tools of MCP servers (%[2]s); list shows each tool's input schema.\n", self, strings.Join(mcp, ", "))
	}
	b.WriteString("What these calls cost is included in the line the framework appends.")
	fmt.Fprintf(&b, approachPrompt, SessionEnv, self)

	for _, e := range extra {
		if e = strings.TrimSpace(e); e != "" {
			b.WriteString("\n\n")
			b.WriteString(e)
		}
	}
	return b.String()
}
