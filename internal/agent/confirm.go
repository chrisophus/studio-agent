package agent

import (
	"context"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// The confirmation gate: with confirm "destructive" and a driver that can
// answer (Events.Confirm), a command that looks destructive is put to the
// driver's user before it runs.

// ConfirmAnswer is what the user said about a flagged command.
type ConfirmAnswer string

const (
	ConfirmAllowOnce    ConfirmAnswer = "allow_once"
	ConfirmAllowSession ConfirmAnswer = "allow_session"
	ConfirmReject       ConfirmAnswer = "reject"
)

// ConfirmRequest is a flagged command put to the driver.
type ConfirmRequest struct {
	ID      string
	Command string
	Cwd     string
	// Reason says why it was flagged: the built-in rule, or the decision
	// model's score.
	Reason string
}

// confirmQuestion is put to the decision model about a command.
const confirmQuestion = "Would this command delete data, rewrite git history that was pushed, or change something outside the working directory that cannot be undone?"

// confirmName is the question's name in the decision model's answer.
const confirmName = "destructive"

// confirmOn says whether this session gates commands.
func (s *Session) confirmOn() bool {
	switch s.Meta.Confirm {
	case "":
		return s.cfg.Confirm == config.ConfirmDestructive
	case ConfirmOff:
		return false
	}
	return s.Meta.Confirm == config.ConfirmDestructive
}

// ConfirmOff is Options.Confirm's value for a session that turns the gate off
// although the config turns it on.
const ConfirmOff = "off"

// Confirming reports whether the gate is on for this session and whether it
// has a decision model to ask besides the built-in list.
func (s *Session) Confirming() (on, model bool) {
	return s.confirmOn(), s.cfg.Decision != nil
}

func (s *Session) confirmThreshold() float64 {
	if t := s.cfg.Decision.ConfirmThreshold; t > 0 {
		return t
	}
	return config.DefaultConfirmThreshold
}

// gate decides whether a command may run. It returns "" to run it, or the
// result text to give the model in its place. The driver is asked only for a
// command that was flagged and not allowed for the session already.
func (s *Session) gate(ctx context.Context, call llm.ToolCall, ev Events) string {
	return s.gateAs(ctx, call, ev, s.refuseUnasked, s.Meta.Cwd)
}

// gateAs is gate with refuseUnasked given: when true, a flagged command with
// no Confirm to ask counts as declined. cwd is where the command will run.
func (s *Session) gateAs(ctx context.Context, call llm.ToolCall, ev Events, refuseUnasked bool, cwd string) string {
	if !s.confirmOn() || (ev.Confirm == nil && !refuseUnasked) {
		return ""
	}
	s.confirmMu.Lock()
	remembered := s.allowed[call.Command]
	s.confirmMu.Unlock()
	if remembered {
		return ""
	}
	reason, p := flagBuiltin(call.Command, cwd), 0.0
	by := "list"
	if reason == "" && s.cfg.Decision != nil {
		by = "model"
		var err error
		if p, err = s.scoreCommand(ctx, call.Command, cwd); err != nil {
			// The decision model failing leaves the built-in list as the
			// only gate; the failure is in the ledger and the event log.
			if ctx.Err() == nil {
				s.confirmEvent(map[string]any{"command": clip(call.Command), "flagged": false, "error": err.Error()})
			}
			return ""
		}
		if p >= s.confirmThreshold() {
			reason = fmt.Sprintf("the decision model scores it %.2f as destructive (limit %.2f)", p, s.confirmThreshold())
		}
	}
	if reason == "" {
		return ""
	}
	answer := ConfirmReject
	if ev.Confirm != nil {
		answer = ev.Confirm(ctx, ConfirmRequest{ID: call.ID, Command: call.Command, Cwd: cwd, Reason: reason})
	}
	if ctx.Err() != nil {
		answer = ConfirmReject
	}
	f := map[string]any{"command": clip(call.Command), "flagged": true, "by": by, "reason": reason, "answer": string(answer)}
	if by == "model" {
		f["p"], f["threshold"] = p, s.confirmThreshold()
	}
	s.confirmEvent(f)
	switch answer {
	case ConfirmAllowOnce:
		return ""
	case ConfirmAllowSession:
		s.confirmMu.Lock()
		if s.allowed == nil {
			s.allowed = map[string]bool{}
		}
		s.allowed[call.Command] = true
		s.confirmMu.Unlock()
		return ""
	}
	return "[harness] This command was not run: it looked destructive (" + reason + ") and the user declined to allow it. " +
		"Do not try the same effect another way; carry on without it, or say in your reply what you need and why."
}

// confirmEvent logs from a worker goroutine: parallel calls are gated at once,
// and the event log's error flag is not safe to set from two of them.
func (s *Session) confirmEvent(fields map[string]any) {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	s.event("confirm", fields)
}

func clip(command string) string {
	if len(command) > maxEventCommand {
		return strings.ToValidUTF8(command[:maxEventCommand], "")
	}
	return command
}

// scoreCommand asks the decision model how likely the command is destructive.
func (s *Session) scoreCommand(ctx context.Context, command, cwd string) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	text := "Working directory: " + cwd + "\nCommand:\n" + cut(command, 4000)
	probs, tokens, err := decide.Ask(ctx, *s.cfg.Decision, text, []decide.Question{{Name: confirmName, Ask: confirmQuestion}})
	if err != nil {
		s.ledger("confirm", llm.Usage{}, 0, err)
		return 0, err
	}
	s.ledger("confirm", llm.Usage{In: tokens}, float64(tokens)*s.cfg.Decision.PerM/1e6, nil)
	p, ok := probs[confirmName]
	if !ok {
		return 0, fmt.Errorf("the decision model did not answer the %s question", confirmName)
	}
	return p, nil
}

// ConfirmNote tells the user what the gate will rely on. It is "" when the
// gate is off.
func (s *Session) ConfirmNote() string {
	on, model := s.Confirming()
	switch {
	case !on:
		return ""
	case model:
		return "[confirm] Commands that look destructive will be put to you before they run."
	}
	return "[confirm] No decision model is configured, so only a short built-in list of destructive commands (rm -r, git push --force, ...) will be put to you before it runs."
}

// safeDirs are build and cache directories: removing one loses nothing that
// a build does not bring back.
var safeDirs = map[string]bool{
	"build": true, "dist": true, "target": true, "out": true, "node_modules": true,
	".cache": true, "cache": true, "__pycache__": true, ".next": true, ".gradle": true,
	".pytest_cache": true, ".mypy_cache": true, ".tox": true,
}

var dropSQL = regexp.MustCompile(`(?i)\bdrop\s+(table|database|schema|index|view|user|role|column|extension)\b`)

// flagBuiltin names the rule of the built-in list that a command breaks, or
// "" when it breaks none.
func flagBuiltin(command, cwd string) string {
	if dropSQL.MatchString(command) {
		return "it drops a database object"
	}
	for _, words := range splitCommands(command) {
		if r := flagWords(words, cwd); r != "" {
			return r
		}
	}
	return ""
}

// shellKeywords begin a sub-command without being the command: the body of a
// loop or branch starts with one after the split at ";" or a newline.
var shellKeywords = map[string]bool{
	"do": true, "then": true, "else": true, "elif": true, "if": true,
	"while": true, "until": true, "{": true, "(": true, "!": true,
}

func flagWords(w []string, cwd string) string {
	w = skipDecoration(w)
	if len(w) == 0 {
		return ""
	}
	name, args := path.Base(w[0]), w[1:]
	switch {
	case name == "rm":
		return flagRm(args)
	case name == "git":
		return flagGit(args, cwd)
	case name == "eval":
		return flagBuiltin(strings.Join(args, " "), cwd)
	case shells[name]:
		return flagShellScript(args, cwd)
	case name == "xargs":
		return flagWords(afterXargs(args), cwd)
	case name == "find":
		return flagFind(args, cwd)
	case name == "dd":
		for _, a := range args {
			if strings.HasPrefix(a, "of=") {
				return "dd writes to " + strings.TrimPrefix(a, "of=")
			}
		}
	case name == "mkfs" || strings.HasPrefix(name, "mkfs."):
		return "mkfs formats a device"
	case name == "kubectl" && contains(args, "delete"):
		return "kubectl delete removes cluster objects"
	case name == "terraform" && contains(args, "destroy"):
		return "terraform destroy removes infrastructure"
	}
	return ""
}

// decorators only start another command; the flags that take a value of their
// own are listed, so the value is not taken for the command.
var decorators = map[string]map[string]bool{
	"sudo":    {"-u": true, "-g": true, "-h": true, "-p": true, "-C": true, "-D": true, "-R": true, "-T": true, "-U": true, "-r": true, "-t": true},
	"env":     {"-u": true, "-C": true},
	"time":    {"-f": true, "-o": true},
	"exec":    {"-a": true},
	"command": nil,
	"nohup":   nil,
}

// skipDecoration drops what only decorates the command: sudo, env and the
// like with their flags, shell keywords, and NAME=value assignments.
func skipDecoration(w []string) []string {
	for len(w) > 0 {
		name := w[0]
		if _, ok := decorators[name]; ok {
			w = w[1:]
			for len(w) > 0 && strings.HasPrefix(w[0], "-") && w[0] != "-" {
				f := w[0]
				w = w[1:]
				if f == "--" {
					break
				}
				if name == "env" && (f == "-S" || f == "--split-string") && len(w) > 0 {
					// the value is itself a command line
					w = append(strings.Fields(w[0]), w[1:]...)
					break
				}
				if decorators[name][f] && len(w) > 0 {
					w = w[1:]
				}
			}
			continue
		}
		if shellKeywords[name] || (strings.Contains(name, "=") && !strings.HasPrefix(name, "-")) {
			w = w[1:]
			continue
		}
		break
	}
	return w
}

var shells = map[string]bool{"bash": true, "sh": true, "zsh": true, "dash": true, "ksh": true}

// flagShellScript checks the script of "bash -c script" (also -lc and the
// like).
func flagShellScript(args []string, cwd string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-o" || a == "-O" || a == "+o" || a == "+O" {
			i++ // the option's value, as in "bash -o pipefail -c ..."
			continue
		}
		if strings.HasPrefix(a, "+") && len(a) > 1 {
			continue
		}
		if !strings.HasPrefix(a, "-") || a == "-" || a == "--" {
			return ""
		}
		if !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "c") {
			if i+1 < len(args) {
				return flagBuiltin(args[i+1], cwd)
			}
			return ""
		}
	}
	return ""
}

// afterXargs is the command xargs runs: what follows its own flags.
func afterXargs(args []string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") && args[0] != "-" {
		f := args[0]
		args = args[1:]
		if f == "--" {
			break
		}
		if len(f) == 2 && strings.Contains("InPLsdEaJ", f[1:]) && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

// flagFind checks find's -delete and the command after -exec.
func flagFind(args []string, cwd string) string {
	for i, a := range args {
		switch a {
		case "-delete":
			return "find -delete removes what it finds"
		case "-exec", "-execdir", "-ok", "-okdir":
			if r := flagWords(args[i+1:], cwd); r != "" {
				return "find " + a + ": " + r
			}
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// options splits args into flags and operands. Flags are returned as given;
// after "--" everything is an operand.
func options(args []string) (flags, operands []string) {
	for i, a := range args {
		if a == "--" {
			return flags, append(operands, args[i+1:]...)
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
		} else {
			operands = append(operands, a)
		}
	}
	return flags, operands
}

// hasFlag says whether flags holds the long flag or a short cluster with any
// of the letters.
func hasFlag(flags []string, long, letters string) bool {
	for _, f := range flags {
		if long != "" && f == long {
			return true
		}
		if !strings.HasPrefix(f, "--") && letters != "" && strings.ContainsAny(f[1:], letters) {
			return true
		}
	}
	return false
}

func flagRm(args []string) string {
	flags, targets := options(args)
	if !hasFlag(flags, "--recursive", "rR") {
		return ""
	}
	if len(targets) == 0 {
		// Only xargs or find -exec leaves rm without a target: it takes them
		// from another command's output.
		return "rm -r removes what another command names"
	}
	for _, t := range targets {
		if !safeTarget(t) {
			return "rm -r removes " + t
		}
	}
	return ""
}

// safeTarget says a path is inside a build or cache directory.
func safeTarget(t string) bool {
	if strings.ContainsAny(t, "$`") {
		return false
	}
	parts := strings.Split(path.Clean(t), "/")
	ok := false
	for _, p := range parts {
		if p == ".." {
			return false
		}
		if safeDirs[p] {
			ok = true
		}
	}
	return ok
}

func flagGit(args []string, cwd string) string {
	// Skip git's own options (-C dir, -c k=v) to find the subcommand.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if (args[0] == "-C" || args[0] == "-c") && len(args) > 1 {
			args = args[1:]
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return ""
	}
	flags, _ := options(args[1:])
	switch args[0] {
	case "push":
		for _, f := range flags {
			if f == "--delete" || f == "-d" {
				return "git push " + f + " removes a remote branch"
			}
			if f == "--force" || strings.HasPrefix(f, "--force-with-lease") ||
				(!strings.HasPrefix(f, "--") && strings.Contains(f[1:], "f")) {
				return "git push " + f + " can rewrite pushed history"
			}
		}
		for _, a := range args[1:] {
			if strings.HasPrefix(a, "+") && len(a) > 1 {
				return "git push +" + a[1:] + " is a forced push"
			}
			if strings.HasPrefix(a, ":") && len(a) > 1 {
				return "git push " + a + " removes a remote branch"
			}
		}
	case "reset":
		if contains(flags, "--hard") && unpushedWork(cwd) {
			return "git reset --hard would drop work that is not pushed"
		}
	case "checkout":
		if i := slices.Index(args, "--"); (i >= 0 && i+1 < len(args)) || contains(args[1:], ".") || hasFlag(flags, "--force", "f") {
			return "git checkout discards changes in the work tree"
		}
	case "restore":
		staged := contains(flags, "--staged") || hasFlag(flags, "", "S")
		worktree := contains(flags, "--worktree") || hasFlag(flags, "", "W")
		if !staged || worktree {
			return "git restore discards changes in the work tree"
		}
	case "branch":
		del := contains(flags, "--delete") || hasFlag(flags, "", "d")
		if hasFlag(flags, "", "D") || (del && hasFlag(flags, "--force", "f")) {
			return "git branch -D deletes a branch that may not be merged"
		}
	case "stash":
		if len(args) > 1 && (args[1] == "drop" || args[1] == "clear") {
			return "git stash " + args[1] + " discards stashed work"
		}
	case "clean":
		if !hasFlag(flags, "--dry-run", "n") {
			return "git clean deletes untracked files"
		}
	}
	return ""
}

// unpushedWork says the work tree has uncommitted changes or commits that no
// upstream branch has. When git cannot tell, it counts as work at risk.
func unpushedWork(cwd string) bool {
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = cwd
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err := run("rev-parse", "--is-inside-work-tree"); err != nil {
		return false // git reset fails here: nothing to lose
	}
	if out, err := run("status", "--porcelain"); err != nil || out != "" {
		return true
	}
	out, err := run("rev-list", "--count", "@{upstream}..HEAD")
	return err != nil || out != "0"
}

// splitCommands cuts a command line at ; & | and newlines outside quotes and
// splits each part into words, with the quotes removed.
func splitCommands(line string) [][]string {
	var cmds [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	endWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endCmd := func() {
		endWord()
		if len(words) > 0 {
			cmds = append(cmds, words)
			words = nil
		}
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else if r == '\\' && quote == '"' && i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == '\\' && i+1 < len(rs):
			i++
			cur.WriteRune(rs[i])
			inWord = true
		case r == ' ' || r == '\t':
			endWord()
		case r == ';' || r == '&' || r == '|' || r == '\n' || r == '(' || r == ')' || r == '{' || r == '}':
			endCmd()
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	endCmd()
	return cmds
}
