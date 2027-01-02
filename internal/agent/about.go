package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/version"
)

// about answers `studio-agent about`: what this agent is and can do, from the
// running session, not from memory. Sessions showed the model answering
// questions about itself wrongly: that it could run one command at a time,
// that it had no MCP client, that a folder the sandbox hid did not exist. The
// facts are here, on demand, so the system prompt stays as it is.
func (s *Session) about() string {
	var b strings.Builder
	self := selfName()
	v := version.Get()
	fmt.Fprintf(&b, "studio-agent %s (commit %s): a coding agent. Source and docs: https://github.com/chrisophus/studio-agent (README.md, docs/design.md).\n", v.Version, v.Commit)
	mode := s.Meta.Mode
	if mode == "" {
		mode = ModeTask
	}
	fmt.Fprintf(&b, "Session %s in %s; mode %s.\n\n", s.Meta.ID, s.Meta.Cwd, mode)

	b.WriteString("How it works\n")
	b.WriteString("- One loop: the model's reply is run, each bash call in it at the same time (up to " + fmt.Sprint(s.maxParallel()) + " at once), and the results are appended. The only tool is bash; everything else is a command.\n")
	fmt.Fprintf(&b, "- The conversation is $%s/transcript.json; the model may edit it to trim or reorganize its own context. Each command's full output stays in $%s/out, and the conversation before each transcript edit or compaction in $%s/edits (NNNN.json for a transcript edit, NNNN-compactN.json for a compaction, NNNN-handoffN.json for a move to a model on another API; each with a .api file that names its wire format): search them before re-reading or re-running something.\n", SessionEnv, SessionEnv, SessionEnv)
	if s.Meta.Previous != "" {
		fmt.Fprintf(&b, "- This session continues the earlier one in $%s (%s); its conversation was not carried over and is there to read from.\n", PreviousEnv, s.Meta.Previous)
	}
	if s.client != nil {
		fmt.Fprintf(&b, "- Context limit %d tokens; a [harness] note warns before it and the session compacts near it.\n", s.contextLimit())
	}
	fmt.Fprintf(&b, "- A command times out after %ds unless the call gives its own timeout.\n", s.cfg.DefaultTimeoutS)

	b.WriteString("\nModels\n")
	names := make([]string, 0, len(s.cfg.Tiers))
	for n := range s.cfg.Tiers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		m := s.cfg.Tiers[n]
		mark := ""
		if n == s.Meta.Tier {
			mark = " (runs this session)"
		}
		fmt.Fprintf(&b, "- %s: %s%s\n", n, m.Model, mark)
	}
	if d := s.cfg.Decision; d != nil {
		fmt.Fprintf(&b, "- decision model: %s. Fast and cheap yes/no judgments: the tier for auto, the finish checks, destructive-command checks, reading background jobs' output, and `%s decide`.\n", d.Model, self)
	} else {
		b.WriteString("- no decision model is configured.\n")
	}

	b.WriteString("\nCommands (run them from bash)\n")
	if len(s.cfg.Tiers) > 0 {
		fmt.Fprintf(&b, "- %s ask / sub: one reply from another model; a separate agent for a sub-task.\n", self)
	}
	if SearchTier(s.cfg) != "" {
		fmt.Fprintf(&b, "- %s search: web search.\n", self)
	}
	fmt.Fprintf(&b, "- %s sessions|send: list this session's parent, forks and sub-agents, and message one. A message to a session in a turn is queued as a steer; to an idle one it starts a turn. It prints the reply, or with -nowait returns at once and the reply arrives later as a message. The receiver sees \"[from session <id>]\".\n", self)
	fmt.Fprintf(&b, "- %s job start|list|stop|wait: background jobs (servers, long builds, test runs) that outlive the command that starts them. A decision model reads their output and the agent is told when one is ready, fails, waits for input, or exits.\n", self)
	if findBrowser(commandPath()) != "" {
		fmt.Fprintf(&b, "- %s browser: a headless Chromium for the session; agent-browser uses it.\n", self)
	}
	if len(s.mcpServers) > 0 {
		var ms []string
		for _, m := range s.mcpServers {
			ms = append(ms, m.Name)
		}
		fmt.Fprintf(&b, "- %s mcp list|call: MCP client for this session's servers: %s.\n", self, strings.Join(ms, ", "))
	} else {
		fmt.Fprintf(&b, "- %s mcp list|call: MCP client; no servers are configured for this session (add \"mcp\" to %s, or the ACP client passes them).\n", self, config.Path())
	}
	fmt.Fprintf(&b, "- %s edit: replace an exact block of text in a file.\n", self)
	var tools []string
	for _, t := range knownTools {
		if onPath(t.name, commandPath()) {
			tools = append(tools, t.name)
		}
	}
	if onPath("gorefactor", commandPath()) {
		tools = append(tools, "gorefactor")
	}
	if len(tools) > 0 {
		fmt.Fprintf(&b, "- Also installed: %s.\n", strings.Join(tools, ", "))
	}
	if s.EndsWithTurn {
		b.WriteString("- A job lasts as long as this agent process, which ends with this turn (`studio-agent run`), and its jobs with it; `job wait` gets news at once.\n")
	} else {
		b.WriteString("- A job lasts as long as this agent process. Some drivers (`studio-agent run`, Sandbox Studio) start the process for one turn and end it, and its jobs, when the turn ends; others (studio-agent-tui, the web client, an editor such as Zed) keep it between prompts, and a job's news starts a turn of its own when no prompt is running. `job wait` gets news at once, but holds the turn until then. A person in studio-agent-tui can quit and keep the agent running (k): the turn and its jobs then go on with no one attached (a permission question is refused), until nothing has run for 10 minutes.\n")
	}

	b.WriteString("\nWhere commands run\n")
	if sb := currentSandbox(); sb != nil {
		home, _ := os.UserHomeDir()
		b.WriteString("- In a bubblewrap sandbox, a new one per command: anything a command starts ends with it (use `job start` or `browser` for what must last).\n")
		fmt.Fprintf(&b, "- Writable: the working directory %s, its git directory when it is a git worktree, this session's directory%s. Git's config and hooks are read-only.\n", s.Meta.Cwd, listOr(sb.RW, ", and "))
		fmt.Fprintf(&b, "- The system is read-only. The home directory %s is empty in the box: files under it, other projects and credentials there (gh's login, ssh keys, cloud configs) cannot be seen%s. A path that exists on the host can therefore be missing here; that is the sandbox, not the disk.\n", home, listOr(sb.RO, "; readable anyway: "))
		if len(sb.Hide) > 0 {
			fmt.Fprintf(&b, "- Hidden (show empty): %s.\n", strings.Join(sb.Hide, ", "))
		}
		b.WriteString("- The network is the host's. Whoever started the agent can widen the box with --sandbox-ro <dir> or --sandbox-rw <dir>.\n")
	} else {
		b.WriteString("- Directly on the host, as the user who started the agent, with that user's files and credentials.\n")
	}
	if on, model := s.Confirming(); on {
		how := "a list of patterns"
		if model {
			how = "the decision model"
		}
		fmt.Fprintf(&b, "- A command that looks destructive (judged by %s) is put to the person before it runs", how)
		if model {
			b.WriteString(", unless the decision model judges, from the conversation, that they need not be asked")
		}
		b.WriteString(".\n")
	}
	if len(s.Meta.Instructions) > 0 {
		var ps []string
		for _, f := range s.Meta.Instructions {
			ps = append(ps, filepath.Base(filepath.Dir(f.Path))+"/"+filepath.Base(f.Path))
		}
		fmt.Fprintf(&b, "- Instruction files in the system prompt: %s.\n", strings.Join(ps, ", "))
	}
	if sk := s.Skills(); len(sk) > 0 {
		b.WriteString("\nSkills\n")
		for _, k := range sk {
			flag := ""
			if k.Manual {
				flag = " [manual only]"
			}
			fmt.Fprintf(&b, "- %s%s: %s (%s)\n", k.Name, flag, CutBytes(k.Description, maxSkillDescription), k.Path)
		}
	}
	return b.String()
}

func listOr(dirs []string, lead string) string {
	if len(dirs) == 0 {
		return ""
	}
	return lead + strings.Join(dirs, ", ")
}

func (s *Session) maxParallel() int {
	if s.cfg.MaxParallel > 0 {
		return s.cfg.MaxParallel
	}
	return 8
}
