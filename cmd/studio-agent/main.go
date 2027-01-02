// studio-agent is a coding agent meant to be driven by another program.
//
//	studio-agent acp                      speak the Agent Client Protocol on stdin/stdout
//	studio-agent attach <session>         acp, attached to the agent still running the session if there is one
//	studio-agent share [session]          an agent several clients use together, over a numbered log of its messages
//	studio-agent share-acp [session]      acp, on an agent shared with other clients (the terminal app)
//	studio-agent stop <session>           end the agent still running the session
//	studio-agent run [-C dir] "<task>"    run one task and print the final reply
//	studio-agent ask -tier T "<prompt>"   one reply from a model (stdin is added to the prompt)
//	studio-agent sub -tier T "<task>"     a separate agent works on a task and prints its reply
//	studio-agent send <n|id> "<message>"  message a fork, sub-agent or parent session of this one (see sessions)
//	studio-agent decide "<question>" ...  a decision model's probability of yes for each question
//	studio-agent version [-json]          which build is running
//	studio-agent stats [-json] [dir ...]  where sessions spent their time and money
//	studio-agent edit <file> [-all]       replace an exact text in a file (old, =======, new on stdin)
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/chrisophus/studio-agent/internal/acpserver"
	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/stats"
	"github.com/chrisophus/studio-agent/internal/version"
	"github.com/mattn/go-isatty"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "acp":
		protectMemory()
		err = cmdACP(ctx, args)
	case "attach":
		protectMemory()
		err = cmdAttach(ctx, args)
	case "share":
		protectMemory()
		err = cmdShare(ctx, args)
	case "share-acp":
		protectMemory()
		err = cmdShareACP(ctx, args)
	case "stop":
		err = cmdStop(args)
	case "run":
		protectMemory()
		err = cmdRun(ctx, args)
	case "ask":
		err = cmdAsk(ctx, args)
	case "search":
		err = cmdSearch(ctx, args)
	case "sub":
		err = cmdSub(ctx, args)
	case "decide":
		err = cmdDecide(ctx, args)
	case "mcp":
		err = cmdMCP(ctx, args)
	case "browser":
		if len(args) > 0 {
			err = errors.New("usage: studio-agent browser")
		} else {
			err = helper(ctx, agent.HelperRequest{Kind: "browser"})
		}
	case "job":
		err = cmdJob(ctx, args)
	case "send":
		err = cmdSend(ctx, args)
	case "sessions":
		if len(args) > 0 {
			err = errors.New("usage: studio-agent sessions")
		} else {
			err = helper(ctx, agent.HelperRequest{Kind: "sessions"})
		}
	case "about":
		if len(args) > 0 {
			err = errors.New("usage: studio-agent about")
		} else {
			err = helper(ctx, agent.HelperRequest{Kind: "about"})
		}
	case "stats":
		err = cmdStats(args)
	case "version":
		err = version.Command("studio-agent", args, os.Stdout)
	case "edit":
		os.Exit(cmdEdit(args, os.Stdin, os.Stdout, os.Stderr))
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "studio-agent: unknown command %q\n", cmd)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "studio-agent:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `studio-agent: a coding agent driven by another program

  studio-agent acp [--sandbox [--sandbox-rw dir] [--sandbox-ro dir] [--sandbox-hide path]]
                                          speak the Agent Client Protocol on stdin/stdout
                                          (--sandbox: commands run inside bubblewrap; also on run)
  studio-agent attach <session> [acp flags]
                                          acp on stdin/stdout, attached to the agent kept
                                          running for the session, if there is one
  studio-agent share [session] [acp flags]
                                          an agent several clients use together: each reads
                                          a numbered log of its ACP messages on stdout and
                                          sends through it on stdin (not ACP itself)
  studio-agent share-acp [session] [acp flags]
                                          acp on stdin/stdout, on an agent that other clients
                                          share (share's): joins the agent kept for the session
                                          or is one; what the terminal app uses
  studio-agent stop <session>             end the agent kept running for the session
  studio-agent run [-C dir] [-tier T] [-resume dir] [-json] [-label key=value ...] "<task>"
                                          run one task and print the final reply
  studio-agent ask -tier T [-system S] "<prompt>"
                                          one reply from a model; stdin is added to the prompt
  studio-agent search [-n 5] "<query>"    search the web: title, URL and a summary per result
  studio-agent sub [-nowait] [-tier T [-why R]] "<task>"
                                          a separate agent works on a task and prints its reply;
                                          -nowait runs it as a background job
  studio-agent decide "<question>" ...    a decision model reads stdin and prints each
                                          question's probability of yes
  studio-agent mcp list [server]          the tools of the session's MCP servers, with schemas
  studio-agent mcp call <server> <tool> '<json>'
                                          call an MCP tool and print its result
  studio-agent mcp login <server>         sign in to an HTTP MCP server (OAuth); logout forgets
                                          the tokens. For a person, not the model
  studio-agent browser                    start the session's headless Chromium (it lasts the
                                          session) and print its DevTools address
  studio-agent job start [-name N] [-watch "<what to be told about>"] -- <command>
                                          run a command in the background for the session; a
                                          decision model reads its output and the agent is told
                                          when it is ready, fails, waits for input or exits
  studio-agent job list | job stop <id> | job wait [id] [-timeout 600]
                                          (wait returns when a job has news, or at the timeout)
  studio-agent sessions                   the parent, forks and sub-agents of this session that
                                          it can send to, and whether each is busy
  studio-agent send [-nowait] <n|id> "<message>"
                                          message one of them (stdin is added): queued as a
                                          steer if it is in a turn, else it starts one; prints
                                          its reply (-nowait: the reply arrives later)
  studio-agent about                      what this agent is, its models, commands and sandbox
  studio-agent version [-json]
  studio-agent stats [-json] [-since 24h] [-autosub] [dir ...]
                                          (-autosub: what long prompts would cost handed to a cheap sub)
                                          (-curve <session>: context size of each model call)
                                          one row per session: prompts, calls, cost, time;
                                          dir is a session or a directory of sessions
  studio-agent edit <file> [-all] [-sep M]
                                          stdin is the old text, a line "=======", then the
                                          new text; the old text must occur exactly once
                                          (with -all, at least once) and is replaced

Models are set in `+config.Path()+` (or $STUDIO_AGENT_CONFIG).
`)
}

// sandboxFlags registers --sandbox, --sandbox-rw and --sandbox-ro on fs and
// returns what turns them on once fs is parsed.
func sandboxFlags(fs *flag.FlagSet) func() error {
	on := fs.Bool("sandbox", false, "run each command the model runs inside bubblewrap (Linux): the system read-only, an empty home, only the working directory and the agent's state writable")
	var rw, ro, hide stringList
	fs.Var(&hide, "sandbox-hide", "with --sandbox, a path commands cannot read: a directory shows empty, a file shows empty (repeatable)")
	fs.Var(&rw, "sandbox-rw", "with --sandbox, a directory commands may also write (repeatable)")
	fs.Var(&ro, "sandbox-ro", "with --sandbox, a directory commands may read though it is under home (repeatable)")
	return func() error {
		if !*on {
			if len(rw)+len(ro)+len(hide) > 0 {
				return fmt.Errorf("--sandbox-rw, --sandbox-ro and --sandbox-hide need --sandbox")
			}
			return nil
		}
		return agent.EnableSandbox(agent.Sandbox{RW: rw, RO: ro, Hide: hide})
	}
}

func cmdACP(ctx context.Context, args []string) error {
	cfg, err := acpConfig(args)
	if err != nil {
		return err
	}
	return acpserver.Serve(ctx, cfg, os.Stdin, os.Stdout)
}

// acpConfig takes the acp flags and loads the settings an agent serves with.
func acpConfig(args []string) (*config.Config, error) {
	fs := flag.NewFlagSet("acp", flag.ExitOnError)
	enable := sandboxFlags(fs)
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("acp takes no arguments, got %q", fs.Arg(0))
	}
	if err := enable(); err != nil {
		return nil, err
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	acpserver.OnDetach = keepProcess
	return cfg, nil
}

// taskText joins the arguments, or reads stdin when there are none or "-".
func taskText(args []string) (string, error) {
	if len(args) == 0 || (len(args) == 1 && args[0] == "-") {
		b, err := io.ReadAll(os.Stdin)
		return string(b), err
	}
	return strings.Join(args, " "), nil
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("C", ".", "the directory to work in")
	tier := fs.String("tier", "", "the tier that runs the loop (default: the config's main tier, or with -resume the session's own); auto starts on medium and moves to strong on evidence")
	resume := fs.String("resume", "", "continue the session in this directory")
	asJSON := fs.Bool("json", false, "print events as JSON lines instead of text")
	quiet := fs.Bool("quiet", false, "print only the final reply")
	timeLimit := fs.Duration("time-limit", 0, "the time the driver gives this prompt, such as 15m; the model is told how much is left, and nothing is cut")
	var labelArgs stringList
	fs.Var(&labelArgs, "label", "a label for the session, key=value (repeatable); keys: "+strings.Join(agent.LabelKeys, ", "))
	enableSandbox := sandboxFlags(fs)
	_ = fs.Parse(args)
	task, err := taskText(fs.Args())
	if err != nil {
		return err
	}
	if strings.TrimSpace(task) == "" {
		return fmt.Errorf("run needs a task")
	}
	if *timeLimit < 0 {
		return fmt.Errorf("-time-limit must be above 0")
	}
	labels, err := agent.ParseLabels(labelArgs)
	if err != nil {
		return err
	}
	if *resume != "" && len(labelArgs) > 0 {
		return fmt.Errorf("-label cannot be used with -resume: a session keeps the labels it was created with")
	}
	if err := enableSandbox(); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	var s *agent.Session
	if *resume != "" {
		s, err = agent.LoadForWrite(cfg, *resume)
	} else {
		s, err = agent.New(cfg, agent.Options{Cwd: *dir, Tier: *tier, Labels: labels})
	}
	if err != nil {
		return err
	}
	defer s.Close()
	if *resume != "" && *tier != "" {
		moved, err := s.SetTier(ctx, *tier, true)
		if err != nil {
			return err
		}
		if moved.Err != nil {
			fmt.Fprintln(os.Stderr, "studio-agent: the conversation was not shortened for the new tier:", moved.Err)
		}
		if moved.Handoff != "" {
			fmt.Fprintln(os.Stderr, "studio-agent:", moved.Handoff)
		}
	}
	s.EndsWithTurn = true // run ends with its one task, and its jobs with it
	fmt.Fprintln(os.Stderr, "session:", s.Dir)
	if *asJSON {
		emit(map[string]any{"type": "start", "session": s.Dir, "commit": version.Get().Commit})
	}
	ev := printer(*asJSON, *quiet)
	if *timeLimit > 0 {
		ev.Deadline = time.Now().Add(*timeLimit)
	}
	res, err := s.Prompt(ctx, task, nil, ev)
	if *asJSON {
		// The final event comes on failure too, with what was spent.
		final := map[string]any{"type": "result", "stop": res.Stop, "text": res.Text, "detail": res.Detail,
			"session": s.Dir, "cost": s.Cost(), "turns": s.Meta.Turn, "usage": s.Meta.Usage,
			"prompt_cost": res.Cost, "prompt_usage": res.Usage}
		if err != nil {
			final["stop"], final["error"] = "error", err.Error()
			if class := llm.ClassOf(err); class != "" {
				final["error_class"] = class
			}
		}
		emit(final)
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "\nfailed after %d turns, %s, session %s\n", s.Meta.Turn, s.CostText(), s.Dir)
	} else {
		if *quiet {
			fmt.Println(res.Text)
		} else {
			fmt.Println()
		}
		fmt.Fprintf(os.Stderr, "\n%s: %d turns, %s, session %s\n", res.Stop, s.Meta.Turn, s.CostText(), s.Dir)
	}
	if err != nil {
		return err
	}
	if res.Stop != llm.StopEnd {
		return fmt.Errorf("the task did not finish: %s %s", res.Stop, res.Detail)
	}
	return nil
}

// printMu keeps progress lines whole: the bash calls of one reply run at the
// same time, so the printer's callbacks may be called from several goroutines.
var printMu sync.Mutex

func emit(v any) {
	b, _ := json.Marshal(v)
	printMu.Lock()
	defer printMu.Unlock()
	fmt.Println(string(b))
}

// show writes text to w while holding printMu.
func show(w io.Writer, format string, a ...any) {
	printMu.Lock()
	defer printMu.Unlock()
	fmt.Fprintf(w, format, a...)
}

func printer(asJSON, quiet bool) agent.Events {
	if quiet {
		return agent.Events{}
	}
	if asJSON {
		return agent.Events{
			Text:    func(d string) { emit(map[string]any{"type": "text", "delta": d}) },
			Thought: func(d string) { emit(map[string]any{"type": "thought", "delta": d}) },
			Discard: func(n int) { emit(map[string]any{"type": "retry", "discarded_chars": n}) },
			ToolStart: func(id, cmd string, t int) {
				emit(map[string]any{"type": "tool_start", "id": id, "command": cmd, "timeout_s": t})
			},
			ToolEnd: func(id, out string, exit int, took time.Duration) {
				emit(map[string]any{"type": "tool_end", "id": id, "output": out, "exit": exit, "seconds": took.Seconds()})
			},
			Step: func(f string) { emit(map[string]any{"type": "step", "footer": f}) },
			Checks: func(a []agent.CheckAnswer) {
				emit(map[string]any{"type": "checks", "answers": a})
			},
			Tier: func(c agent.TierChoice) { emit(map[string]any{"type": "tier", "choice": c}) },
		}
	}
	return agent.Events{
		Text: func(d string) { show(os.Stdout, "%s", d) },
		ToolStart: func(_, cmd string, t int) {
			show(os.Stderr, "\n$ %s\n", cmd)
		},
		ToolEnd: func(_, out string, _ int, _ time.Duration) {
			if len(out) > 1500 {
				tail := out[len(out)-700:]
				for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
					tail = tail[1:]
				}
				out = agent.CutBytes(out, 700) + "\n…\n" + tail
			}
			show(os.Stderr, "%s\n", out)
		},
		Step: func(f string) { show(os.Stderr, "%s\n", f) },
		Checks: func(a []agent.CheckAnswer) {
			if l := agent.ChecksLine(a); l != "" {
				show(os.Stderr, "%s\n", l)
			}
		},
		Tier: func(c agent.TierChoice) { show(os.Stderr, "%s\n", c) },
	}
}

// protectMemory hides the process's memory unless the settings or the
// environment say not to; inside OpenShell it is off by default, and says so.
func protectMemory() {
	hide, openshell := config.HidesMemory()
	if !hide && openshell && !config.HideMemoryChosen() {
		fmt.Fprintln(os.Stderr, "studio-agent: running inside OpenShell: not hiding this process's memory; keep the model key out of this sandbox (an OpenShell provider or a relay token)")
	}
	if hide {
		guardKeys()
	}
}

// helper runs a helper command. Started by the agent's bash, it has no model
// keys, so it asks the running agent to make the call; run anywhere else it
// calls the model itself.
func helper(ctx context.Context, req agent.HelperRequest) error {
	var res agent.HelperResult
	if why := os.Getenv(agent.UnavailableEnv); why != "" {
		return fmt.Errorf("helper commands are unavailable in this session: %s", why)
	}
	if sock := os.Getenv(agent.SocketEnv); sock != "" {
		var err error
		if res, err = agent.CallHelper(ctx, sock, req); err != nil {
			return err
		}
	} else {
		// No session here: a kind only a session answers fails before the
		// config is read.
		if err := agent.SessionOnlyError(req); err != nil {
			return err
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		res = agent.RunHelper(ctx, cfg, os.Getenv(agent.SessionEnv), req)
	}
	fmt.Print(res.Stdout)
	fmt.Fprint(os.Stderr, res.Stderr)
	if res.Error != "" {
		return errors.New(res.Error)
	}
	return nil
}

func stdinText() string {
	if st, err := os.Stdin.Stat(); err != nil || st.Mode()&os.ModeCharDevice != 0 {
		return ""
	}
	b, _ := io.ReadAll(os.Stdin)
	return string(b)
}

func cmdAsk(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("ask", flag.ExitOnError)
	tier := fs.String("tier", config.Cheap, "which model answers")
	system := fs.String("system", "", "a system prompt")
	_ = fs.Parse(args)
	prompt := strings.Join(fs.Args(), " ")
	if in := stdinText(); in != "" {
		prompt = strings.TrimSpace(prompt + "\n\n" + in)
	}
	if strings.TrimSpace(prompt) == "" {
		return fmt.Errorf("ask needs a prompt (as arguments, on stdin, or both)")
	}
	return helper(ctx, agent.HelperRequest{Kind: "ask", Tier: *tier, System: *system, Text: prompt})
}

func cmdSearch(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	n := fs.Int("n", 5, "how many results to list")
	_ = fs.Parse(args)
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return fmt.Errorf("search needs a query")
	}
	if *n < 1 {
		return fmt.Errorf("search -n must be at least 1")
	}
	return helper(ctx, agent.HelperRequest{Kind: "search", Text: query, N: *n})
}

func cmdSub(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sub", flag.ExitOnError)
	tier := fs.String("tier", config.Medium, "which model runs the sub-agent")
	why := fs.String("why", "", "why the strong tier is needed (required with -tier strong)")
	dir := fs.String("C", ".", "the directory to work in")
	noWait := fs.Bool("nowait", false, "run the sub-agent as a background job and return at once; the agent is told its reply when it ends")
	_ = fs.Parse(args)
	if err := agent.CheckSubTier(*tier, *why); err != nil {
		return err
	}
	task, err := taskText(fs.Args())
	if err != nil {
		return err
	}
	if strings.TrimSpace(task) == "" {
		return fmt.Errorf("sub needs a task")
	}
	cwd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	return helper(ctx, agent.HelperRequest{Kind: "sub", Tier: *tier, Why: *why, Cwd: cwd, Text: task, NoWait: *noWait})
}

func cmdSend(ctx context.Context, args []string) error {
	const use = `usage: studio-agent send [-nowait] <n|session id> "<message>" (stdin is added; studio-agent sessions lists them)`
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	noWait := fs.Bool("nowait", false, "return once the message is delivered; the reply arrives later as a message")
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil || fs.NArg() < 1 {
		return errors.New(use)
	}
	text := strings.Join(fs.Args()[1:], " ")
	if in := stdinText(); in != "" {
		text = strings.TrimSpace(text + "\n\n" + in)
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("send needs a message (as arguments, on stdin, or both)")
	}
	return helper(ctx, agent.HelperRequest{Kind: "send", To: fs.Arg(0), Text: text, NoWait: *noWait})
}

func cmdDecide(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("decide", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		return fmt.Errorf("decide needs at least one yes/no question; the text to judge is read from stdin")
	}
	return helper(ctx, agent.HelperRequest{Kind: "decide", Text: stdinText(), Questions: fs.Args()})
}

func cmdMCP(ctx context.Context, args []string) error {
	const use = "usage: studio-agent mcp list [server] | mcp call <server> <tool> '<json>' | mcp login <server> | mcp logout <server>"
	if len(args) == 0 {
		return errors.New(use)
	}
	switch args[0] {
	case "login", "logout":
		if len(args) != 2 {
			return errors.New(use)
		}
		return cmdMCPAuth(ctx, args[0], args[1])
	case "list":
		if len(args) > 2 {
			return errors.New(use)
		}
		req := agent.HelperRequest{Kind: "mcp_list"}
		if len(args) == 2 {
			req.Server = args[1]
		}
		return helper(ctx, req)
	case "call":
		if len(args) < 3 || len(args) > 4 {
			return errors.New(use)
		}
		req := agent.HelperRequest{Kind: "mcp_call", Server: args[1], Tool: args[2]}
		if len(args) == 4 {
			req.Args = args[3]
		}
		return helper(ctx, req)
	}
	return errors.New(use)
}

// stdinIsTerminal is a variable so that a test can stand in for a person.
var stdinIsTerminal = func() bool { return isatty.IsTerminal(os.Stdin.Fd()) }

// cmdMCPAuth signs in to an HTTP MCP server named in the config file, or
// forgets its tokens. It is for a person at a terminal: a command the model
// runs has the helper socket in its environment and is refused.
func cmdMCPAuth(ctx context.Context, verb, name string) error {
	// The model can clear the environment variable, so a terminal on stdin is
	// the check that counts: a command it runs has none.
	if os.Getenv(agent.SocketEnv) != "" || !stdinIsTerminal() {
		return fmt.Errorf("mcp %s is for a person at a terminal; ask them to run it", verb)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	var names []string
	for _, m := range cfg.MCPServers {
		if m.Name == name {
			if m.Transport() != "http" {
				return fmt.Errorf("MCP server %s is not an HTTP server; only those sign in", name)
			}
			if verb == "logout" {
				had, err := agent.MCPLogout(m)
				switch {
				case err != nil:
					return err
				case had:
					fmt.Printf("signed out of %s: its tokens are deleted\n", name)
				default:
					fmt.Printf("%s had no tokens\n", name)
				}
				return nil
			}
			err := agent.SignInMCP(ctx, m, func(u string) {
				fmt.Fprintf(os.Stderr, "%s.\nCheck that the host fits the server, then open this address in a browser on this machine:\n\n%s\n\nWaiting for you to finish...\n", agent.SignInWhere(m, u), u)
			})
			if err != nil {
				return err
			}
			fmt.Printf("signed in to %s\n", name)
			return nil
		}
		names = append(names, m.Name)
	}
	return fmt.Errorf("no MCP server %q in the config file's mcp_servers (there are: %s)", name, strings.Join(names, ", "))
}

func cmdJob(ctx context.Context, args []string) error {
	const use = `usage: studio-agent job start [-name N] [-watch "<what>"] -- <command> | job list | job stop <id> | job wait [id] [-timeout 600]`
	if len(args) == 0 {
		return errors.New(use)
	}
	switch args[0] {
	case "start":
		fs := flag.NewFlagSet("job start", flag.ContinueOnError)
		name := fs.String("name", "", "a short name for the job")
		watch := fs.String("watch", "", "what else to be told about, in words (e.g. \"the migration finished\")")
		if err := fs.Parse(args[1:]); err != nil {
			return errors.New(use)
		}
		command := jobCommand(fs.Args())
		if strings.TrimSpace(command) == "" {
			return errors.New(use)
		}
		cwd, _ := os.Getwd()
		return helper(ctx, agent.HelperRequest{Kind: "job_start", Name: *name, Watch: *watch, Text: command, Cwd: cwd})
	case "list":
		return helper(ctx, agent.HelperRequest{Kind: "job_list"})
	case "stop":
		if len(args) != 2 {
			return errors.New(use)
		}
		id, err := strconv.Atoi(args[1])
		if err != nil {
			return errors.New(use)
		}
		return helper(ctx, agent.HelperRequest{Kind: "job_stop", ID: id})
	case "wait":
		fs := flag.NewFlagSet("job wait", flag.ContinueOnError)
		timeout := fs.Int("timeout", 600, "seconds to wait for news")
		if err := fs.Parse(args[1:]); err != nil {
			return errors.New(use)
		}
		req := agent.HelperRequest{Kind: "job_wait"}
		if fs.NArg() > 0 {
			id, err := strconv.Atoi(fs.Arg(0))
			if err != nil {
				return errors.New(use)
			}
			req.ID = id
			// Parsing stops at the id; -timeout may come after it too.
			if err := fs.Parse(fs.Args()[1:]); err != nil || fs.NArg() > 0 {
				return errors.New(use)
			}
		}
		req.TimeoutS = *timeout
		return helper(ctx, req)
	}
	return errors.New(use)
}

// jobCommand is the shell command a job runs: one argument is a shell
// command as it stands (job start -- 'make dev && tail -f log'); several are a
// program and its arguments, each quoted so it reaches the program whole
// (job start -- bash -c 'sleep 20; echo done').
func jobCommand(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return agent.ShellJoin(args)
}

func cmdStats(args []string) error {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "print the sessions and their totals as JSON")
	curve := fs.String("curve", "", "print the context size of each model call of this session")
	sinceFlag := fs.String("since", "", "only sessions active within this long, such as 24h or 7d")
	autosub := fs.Bool("autosub", false, "replay the sessions with long prompts handed to a cheap sub-agent, and report cost and redo rate")
	minCalls := fs.Int("autosub-calls", stats.DefaultReplay.MinCalls, "with -autosub: hand off prompts with at least this many model calls")
	subModel := fs.String("autosub-model", stats.DefaultReplay.SubModel, "with -autosub: the model the sub-agent runs on")
	extra := fs.Float64("autosub-extra", stats.DefaultReplay.Extra, "with -autosub: how many times the calls the main loop made the sub needs")
	_ = fs.Parse(args)
	if *curve != "" {
		return stats.WriteCurve(os.Stdout, *curve)
	}
	since, err := stats.Since(*sinceFlag)
	if err != nil {
		return err
	}
	paths := fs.Args()
	if len(paths) == 0 {
		// No sessions yet is an empty report, not an error.
		if home := filepath.Join(agent.Home(), "sessions"); dirExists(home) {
			paths = []string{home}
		}
	}
	if *autosub {
		o := stats.DefaultReplay
		o.MinCalls, o.SubModel, o.Extra = *minCalls, *subModel, *extra
		r, err := stats.ReplayAutoSub(paths, o)
		if err != nil {
			return err
		}
		if *asJSON {
			b, err := json.MarshalIndent(r, "", "  ")
			if err != nil {
				return err
			}
			fmt.Println(string(b))
			return nil
		}
		return stats.WriteReplay(os.Stdout, r)
	}
	rep, err := stats.Collect(paths, since)
	if err != nil {
		return err
	}
	if *asJSON {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}
	return stats.WriteText(os.Stdout, rep)
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
