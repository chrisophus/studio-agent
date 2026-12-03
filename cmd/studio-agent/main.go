// studio-agent is a coding agent meant to be driven by another program.
//
//	studio-agent acp                      speak the Agent Client Protocol on stdin/stdout
//	studio-agent run [-C dir] "<task>"    run one task and print the final reply
//	studio-agent ask -tier T "<prompt>"   one reply from a model (stdin is added to the prompt)
//	studio-agent sub -tier T "<task>"     a separate agent works on a task and prints its reply
//	studio-agent decide "<question>" ...  a decision model's probability of yes for each question
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/chrisophus/studio-agent/internal/acpserver"
	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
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
		err = cmdACP(ctx)
	case "run":
		err = cmdRun(ctx, args)
	case "ask":
		err = cmdAsk(ctx, args)
	case "sub":
		err = cmdSub(ctx, args)
	case "decide":
		err = cmdDecide(ctx, args)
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

  studio-agent acp                        speak the Agent Client Protocol on stdin/stdout
  studio-agent run [-C dir] [-tier T] [-resume dir] [-json] "<task>"
                                          run one task and print the final reply
  studio-agent ask -tier T [-system S] "<prompt>"
                                          one reply from a model; stdin is added to the prompt
  studio-agent sub -tier T "<task>"       a separate agent works on a task and prints its reply
  studio-agent decide "<question>" ...    a decision model reads stdin and prints each
                                          question's probability of yes

Models are set in `+config.Path()+` (or $STUDIO_AGENT_CONFIG).
`)
}

func cmdACP(ctx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	return acpserver.Serve(ctx, cfg, os.Stdin, os.Stdout)
}

// taskText joins the arguments, or reads stdin when there are none or "-".
func taskText(args []string) (string, error) {
	if len(args) == 0 || (len(args) == 1 && args[0] == "-") {
		b, err := io.ReadAll(os.Stdin)
		return string(b), err
	}
	return strings.Join(args, " "), nil
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("C", ".", "the directory to work in")
	tier := fs.String("tier", "", "the tier that runs the loop (default: the config's main tier); auto lets the decision model pick medium or strong")
	resume := fs.String("resume", "", "continue the session in this directory")
	asJSON := fs.Bool("json", false, "print events as JSON lines instead of text")
	quiet := fs.Bool("quiet", false, "print only the final reply")
	_ = fs.Parse(args)
	task, err := taskText(fs.Args())
	if err != nil {
		return err
	}
	if strings.TrimSpace(task) == "" {
		return fmt.Errorf("run needs a task")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	var s *agent.Session
	if *resume != "" {
		s, err = agent.Load(cfg, *resume)
	} else {
		s, err = agent.New(cfg, agent.Options{Cwd: *dir, Tier: *tier})
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "session:", s.Dir)
	res, err := s.Prompt(ctx, task, nil, printer(*asJSON, *quiet))
	if err != nil {
		return err
	}
	if *asJSON {
		emit(map[string]any{"type": "result", "stop": res.Stop, "text": res.Text, "detail": res.Detail,
			"session": s.Dir, "cost": s.Cost(), "turns": s.Meta.Turn, "usage": s.Meta.Usage})
	} else {
		if *quiet {
			fmt.Println(res.Text)
		} else {
			fmt.Println()
		}
		fmt.Fprintf(os.Stderr, "\n%s: %d turns, $%.2f, session %s\n", res.Stop, s.Meta.Turn, s.Cost(), s.Dir)
	}
	if res.Stop != llm.StopEnd {
		return fmt.Errorf("the task did not finish: %s %s", res.Stop, res.Detail)
	}
	return nil
}

func emit(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func printer(asJSON, quiet bool) agent.Events {
	if quiet {
		return agent.Events{}
	}
	if asJSON {
		return agent.Events{
			Text:    func(d string) { emit(map[string]any{"type": "text", "delta": d}) },
			Thought: func(d string) { emit(map[string]any{"type": "thought", "delta": d}) },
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
		Text: func(d string) { fmt.Print(d) },
		ToolStart: func(_, cmd string, t int) {
			fmt.Fprintf(os.Stderr, "\n$ %s\n", cmd)
		},
		ToolEnd: func(_, out string, _ int, _ time.Duration) {
			if len(out) > 1500 {
				out = out[:700] + "\n…\n" + out[len(out)-700:]
			}
			fmt.Fprintln(os.Stderr, out)
		},
		Step:   func(f string) { fmt.Fprintln(os.Stderr, f) },
		Checks: func(a []agent.CheckAnswer) { fmt.Fprintln(os.Stderr, agent.ChecksLine(a)) },
		Tier:   func(c agent.TierChoice) { fmt.Fprintln(os.Stderr, c) },
	}
}

// charge records what a helper call cost in the calling session's ledger, so
// the session's status line includes it.
func charge(kind, model string, u llm.Usage, cost float64) {
	dir := os.Getenv("STUDIO_AGENT_SESSION")
	if dir == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "ledger.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(map[string]any{"time": time.Now().UTC(), "kind": kind, "model": model, "usage": u, "cost": cost})
	_, _ = f.Write(append(b, '\n'))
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
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	client, err := cfg.Client(*tier)
	if err != nil {
		return err
	}
	reply, err := client.Send(ctx, *system, []json.RawMessage{client.UserMessage(prompt, nil)}, false, llm.Events{})
	if err != nil {
		return err
	}
	charge("ask", client.Model().Model, reply.Usage, reply.Usage.Cost(client.Model().PriceOf()))
	fmt.Println(strings.TrimSpace(reply.Text))
	if reply.Stop != llm.StopEnd {
		return fmt.Errorf("the reply stopped early: %s %s", reply.Stop, reply.Detail)
	}
	return nil
}

func cmdSub(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sub", flag.ExitOnError)
	tier := fs.String("tier", config.Medium, "which model runs the sub-agent")
	dir := fs.String("C", ".", "the directory to work in")
	_ = fs.Parse(args)
	task, err := taskText(fs.Args())
	if err != nil {
		return err
	}
	if strings.TrimSpace(task) == "" {
		return fmt.Errorf("sub needs a task")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	s, err := agent.New(cfg, agent.Options{Cwd: *dir, Tier: *tier, NoHelpers: true,
		Instructions: "You were started by another agent to do one task. Your final reply is all it will see of your work."})
	if err != nil {
		return err
	}
	res, err := s.Prompt(ctx, task, nil, agent.Events{})
	// The parent pays for the sub-agent whether or not it finished.
	charge("sub", s.Meta.Tier, s.Meta.Usage, s.Cost())
	if err != nil {
		return err
	}
	fmt.Println(strings.TrimSpace(res.Text))
	fmt.Fprintf(os.Stderr, "[sub-agent: %s, %d turns, $%.2f, session %s]\n", res.Stop, s.Meta.Turn, s.Cost(), s.Dir)
	if res.Stop != llm.StopEnd {
		return fmt.Errorf("the sub-agent did not finish: %s %s", res.Stop, res.Detail)
	}
	return nil
}

func cmdDecide(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("decide", flag.ExitOnError)
	_ = fs.Parse(args)
	if fs.NArg() == 0 {
		return fmt.Errorf("decide needs at least one yes/no question; the text to judge is read from stdin")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.Decision == nil {
		return fmt.Errorf("no decision model is configured (add \"decision\" to %s)", config.Path())
	}
	var qs []decide.Question
	for i, q := range fs.Args() {
		qs = append(qs, decide.Question{Name: fmt.Sprintf("q%d", i+1), Ask: q})
	}
	answers, tokens, err := decide.Ask(ctx, *cfg.Decision, stdinText(), qs)
	if err != nil {
		return err
	}
	charge("decide", cfg.Decision.Model, llm.Usage{In: tokens}, float64(tokens)*cfg.Decision.PerM/1e6)
	for _, q := range qs {
		if p, ok := answers[q.Name]; ok {
			fmt.Printf("%.2f\t%s\n", p, q.Ask)
		} else {
			fmt.Printf("n/a\t%s\n", q.Ask)
		}
	}
	return nil
}
