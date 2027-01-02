package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
	"mvdan.cc/sh/v3/syntax"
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
	// ConfirmUnattended is a refusal because no one was there to ask: the
	// agent was kept running after its client left.
	ConfirmUnattended ConfirmAnswer = "unattended"
	// ConfirmNoAnswer is a refusal because the question failed (the client
	// could not be asked): no person chose it, so stats leaves it out of the
	// reject rate. It is treated as a refusal.
	ConfirmNoAnswer ConfirmAnswer = "no_answer"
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

// personAsk is the latest message a person wrote in this session, and the
// assistant's reply just before it, which a short answer ("yes, delete it")
// refers to. earlier are the person's messages before it, newest first.
type personAsk struct {
	text, before string
	earlier      []string
}

// recentPeople is how many of the person's messages the second stage reads.
const recentPeople = 3

// noteAsk records text as the person's latest message when person says a
// person wrote it (the driver knows: Events.Person, SteerFrom). A message
// anyone else wrote clears it: the framework's ("[harness]", a job's news),
// another session's, or a sub-agent's task, which its parent agent wrote.
// So does the end of a turn, so only a message from the turn running counts.
// Called from the prompt's goroutine before text joins the conversation.
func (s *Session) noteAsk(text string, person bool) {
	a := personAsk{}
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	if person && s.confirmOn() && s.cfg.Decision != nil && s.Meta.Parent == "" &&
		!strings.HasPrefix(text, "[harness]") && strings.TrimSpace(text) != "" {
		a = personAsk{text: text, before: s.lastReply(), earlier: slices.Clone(s.people)}
		s.people = append([]string{text}, s.people...)
		if len(s.people) > recentPeople-1 {
			s.people = s.people[:recentPeople-1]
		}
	}
	s.ask = a
}

// noteConvo keeps the conversation as it is when the model's reply, with its
// calls, joined it: the gate's workers read the copy while the loop goes on.
func (s *Session) noteConvo() {
	msgs := slices.Clone(s.messages)
	s.confirmMu.Lock()
	s.gateMsgs = msgs
	s.confirmMu.Unlock()
}

// lastReply is the assistant's last text, if the conversation ends with a
// reply to the person; "" when it ends with their message.
func (s *Session) lastReply() string {
	if s.client == nil {
		return ""
	}
	parts := s.client.History(s.messages[max(0, len(s.messages)-6):])
	for i := len(parts) - 1; i >= 0; i-- {
		switch parts[i].Kind {
		case llm.PartText:
			return parts[i].Text
		case llm.PartUser:
			return ""
		}
	}
	return ""
}

// withoutComments is command printed again from its parsed form, without
// its comments; ok is false when it does not parse.
func withoutComments(command string) (string, bool) {
	f, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return "", false
	}
	var b strings.Builder
	if err := syntax.NewPrinter().Print(&b, f); err != nil {
		return "", false
	}
	return strings.TrimSpace(b.String()), true
}

// confirmQuestion is put to the decision model about a command.
var confirmQuestion = promptText("decide/destructive")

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

// noteMakes is called when a command is about to run, whether or not the gate
// flagged it: it adds to the conversation's set the paths the command will make
// that do not exist yet (and where its mv puts things). It returns what it
// added, for settleMakes.
func (s *Session) noteMakes(command, cwd string) (made, moved []string) {
	paths, mv := commandMakes(command, cwd)
	if len(paths) == 0 && len(mv) == 0 {
		return nil, nil
	}
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	if s.made == nil {
		s.made, s.moved = map[string]string{}, map[string]string{}
	}
	for _, p := range paths {
		if _, had := s.made[p]; !had {
			s.made[p] = ""
			made = append(made, p)
		}
	}
	for p, from := range mv {
		if _, had := s.moved[p]; !had {
			s.moved[p] = from
			moved = append(moved, p)
		}
	}
	return made, moved
}

// settleMakes is called when the command is done: what noteMakes added is
// dropped when the command did not exit 0 or the path is still not there.
func (s *Session) settleMakes(made, moved []string, exit int) {
	if len(made) == 0 && len(moved) == 0 {
		return
	}
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	for _, p := range made {
		if _, err := os.Lstat(p); exit != 0 || err != nil {
			delete(s.made, p)
		}
	}
	for _, p := range moved {
		if _, err := os.Lstat(p); exit != 0 || err != nil {
			delete(s.moved, p)
		}
	}
}

// gate decides whether a command may run. It returns refused "" to run it,
// or the result text to give the model in its place. The driver is asked
// only for a command that was flagged (stage 1), not allowed for the session
// already, and that the decision model, reading the conversation, says the
// person should be asked about (stage 2, see shouldAsk); note, when not "",
// says a flagged command runs without asking, to show with its output.
func (s *Session) gate(ctx context.Context, call llm.ToolCall, ev Events) (refused, note string) {
	refused, note, _ = s.gateTurn(ctx, call, ev)
	return refused, note
}

// gateTurn is gate for a command of the turn loop. syntax is the bare parse
// error when refused is a syntax refusal and "" for every other result, so the
// loop never has to read the result text.
func (s *Session) gateTurn(ctx context.Context, call llm.ToolCall, ev Events) (refused, note, syntax string) {
	if refused, syntax = s.syntaxGate(ctx, call, ev, s.refuseUnasked, true); refused != "" {
		return refused, "", syntax
	}
	refused, note = s.gateRest(ctx, call, ev, s.refuseUnasked, s.Meta.Cwd)
	return refused, note, ""
}

// gateAs is gate with refuseUnasked given: when true, a flagged command with
// no Confirm to ask counts as declined. cwd is where the command will run.
func (s *Session) gateAs(ctx context.Context, call llm.ToolCall, ev Events, refuseUnasked bool, cwd string) (refused, note string) {
	if refused, _ = s.syntaxGate(ctx, call, ev, refuseUnasked, false); refused != "" {
		return refused, ""
	}
	return s.gateRest(ctx, call, ev, refuseUnasked, cwd)
}

// syntaxGate refuses a command that is not valid shell, when the gate is on
// for it. The person is not asked, and the result says it is a syntax error so
// it is never read as a denial. syntax is the bare parse error. inTurn is true
// for a command of the turn loop, which ends the turn on a second malformed
// command in a row; a job start has no such limit and is not told of one.
func (s *Session) syntaxGate(ctx context.Context, call llm.ToolCall, ev Events, refuseUnasked, inTurn bool) (refused, syntax string) {
	if !s.confirmOn() || (ev.Confirm == nil && !refuseUnasked) {
		return "", ""
	}
	s.confirmMu.Lock()
	remembered := s.allowed[call.Command]
	s.confirmMu.Unlock()
	if remembered {
		return "", ""
	}
	msg := syntaxError(ctx, call.Command)
	if msg == "" {
		return "", ""
	}
	s.confirmMu.Lock()
	s.event("syntax_error", map[string]any{"command": clip(call.Command), "error": msg})
	s.confirmMu.Unlock()
	out := syntaxRefusal + " (" + msg + "). Nothing was run. Fix the command's syntax (often an unmatched quote) and send one corrected command"
	if inTurn {
		out += "; a second malformed command in a row ends this turn."
	} else {
		out += "."
	}
	return out, msg
}

// gateRest is gate after the syntax check.
func (s *Session) gateRest(ctx context.Context, call llm.ToolCall, ev Events, refuseUnasked bool, cwd string) (refused, note string) {
	if !s.confirmOn() || (ev.Confirm == nil && !refuseUnasked) {
		return "", ""
	}
	s.confirmMu.Lock()
	remembered := s.allowed[call.Command]
	s.confirmMu.Unlock()
	if remembered {
		return "", ""
	}
	reason, p := s.flagBuiltin(call.Command, cwd), 0.0
	by := "list"
	var err error
	var stage2 askResult
	if reason == "" && s.cfg.Decision != nil {
		by = "model"
		p, err = s.scoreCommand(ctx, call.Command, cwd)
		if err != nil && ctx.Err() == nil {
			// One more try: a single slow or dropped call is common.
			p, err = s.scoreCommand(ctx, call.Command, cwd)
		}
		switch {
		case err != nil && ctx.Err() != nil:
			return cancelled, ""
		case err != nil:
			// A command the decision model could not judge is put to the
			// user like a flagged one: the gate must not open because the
			// model was slow or down. The failure is in the ledger too.
			by = "model_error"
			reason = "the decision model could not judge it (" + err.Error() + ")"
		case p >= s.confirmThreshold():
			reason = fmt.Sprintf("the decision model scores it %.2f as destructive (limit %.2f)", p, s.confirmThreshold())
		}
	}
	if reason == "" {
		if by == "model" {
			// Keep the score of a command that passes: with the flagged ones
			// it shows whether the limit is too low or too high. Every scored
			// command is written, not only those above a floor: the event is
			// one short line next to the command's own event.
			s.confirmEvent(map[string]any{"command": clip(call.Command), "flagged": false, "by": by, "p": p, "threshold": s.confirmThreshold()})
		}
		return "", ""
	}
	// Only a person who could be asked can have asked: a turn with no one to
	// ask (run, a sub-agent) refuses as before.
	if ev.Confirm != nil && by != "model_error" {
		stage2 = s.shouldAsk(ctx, call.Command, cwd)
		if stage2.ok && stage2.p < askThreshold {
			f := map[string]any{"command": clip(call.Command), "flagged": true, "by": by, "reason": reason, "answer": "not_asked"}
			s.confirmFields(f, by, reason, p, stage2)
			s.confirmEvent(f)
			return "", fmt.Sprintf("[confirm] Ran without asking the person: the decision model scores %.2f that they should be asked, under %.2f (it was flagged: %s).", stage2.p, askThreshold, reason)
		}
		if ctx.Err() != nil {
			return cancelled, ""
		}
	}
	answer := ConfirmReject
	var waited time.Duration
	if ev.Confirm != nil {
		asked := time.Now()
		answer = ev.Confirm(ctx, ConfirmRequest{ID: call.ID, Command: call.Command, Cwd: cwd, Reason: reason})
		waited = time.Since(asked)
	}
	cancelledMid := ctx.Err() != nil
	if cancelledMid {
		answer = ConfirmReject
	}
	logged := string(answer)
	if cancelledMid {
		// The prompt was cancelled while the question was open: no one chose.
		logged = "cancelled"
	}
	if ev.Confirm == nil {
		// No one was asked: stats must not count this as the person's refusal.
		logged = "no_prompt"
	}
	f := map[string]any{"command": clip(call.Command), "flagged": true, "by": by, "reason": reason, "answer": logged}
	if ev.Confirm != nil {
		// From the question shown to the answer (or the cancel).
		f["waited_seconds"] = waited.Seconds()
	}
	s.confirmFields(f, by, reason, p, stage2)
	if by == "model_error" {
		f["error"] = err.Error()
	}
	s.confirmEvent(f)
	switch answer {
	case ConfirmAllowOnce:
		return "", ""
	case ConfirmAllowSession:
		s.confirmMu.Lock()
		if s.allowed == nil {
			s.allowed = map[string]bool{}
		}
		s.allowed[call.Command] = true
		s.confirmMu.Unlock()
		return "", ""
	}
	why := "it looked destructive (" + reason + ")"
	if by == "model_error" {
		why = reason + ", so it was put to the user"
	}
	if answer == ConfirmUnattended {
		return "[harness] This command was not run: " + why + " and no one is attached to ask (the user left the agent running). " +
			"Do not try the same effect another way; carry on without it, and say in your reply what you need and why.", ""
	}
	if ev.Confirm == nil {
		return "[harness] This command was not run: " + why + " and this session cannot ask the user right now (no prompt from a person is running). " +
			"Do not try the same effect another way; carry on without it, and say in your reply what you need and why, so the user can run it or allow it in a session they are prompting.", ""
	}
	return "[harness] This command was not run: " + why + " and the user declined to allow it. " +
		"Do not try the same effect another way; carry on without it, or say in your reply what you need and why.", ""
}

// confirmFields adds to a confirm event what flagged the command (the rule
// of the list, or stage 1's score) and what stage 2 worked out: its score and
// the facts, which make the answer of the person comparable with them.
func (s *Session) confirmFields(f map[string]any, by, reason string, p float64, st askResult) {
	if by == "list" {
		f["rule"] = ruleOf(reason)
	}
	if by == "model" {
		f["p"], f["threshold"] = p, s.confirmThreshold()
	}
	if st.ok {
		f["ask_p"], f["ask_threshold"] = st.p, askThreshold
	}
	if len(st.facts) > 0 {
		f["facts"] = st.facts
	}
}

// syntaxRefusal starts gate's result for a command that is not valid shell. It
// is what the turn loop looks for to bound retries; a denial never starts with it.
const syntaxRefusal = "[harness] This command was not run: it is not valid shell syntax"

// syntaxError is the parse error of a command that is not valid shell, or ""
// when it parses. The parser here is not the shell that runs the command, so a
// command it rejects counts as malformed only if bash -n rejects it too; when
// bash accepts it, or cannot be asked, it is "" and flagBuiltin puts it to the
// person as an unparsable command, as before.
func syntaxError(ctx context.Context, command string) string {
	_, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-n")
	cmd.Stdin = strings.NewReader(command)
	if _, ok := cmd.Output(); ok != nil {
		if _, isExit := ok.(*exec.ExitError); isExit && ctx.Err() == nil {
			return err.Error()
		}
	}
	return ""
}

// cancelled is gate's refusal when the prompt ended while a command was
// judged: a caller that does not look at ctx itself (job start) must not run
// it.
const cancelled = "[harness] This command was not run: the prompt was cancelled while it was checked."

// confirmEvent logs from a worker goroutine: parallel calls are gated at once,
// and the event log's error flag is not safe to set from two of them.
func (s *Session) confirmEvent(fields map[string]any) {
	s.confirmMu.Lock()
	defer s.confirmMu.Unlock()
	s.event("confirm", fields)
}

func clip(command string) string {
	if len(command) > maxEventCommand {
		return CutBytes(command, maxEventCommand)
	}
	return command
}

// scoreCommand asks the decision model how likely the command is destructive.
func (s *Session) scoreCommand(ctx context.Context, command, cwd string) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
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
		return "[confirm] Commands that look destructive will be put to you before they run, unless the decision model judges, from the conversation, that you need not be asked."
	}
	return "[confirm] No decision model is configured, so only a short built-in list of destructive commands will be put to you before it runs. It covers rm -r, git history rewrites and forced pushes, find -delete, rsync --delete, shred, truncate, docker prune, dd, mkfs, kubectl delete, terraform destroy, DROP statements sent to a database client and > over files outside the working directory, and it is not complete. Files in the system temp folder (/tmp, /var/tmp, $TMPDIR) may be removed or overwritten without asking, except a git checkout there."
}

// safeDirs are build and cache directories: removing one loses nothing that
// a build does not bring back.
var safeDirs = map[string]bool{
	"build": true, "dist": true, "target": true, "out": true, "node_modules": true,
	".cache": true, "cache": true, "__pycache__": true, ".next": true, ".gradle": true,
	".pytest_cache": true, ".mypy_cache": true, ".tox": true,
}

var dropSQL = regexp.MustCompile(`(?i)\bdrop\s+(table|database|schema|index|view|user|role|column|extension)\b`)

// dbClients run SQL given to them; dropSQL applies to their input only.
var dbClients = map[string]bool{
	"psql": true, "mysql": true, "mariadb": true, "sqlite3": true, "duckdb": true, "clickhouse-client": true,
}

// flagBuiltin names the rule of the built-in list that a command breaks, or
// "" when it breaks none. The command is parsed as shell; every call in it,
// including those in substitutions, subshells and loop bodies, is checked.
func (s *Session) flagBuiltin(command, cwd string) string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return "the command could not be parsed: " + err.Error()
	}
	var reason string
	syntax.Walk(f, func(n syntax.Node) bool {
		if reason != "" {
			return false
		}
		switch n := n.(type) {
		case *syntax.CallExpr:
			words := make([]string, len(n.Args))
			for i, w := range n.Args {
				words[i] = wordText(w)
			}
			reason = s.flagWords(words, cwd)
		case *syntax.Stmt:
			reason = s.flagStmt(n, cwd)
		case *syntax.BinaryCmd:
			if n.Op == syntax.Pipe || n.Op == syntax.PipeAll {
				if n.Y.Cmd != nil && isDBClient(n.Y.Cmd) && dropSQL.MatchString(sourceOf(n.X)) {
					reason = "it drops a database object"
				}
			}
		}
		return reason == ""
	})
	return reason
}

// callWords are the words of a command after its decorators, or nil when it
// is not a plain call.
func callWords(c syntax.Command) []string {
	call, ok := c.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	words := make([]string, len(call.Args))
	for i, w := range call.Args {
		words[i] = wordText(w)
	}
	return skipDecoration(words)
}

// shellReadsStdin says a shell's arguments leave it reading its script from
// standard input: no script file and no -c.
func shellReadsStdin(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-o" || a == "-O" || a == "+o" || a == "+O" {
			i++
			continue
		}
		if strings.HasPrefix(a, "+") && len(a) > 1 {
			continue
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return a == "-"
		}
		if a == "--" {
			return i+1 >= len(args)
		}
		if !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "c") {
			return false
		}
	}
	return true
}

// sourceOf prints a node back to text, here-document bodies included.
func sourceOf(n syntax.Node) string {
	var sb strings.Builder
	if err := syntax.NewPrinter().Print(&sb, n); err != nil {
		return ""
	}
	return sb.String()
}

// clientWrappers run a command given in their arguments, on another host or
// in a container.
var clientWrappers = map[string]bool{"docker": true, "podman": true, "kubectl": true, "ssh": true, "nsenter": true, "chroot": true}

// runsClient says the words start a database client, directly, through
// xargs, or inside a wrapper such as docker exec or ssh.
func runsClient(w []string) bool {
	w = skipDecoration(w)
	if len(w) == 0 {
		return false
	}
	name := path.Base(w[0])
	switch {
	case dbClients[name]:
		return true
	case name == "xargs":
		return runsClient(afterXargs(w[1:]))
	case clientWrappers[name]:
		for _, a := range w[1:] {
			for _, f := range strings.Fields(a) {
				if dbClients[path.Base(f)] {
					return true
				}
			}
		}
	}
	return false
}

func isDBClient(c syntax.Command) bool {
	return runsClient(callWords(c))
}

// flagStmt checks a statement's redirects: a ">" onto an existing file
// outside the working directory, and SQL fed to a database client.
func (s *Session) flagStmt(st *syntax.Stmt, cwd string) string {
	client := st.Cmd != nil && isDBClient(st.Cmd)
	script := ""
	if w := callWords(st.Cmd); len(w) > 0 && shells[path.Base(w[0])] && shellReadsStdin(w[1:]) {
		script = "stdin"
	}
	for _, r := range st.Redirs {
		if writes, truncates := redirWritesFile(r); writes {
			if truncates && overwritesOutside(wordText(r.Word), cwd) {
				return "it overwrites " + wordText(r.Word) + ", a file outside the working directory"
			}
			continue
		}
		switch r.Op {
		case syntax.Hdoc, syntax.DashHdoc:
			if script != "" && r.Hdoc != nil {
				if reason := s.flagBuiltin(wordText(r.Hdoc), cwd); reason != "" {
					return reason
				}
			}
			if client && r.Hdoc != nil && dropSQL.MatchString(wordText(r.Hdoc)) {
				return "it drops a database object"
			}
		case syntax.WordHdoc:
			if script != "" && r.Word != nil {
				if reason := s.flagBuiltin(wordText(r.Word), cwd); reason != "" {
					return reason
				}
			}
			if client && r.Word != nil && dropSQL.MatchString(wordText(r.Word)) {
				return "it drops a database object"
			}
		}
	}
	return ""
}

// redirWritesFile says whether a redirect sends output to a file it names
// (writes) and whether that replaces what the file held (truncates). Both
// flagStmt and the facts walk use it, so the list of operators lives in one
// place. A new syntax.RedirOperator that writes a file must be added here;
// TestRedirOperatorTable fails until it is.
func redirWritesFile(r *syntax.Redirect) (writes, truncates bool) {
	if r.Word == nil {
		return false, false
	}
	switch r.Op {
	case syntax.RdrOut, syntax.RdrClob, syntax.RdrAll:
		return true, true
	case syntax.AppOut, syntax.AppAll:
		return true, false
	case syntax.DplOut:
		// ">&" names a file unless the word is a descriptor.
		if isFDTarget(wordText(r.Word)) {
			return false, false
		}
		return true, true
	}
	return false, false
}

// isFDTarget says the word after ">&" names a file descriptor, not a file: a
// number, "-", or a number followed by "-".
func isFDTarget(t string) bool {
	t = strings.TrimSuffix(t, "-")
	if t == "" {
		return true
	}
	for _, c := range t {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// overwritesOutside says target is an existing file that is not under cwd.
func overwritesOutside(target, cwd string) bool {
	if target == "" || strings.ContainsAny(target, "$`") || strings.HasPrefix(target, "/dev/") {
		return false
	}
	p := target
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return true
		}
		p = filepath.Join(home, p[1:])
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	if rel, err := filepath.Rel(filepath.Clean(cwd), p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	if inTemp(p) && !gitCheckoutAbove(p) {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// ansiC decodes the escapes of a $'...' word that matter here: octal, \x and
// \u values and the one-letter ones.
func ansiC(v string) string {
	var sb strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' || i+1 >= len(v) {
			sb.WriteByte(v[i])
			continue
		}
		i++
		switch c := v[i]; {
		case c == 'n':
			sb.WriteByte('\n')
		case c == 't':
			sb.WriteByte('\t')
		case c == 'x' || c == 'u' || c == 'U':
			max := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
			j := i + 1
			for j < len(v) && j-i-1 < max && strings.IndexByte("0123456789abcdefABCDEF", v[j]) >= 0 {
				j++
			}
			n, _ := strconv.ParseUint(v[i+1:j], 16, 32)
			if c == 'x' {
				sb.WriteByte(byte(n))
			} else {
				sb.WriteRune(rune(n))
			}
			i = j - 1
		case c >= '0' && c <= '7':
			j := i
			for j < len(v) && j-i < 3 && v[j] >= '0' && v[j] <= '7' {
				j++
			}
			n, _ := strconv.ParseUint(v[i:j], 8, 32)
			sb.WriteByte(byte(n))
			i = j - 1
		default:
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// unescape removes the backslashes the shell would: any before an unquoted
// character, and those before $ ` " \ inside double quotes.
func unescape(v string, quoted bool) string {
	if !strings.Contains(v, "\\") {
		return v
	}
	var sb strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) {
			if !quoted || strings.IndexByte("$`\"\\\n", v[i+1]) >= 0 {
				i++
				if v[i] == '\n' {
					continue
				}
			}
		}
		sb.WriteByte(v[i])
	}
	return sb.String()
}

// wordText is a word with its quotes removed. Expansions stay visible as
// "$name" or "$(...)" so that no rule takes them for a known path.
func wordText(w *syntax.Word) string {
	var sb strings.Builder
	var parts func([]syntax.WordPart, bool)
	parts = func(ps []syntax.WordPart, quoted bool) {
		for _, p := range ps {
			switch p := p.(type) {
			case *syntax.Lit:
				sb.WriteString(unescape(p.Value, quoted))
			case *syntax.SglQuoted:
				if p.Dollar {
					sb.WriteString(ansiC(p.Value))
				} else {
					sb.WriteString(p.Value)
				}
			case *syntax.DblQuoted:
				parts(p.Parts, true)
			case *syntax.ParamExp:
				sb.WriteString("$")
				if p.Param != nil {
					sb.WriteString(p.Param.Value)
				}
			case *syntax.CmdSubst:
				sb.WriteString("$(...)")
			default:
				sb.WriteString("$?")
			}
		}
	}
	parts(w.Parts, false)
	return sb.String()
}

func (s *Session) flagWords(w []string, cwd string) string {
	w = skipDecoration(w)
	if len(w) == 0 {
		return ""
	}
	name, args := path.Base(w[0]), w[1:]
	switch {
	case name == "rm":
		return flagRm(args)
	case name == "git":
		return s.flagGit(args, cwd)
	case name == "eval":
		return s.flagBuiltin(strings.Join(args, " "), cwd)
	case shells[name]:
		return s.flagShellScript(args, cwd)
	case name == "xargs":
		return s.flagWords(afterXargs(args), cwd)
	case name == "find":
		return s.flagFind(args, cwd)
	case name == "dd":
		for _, a := range args {
			if strings.HasPrefix(a, "of=") {
				return "dd writes to " + strings.TrimPrefix(a, "of=")
			}
		}
	case name == "mkfs" || strings.HasPrefix(name, "mkfs."):
		return "mkfs formats a device"
	case runsClient(w):
		if dropSQL.MatchString(strings.Join(args, " ")) {
			return "it drops a database object"
		}
	case name == "shred":
		return "shred destroys file contents"
	case name == "truncate":
		return "truncate cuts files"
	case name == "rsync":
		for _, a := range args {
			if strings.HasPrefix(a, "--delete") {
				return "rsync " + a + " removes files at the destination"
			}
		}
	case name == "docker":
		_, ops := options(args)
		if len(ops) >= 2 && ((ops[0] == "system" && ops[1] == "prune") || (ops[0] == "volume" && (ops[1] == "rm" || ops[1] == "prune"))) {
			return "docker " + ops[0] + " " + ops[1] + " removes data"
		}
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
	"timeout": {"-k": true, "-s": true, "--kill-after": true, "--signal": true},
	"nice":    {"-n": true, "--adjustment": true},
	"ionice":  {"-c": true, "-n": true, "-p": true, "-P": true, "-u": true},
	"setsid":  nil,
	"watch":   {"-n": true, "--interval": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true, "--input": true, "--output": true, "--error": true},
}

// skipDecoration drops what only decorates the command: sudo, env and the
// like with their flags, and NAME=value assignments.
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
			if name == "timeout" && len(w) > 0 {
				w = w[1:] // the duration
			}
			continue
		}
		if strings.Contains(name, "=") && !strings.HasPrefix(name, "-") {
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
func (s *Session) flagShellScript(args []string, cwd string) string {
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
				return s.flagBuiltin(args[i+1], cwd)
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
func (s *Session) flagFind(args []string, cwd string) string {
	for i, a := range args {
		switch a {
		case "-delete":
			return "find -delete removes what it finds"
		case "-exec", "-execdir", "-ok", "-okdir":
			if r := s.flagWords(args[i+1:], cwd); r != "" {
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

// tempRoots are the system temp folders, with their symlink-resolved forms.
func tempRoots() []string {
	var roots []string
	var homes []string
	if h, err := os.UserHomeDir(); err == nil && filepath.IsAbs(h) {
		homes = append(homes, filepath.Clean(h))
		if e, err := filepath.EvalSymlinks(h); err == nil {
			homes = append(homes, e)
		}
	}
	// holdsHome: r is the home folder or lies above it, so it holds real work.
	holdsHome := func(r string) bool {
		for _, h := range homes {
			if h == r || strings.HasPrefix(h, strings.TrimSuffix(r, "/")+"/") {
				return true
			}
		}
		return false
	}
	// add keeps a root unless it is "/"; roots from the environment are also
	// dropped when they hold the home folder. The fixed ones (/tmp ...) stay.
	add := func(r string, fromEnv bool) {
		if r == "" || !filepath.IsAbs(r) {
			return
		}
		r = filepath.Clean(r)
		forms := []string{r}
		if e, err := filepath.EvalSymlinks(r); err == nil {
			forms = append(forms, e)
		}
		for _, f := range forms {
			if f == "/" || (fromEnv && holdsHome(f)) {
				return
			}
		}
		roots = append(roots, forms...)
	}
	for _, r := range []string{"/tmp", "/private/tmp", "/var/tmp"} {
		add(r, false)
	}
	for _, r := range []string{os.TempDir(), os.Getenv("TMPDIR")} {
		add(r, true)
	}
	return roots
}

// inTemp says the absolute, cleaned path p lies at least one level below a
// temp root, also once symlinks in it are resolved.
func inTemp(p string) bool {
	below := func(p string) bool {
		for _, r := range tempRoots() {
			if strings.HasPrefix(p, strings.TrimSuffix(r, "/")+"/") {
				return true
			}
		}
		return false
	}
	if !below(p) {
		return false
	}
	if e, err := filepath.EvalSymlinks(p); err == nil {
		return below(e)
	}
	return true
}

// tempTarget says an rm -r target is an absolute (or ~) path under a temp
// root that is not a git checkout. Relative targets never qualify: the working
// directory may itself be a temp folder holding a project.
func tempTarget(t string) bool {
	if t == "" || strings.ContainsAny(t, "$`*?[{") {
		return false
	}
	p := t
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return false
		}
		p = filepath.Join(home, p[1:])
	}
	if !filepath.IsAbs(p) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return false
		}
	}
	p = filepath.Clean(p)
	if !inTemp(p) {
		return false
	}
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return false
	}
	return !gitCheckoutAbove(p)
}

// gitCheckoutAbove says p, or a folder above it up to the temp root, holds a
// .git: p is, or sits inside, a checkout.
func gitCheckoutAbove(p string) bool {
	for d := p; inTemp(d); d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		if filepath.Dir(d) == d {
			break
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
		if !safeTarget(t) && !tempTarget(t) {
			return "rm -r removes " + t
		}
	}
	return ""
}

// safeTarget says a path is a relative one without ".." that lies inside a
// build or cache directory.
func safeTarget(t string) bool {
	if strings.ContainsAny(t, "$`") || strings.HasPrefix(t, "/") || strings.HasPrefix(t, "~") {
		return false
	}
	ok := false
	for _, p := range strings.Split(t, "/") {
		if p == ".." {
			return false
		}
		if safeDirs[p] {
			ok = true
		}
	}
	return ok
}

func (s *Session) flagGit(args []string, cwd string) string {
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
			if f == "--mirror" {
				return "git push --mirror overwrites the remote's refs"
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
	case "filter-branch":
		return "git filter-branch rewrites history"
	case "reset":
		if contains(flags, "--hard") && s.unpushedWork(cwd) {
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
// upstream branch has. When git cannot tell, it counts as work at risk. Git
// runs through GitCommand, so with --sandbox in the session's box.
func (s *Session) unpushedWork(cwd string) bool {
	var boxErr error // git could not be started (no box): never "nothing to lose"
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd, err := s.GitCommand(ctx, cwd, args...)
		if err != nil {
			boxErr = err
			return "", err
		}
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if _, err := run("rev-parse", "--is-inside-work-tree"); err != nil {
		return boxErr != nil // git reset fails here: nothing to lose
	}
	if out, err := run("status", "--porcelain"); err != nil || out != "" {
		return true
	}
	out, err := run("rev-list", "--count", "@{upstream}..HEAD")
	return err != nil || out != "0"
}

// RefuseUnasked makes a flagged command count as declined when no driver can
// be asked, as for a sub-agent.
func (s *Session) RefuseUnasked() { s.refuseUnasked = true }

// ruleTable names the built-in rule behind a reason. flagBuiltin's reasons
// often carry the command's own target, so stats counts list flags by this
// short fixed name instead. The first prefix that matches wins.
var ruleTable = []struct{ prefix, rule string }{
	{"the command could not be parsed", "unparsable command"},
	{"it drops a database object", "drop statement"},
	{"it overwrites ", "overwrite outside cwd"},
	{"dd writes to ", "dd"},
	{"mkfs ", "mkfs"},
	{"shred ", "shred"},
	{"truncate ", "truncate"},
	{"rsync ", "rsync --delete"},
	{"docker ", "docker prune"},
	{"kubectl delete", "kubectl delete"},
	{"terraform destroy", "terraform destroy"},
	{"find -delete", "find -delete"},
	{"rm -r ", "rm -r"},
	{"git push --delete", "git push delete"},
	{"git push --mirror", "git push mirror"},
	{"git push +", "git push force"},
	{"git push :", "git push delete"},
	{"git push ", "git push force"},
	{"git filter-branch", "git filter-branch"},
	{"git reset --hard", "git reset --hard"},
	{"git checkout ", "git checkout"},
	{"git restore ", "git restore"},
	{"git branch -D", "git branch -D"},
	{"git stash ", "git stash drop"},
	{"git clean", "git clean"},
}

// ruleOf is the short fixed rule name for a reason flagBuiltin returned, or
// "" when the reason has none (a new reason must be added to ruleTable).
func ruleOf(reason string) string {
	// "find -exec: <reason of the inner command>" is the inner command's rule.
	if strings.HasPrefix(reason, "find -") {
		if _, inner, ok := strings.Cut(reason, ": "); ok {
			return ruleOf(inner)
		}
	}
	for _, r := range ruleTable {
		if strings.HasPrefix(reason, r.prefix) {
			return r.rule
		}
	}
	return ""
}
