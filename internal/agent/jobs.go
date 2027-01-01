package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chrisophus/studio-agent/internal/decide"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// A background job is a command the agent process starts for the model
// (`studio-agent job start`) and keeps until it ends or the session closes. A
// command cannot keep one itself: with --sandbox each command's box, and
// everything started in it, ends with the command. A job runs in a box of its
// own with the same rules as a command's.
//
// The model does not read a job's output as it comes. The decision model does:
// each new stretch of output is put to it with a few narrow questions (is the
// server ready, did something fail, is it waiting for input, and whatever the
// model asked to be told about). This is what the decision model is for: the
// output is long and keeps coming, so sending it to the main model would be
// slow, would cost a call each time and would break its prompt cache, yet it
// needs reading, not a comparison. An answer above its threshold, and the
// job's exit, become a notice: the next status line carries it, a prompt
// that starts carries those that came while the agent was idle, and
// `studio-agent job wait` returns on one.

// jobQuestions are put to the decision model about a job's new output. Each,
// once flagged, is not asked again for that job.
var jobQuestions = []decide.Question{
	{Name: "ready", Ask: "Does this output show that a server or long-running program has finished starting and is now ready (listening on a port, serving, or watching for changes)?"},
	{Name: "failure", Ask: "Does this output show a failure the agent should act on now: an error that stops the program or the build, a crash, a panic, or failing tests?"},
	{Name: "input", Ask: "Does this output end with the program waiting for a person to type something (a prompt, a question, a confirmation or a password)?"},
}

// jobThreshold is the probability above which an answer becomes a notice.
const jobThreshold = 0.7

// How the watcher batches output: it judges once output has been quiet for
// jobQuiet, or jobMaxWait after the first unjudged output if it keeps
// coming, and at most every jobMinGap. Output not yet judged when the job
// exits is judged before the exit is told.
var (
	jobQuiet   = 2 * time.Second
	jobMaxWait = 5 * time.Second
	jobMinGap  = 3 * time.Second
)

const (
	// jobEvidence is how much of the newest unjudged output is judged.
	jobEvidence = 4000
	// jobTail is how much of a job's latest output a notice shows.
	jobTail = 800
	// subTail is that for a sub-agent's job, whose output is the reply the
	// model is waiting for.
	subTail = 8000
	// maxJobs is how many jobs may run at once.
	maxJobs = 8
)

type job struct {
	id      int
	name    string
	command string
	watch   string
	// sub: a sub-agent is at work in it. Its output is the sub-agent's reply,
	// which the notice of its exit gives the model, so the decision model does
	// not read it: a reply that reports a failure is not one.
	sub     bool
	log     string
	cmd     *exec.Cmd
	started time.Time
	// told: a turn that ended while the job ran has been reminded of it
	// (guarded by the job set's mutex).
	told bool
	done chan struct{}
	// drained is closed when the output pipe has reached EOF: later than done
	// while a background process still holds it.
	drained chan struct{}
	// watched is closed when the watcher has returned, so that no judgment
	// (which writes to the session's transcript) is under way after a stop.
	watched chan struct{}
	// rd is the read end of the output pipe, closed to end the copy.
	rd   *os.File
	kick chan struct{}

	mu      sync.Mutex
	pending []byte // output not yet judged
	tail    []byte // the latest output, up to 4 times tailMax
	flagged map[string]bool
	exit    int
	ended   time.Time
	// stopped is set when the model stopped the job: its exit is no news.
	stopped bool
	// endSeq is the job set's turn count when the job ended (guarded by the
	// job set's mutex).
	endSeq int
}

// notice is one thing a job's watcher wants the model to know.
type notice struct {
	job       int
	text      string
	delivered bool
	// seq is the number of turns that had ended when it was delivered.
	seq int
	// quiet: news the user made (a stop), which rides with the next prompt
	// but does not wake the agent.
	quiet bool
}

// jobSet is a session's jobs and their notices.
type jobSet struct {
	mu   sync.Mutex
	next int
	jobs []*job
	// starting is jobs whose slot is reserved and whose Start is not done.
	starting int
	notices  []notice
	// turns counts the turns that have ended; a job is done once one has
	// ended after the model heard of its end.
	turns int
	// changed is closed, and replaced, when a notice is added.
	changed chan struct{}
}

func (j *job) Write(p []byte) (int, error) {
	j.mu.Lock()
	j.pending = appendCapped(j.pending, p, jobEvidence*4)
	j.tail = appendCapped(j.tail, p, j.tailMax()*4)
	j.mu.Unlock()
	select {
	case j.kick <- struct{}{}:
	default:
	}
	return len(p), nil
}

func appendCapped(b, p []byte, max int) []byte {
	b = append(b, p...)
	if len(b) > max {
		b = append([]byte(nil), b[len(b)-max:]...)
	}
	return b
}

func (j *job) running() bool {
	select {
	case <-j.done:
		return false
	default:
		return true
	}
}

// draining says the output pipe is still open: a process the job started
// is alive, even if bash has exited.
func (j *job) draining() bool {
	select {
	case <-j.drained:
		return false
	default:
		return true
	}
}

func (j *job) label() string {
	if j.name != "" {
		return fmt.Sprintf("job %d (%s)", j.id, j.name)
	}
	return fmt.Sprintf("job %d", j.id)
}

// tailMax is how much of the job's latest output a notice shows.
func (j *job) tailMax() int {
	if j.sub {
		return subTail
	}
	return jobTail
}

// lastLines is the end of the job's output, at most tailMax bytes, from a
// line start where there is one.
func (j *job) lastLines() string {
	j.mu.Lock()
	t := string(j.tail)
	j.mu.Unlock()
	return lastLinesOf(t, j.tailMax())
}

// failureLine picks out lines a person would point at in a failure. It only
// chooses what a notice shows; the decision model has judged the output.
var failureLine = regexp.MustCompile(`(?i)\b(fail(ed|ure)?|error|panic|fatal|exception|traceback)\b`)

// telling is what a notice shows of output the decision model judged: the
// lines that look like a failure (up to 12, with the line after each), else
// its last lines.
func telling(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	var pick []string
	for i, l := range lines {
		if failureLine.MatchString(l) {
			pick = append(pick, l)
			if i+1 < len(lines) && !failureLine.MatchString(lines[i+1]) {
				pick = append(pick, lines[i+1])
			}
			if len(pick) >= 12 {
				break
			}
		}
	}
	if len(pick) == 0 {
		return lastLinesOf(out, jobTail)
	}
	return lastLinesOf(strings.Join(pick, "\n"), jobTail)
}

func lastLinesOf(t string, max int) string {
	if len(t) > max {
		t = t[len(t)-max:]
		if i := strings.IndexByte(t, '\n'); i >= 0 && i < len(t)-1 {
			t = t[i+1:]
		}
	}
	return strings.TrimRight(t, "\n")
}

func (s *Session) jobSet() *jobSet {
	s.jobsOnce.Do(func() { s.jobs = &jobSet{changed: make(chan struct{})} })
	return s.jobs
}

// addNotice records a notice for the model, with the job's last lines.
func (s *Session) addNotice(j *job, what string) { s.addNoticeWith(j, what, "") }

// addNoticeWith records a notice that shows the end of judged, the output
// the decision model read, or the job's last lines when judged is "".
func (s *Session) addNoticeWith(j *job, what, judged string) {
	text := fmt.Sprintf("%s `%s`: %s", j.label(), oneLine(j.command, 80), what)
	t := j.lastLines()
	if judged != "" {
		t = telling(judged)
	}
	if t != "" {
		text += "\n" + indent(t)
	}
	text += "\nFull output: " + sessionRef(j.log)
	js := s.jobSet()
	js.mu.Lock()
	js.notices = append(js.notices, notice{job: j.id, text: text})
	close(js.changed)
	js.changed = make(chan struct{})
	js.mu.Unlock()
	s.mcpEvent("job", map[string]any{"id": j.id, "notice": what})
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = CutBytes(s, n-3) + "..."
	}
	return s
}

func indent(s string) string {
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

// takeNotices returns the notices not yet given to the model, and marks
// them given. id, when not 0, takes only that job's.
func (s *Session) takeNotices(id int) []string {
	js := s.jobSet()
	js.mu.Lock()
	defer js.mu.Unlock()
	var out []string
	for i := range js.notices {
		n := &js.notices[i]
		if n.delivered || (id != 0 && n.job != id) {
			continue
		}
		n.delivered, n.seq = true, js.turns
		out = append(out, n.text)
	}
	return out
}

// HasJobNotices says whether a background job has news the model has not
// been given. A driver that finds the session idle with news waiting starts a
// turn, so the model hears of it without the user typing.
func (s *Session) HasJobNotices() bool {
	js := s.jobSet()
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, n := range js.notices {
		if !n.delivered && !n.quiet {
			return true
		}
	}
	return false
}

// JobsChanged is closed when a job next has news.
func (s *Session) JobsChanged() <-chan struct{} {
	js := s.jobSet()
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.changed
}

// jobNote is the notices for the next status line, or "".
func (s *Session) jobNote() string {
	ns := s.takeNotices(0)
	if len(ns) == 0 {
		return ""
	}
	return "[harness] Background jobs:\n" + strings.Join(ns, "\n") + "\n"
}

// startJob starts command in a box of its own (with --sandbox) in dir.
func (s *Session) startJob(name, command, watch, dir string) (*job, error) {
	return s.launchJob(&job{name: name, command: command, watch: strings.TrimSpace(watch)}, dir)
}

// begin fills in what every job starts with.
func (j *job) begin(id int, log string) {
	j.id, j.log, j.started = id, log, time.Now()
	j.done, j.drained, j.watched = make(chan struct{}), make(chan struct{}), make(chan struct{})
	j.kick, j.flagged = make(chan struct{}, 1), map[string]bool{}
}

// launchJob starts j, whose name, command, watch and sub are set.
func (s *Session) launchJob(j *job, dir string) (*job, error) {
	if strings.TrimSpace(j.command) == "" {
		return nil, errors.New("no command to run")
	}
	if dir == "" {
		dir = s.Meta.Cwd
	}
	js := s.jobSet()
	js.mu.Lock()
	running := 0
	for _, j := range js.jobs {
		if j.running() || j.draining() {
			running++
		}
	}
	running += js.starting
	if running >= maxJobs {
		js.mu.Unlock()
		return nil, fmt.Errorf("%d jobs are running already: stop one first (studio-agent job stop <id>)", running)
	}
	js.next++
	id := js.next
	js.starting++
	js.mu.Unlock()
	release := func() {
		js.mu.Lock()
		js.starting--
		js.mu.Unlock()
	}

	logPath := filepath.Join(s.Dir, "jobs", fmt.Sprintf("%d.log", id))
	f, err := createFile(s.Dir, filepath.Join("jobs", fmt.Sprintf("%d.log", id)), 0o600)
	if err != nil {
		release()
		return nil, err
	}
	j.begin(id, logPath)
	bx := s.jobBox()
	argv := append(bx.prefix(), "bash")
	argv = append(argv, bashArgs(j.command, agentDir())...)
	// Not the prompt's context: the job outlives the command that started it.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = s.env()
	out := &teeWriter{f: f, j: j}
	// The command's output goes to a pipe of our own, an *os.File, so that
	// cmd.Wait returns when bash exits, not when the last background process
	// that holds the pipe does. A goroutine copies it until EOF.
	pr, pw, err := os.Pipe()
	if err != nil {
		f.Close()
		release()
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = pw, pw
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	bx.attach(cmd)
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		f.Close()
		release()
		return nil, fmt.Errorf("starting the job: %w", err)
	}
	pw.Close()
	j.cmd = cmd
	j.rd = pr
	js.mu.Lock()
	js.jobs = append(js.jobs, j)
	js.starting--
	js.mu.Unlock()
	go func() {
		_, _ = io.Copy(out, pr)
		pr.Close()
		f.Close()
		close(j.drained)
	}()
	s.mcpEvent("job", map[string]any{"id": id, "started": true, "watch": j.watch != "", "decision": s.cfg.Decision != nil})
	go s.reapJob(j, cmd.Wait)
	go s.watchJob(j, jobQuiet, jobMaxWait, jobMinGap)
	return j, nil
}

// reapJob waits for the job's process with wait, then reports its exit.
func (s *Session) reapJob(j *job, wait func() error) {
	err := wait()
	// Output bash wrote before it exited is in the pipe: let it reach the
	// watcher before the exit is judged, but do not wait for a
	// background process that keeps the pipe open.
	select {
	case <-j.drained:
	case <-time.After(100 * time.Millisecond):
	}
	code := 0
	if err != nil {
		code = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	j.mu.Lock()
	j.exit = code
	j.ended = time.Now()
	stopped := j.stopped
	j.mu.Unlock()
	js := s.jobSet()
	js.mu.Lock()
	j.endSeq = js.turns
	js.mu.Unlock()
	if !stopped {
		// What the watcher had not judged yet (a failure halfway through
		// a test run) comes before the exit, which shows only the end.
		s.judgeJob(j)
		// Before done is closed, so whoever sees it ended finds the notice.
		s.addNotice(j, fmt.Sprintf("exited with code %d after %s", code, time.Since(j.started).Round(time.Second)))
	}
	close(j.done)
}

// adoptJob turns a command that runs in the foreground (and is writing to
// logPath) into a job: when the user moves it to the background, or when it
// reached its timeout of timedOutS seconds with a sub-agent at work in it. waitc
// delivers the result of cmd.Wait.
func (s *Session) adoptJob(cmd *exec.Cmd, waitc <-chan error, command, logPath string, log *os.File, timedOutS int) (string, error) {
	js := s.jobSet()
	js.mu.Lock()
	running := js.starting
	for _, j := range js.jobs {
		if j.running() || j.draining() {
			running++
		}
	}
	if running >= maxJobs {
		js.mu.Unlock()
		return "", fmt.Errorf("%d jobs are running already", running)
	}
	js.next++
	id := js.next
	j := &job{command: command, cmd: cmd, sub: timedOutS > 0}
	j.begin(id, logPath)
	js.jobs = append(js.jobs, j)
	js.mu.Unlock()
	exited := make(chan struct{})
	go tailInto(j, log, exited)
	started := map[string]any{"id": id, "started": true, "backgrounded": true}
	if timedOutS > 0 {
		started["timed_out"] = true
	}
	s.mcpEvent("job", started)
	go s.reapJob(j, func() error { err := <-waitc; close(exited); return err })
	go s.watchJob(j, jobQuiet, jobMaxWait, jobMinGap)
	if timedOutS > 0 {
		return fmt.Sprintf("[timed out after %ds with a sub-agent still at work, so the command was not killed but moved to the background as job %d; its output so far is above. You are told when it ends, with the sub-agent's reply, in a [harness] note after your command results or when `studio-agent job wait %d` returns. Carry on with work that does not need it. %s]", timedOutS, id, id, s.jobLife(id)), nil
	}
	return fmt.Sprintf("[moved to the background as job %d by the user, so the turn can go on: it keeps running, and its output so far is above. You are told when it exits, even if your turn has ended by then. Carry on with work that does not need its result, or end your turn; do not `studio-agent job wait %d` on it unless nothing else can go on. `studio-agent job stop %d` stops it.]", id, id, id), nil
}

// jobLife says how long job id lasts, which depends on the driver.
func (s *Session) jobLife(id int) string {
	end := "this agent process ends, which under some drivers (`studio-agent run`, Sandbox Studio) is the end of your turn"
	if s.EndsWithTurn {
		end = "your turn ends, which ends this agent process"
	}
	return fmt.Sprintf("It runs until it exits, `studio-agent job stop %d`, or %s: `job wait` for any result you need before you finish.", id, end)
}

// tailInto feeds what a command writes to f, the log it made and still has open,
// to the job's watcher, until exited is closed and the file is read to its end;
// then it closes f and j.drained. It reads at its own offset: the command's
// output goes through the same open file description.
func tailInto(j *job, f *os.File, exited <-chan struct{}) {
	defer close(j.drained)
	defer f.Close()
	buf := make([]byte, 32<<10)
	var off int64
	read := func() int {
		n, _ := f.ReadAt(buf, off)
		off += int64(n)
		return n
	}
	for {
		if n := read(); n > 0 {
			_, _ = j.Write(buf[:n])
			continue
		}
		select {
		case <-exited:
			for {
				n := read()
				if n == 0 {
					return
				}
				_, _ = j.Write(buf[:n])
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// RunningJobs describes the jobs still running, one line each: what the TUI
// tells the user before it quits, since closing the session stops them.
func (s *Session) RunningJobs() []string {
	js := s.jobSet()
	js.mu.Lock()
	jobs := slices.Clone(js.jobs)
	js.mu.Unlock()
	var out []string
	for _, j := range jobs {
		if j.running() {
			out = append(out, j.label()+": "+oneLine(j.command, 60))
		}
	}
	return out
}

// teeWriter writes a job's output to its log and to its watcher.
type teeWriter struct {
	mu sync.Mutex
	f  *os.File
	j  *job
}

func (w *teeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = w.f.Write(p)
	return w.j.Write(p)
}

// watchJob judges a job's output as it comes, until the job ends.
func (s *Session) watchJob(j *job, quiet, maxWait, minGap time.Duration) {
	defer close(j.watched)
	if s.cfg.Decision == nil || j.sub {
		return
	}
	var first, last time.Time
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	for {
		select {
		case <-j.drained:
			timer.Stop()
			return
		case <-j.kick:
			now := time.Now()
			if first.IsZero() {
				first = now
			}
			wait := quiet
			if d := first.Add(maxWait).Sub(now); d < wait {
				wait = d
			}
			if d := last.Add(minGap).Sub(now); d > wait {
				wait = d
			}
			if wait < 0 {
				wait = 0
			}
			timer.Reset(wait)
		case <-timer.C:
			first, last = time.Time{}, time.Now()
			s.judgeJob(j)
		}
	}
}

// judgeJob puts the job's unjudged output to the decision model.
func (s *Session) judgeJob(j *job) {
	if s.cfg.Decision == nil || j.sub {
		return
	}
	j.mu.Lock()
	out := string(j.pending)
	j.pending = nil
	var qs []decide.Question
	for _, q := range jobQuestions {
		if !j.flagged[q.Name] {
			qs = append(qs, q)
		}
	}
	if j.watch != "" && !j.flagged["watch"] {
		qs = append(qs, decide.Question{Name: "watch", Ask: "Does this output show the following? " + j.watch})
	}
	j.mu.Unlock()
	if strings.TrimSpace(out) == "" || len(qs) == 0 {
		return
	}
	if len(out) > jobEvidence {
		out = out[len(out)-jobEvidence:]
	}
	evidence := fmt.Sprintf("A background job a coding agent started.\nCommand: %s\n\nIts newest output:\n%s", j.command, out)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	probs, tokens, err := decide.Ask(ctx, *s.cfg.Decision, evidence, qs)
	charge(s.Dir, "job_watch", s.cfg.Decision.Model, llm.Usage{In: tokens}, float64(tokens)*s.cfg.Decision.PerM/1e6, err, map[string]any{"job": j.id})
	if err != nil {
		// Put the output back in front of what came since, so the next
		// judgment covers it.
		j.mu.Lock()
		back := append([]byte(out), j.pending...)
		if len(back) > jobEvidence*4 {
			back = append([]byte(nil), back[len(back)-jobEvidence*4:]...)
		}
		j.pending = back
		j.mu.Unlock()
		s.mcpEvent("job", map[string]any{"id": j.id, "watch_error": err.Error()})
		return
	}
	// What one stretch of output showed is one notice.
	var seen []string
	for _, q := range qs {
		p := probs[q.Name]
		if p < jobThreshold {
			continue
		}
		j.mu.Lock()
		j.flagged[q.Name] = true
		j.mu.Unlock()
		what := map[string]string{
			"ready":   "looks ready",
			"failure": "shows a failure",
			"input":   "looks like it is waiting for input",
			"watch":   "shows what you asked to be told about (" + j.watch + ")",
		}[q.Name]
		seen = append(seen, fmt.Sprintf("%s (p %.2f)", what, p))
	}
	if len(seen) > 0 {
		s.addNoticeWith(j, strings.Join(seen, "; ")+", says the decision model", out)
	}
}

func (s *Session) findJob(id int) *job {
	js := s.jobSet()
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.jobs {
		if j.id == id {
			return j
		}
	}
	return nil
}

// stopJob ends a job and everything it started, and waits for it.
func stopJob(j *job) {
	if !j.running() && !j.draining() {
		<-j.watched
		return
	}
	j.mu.Lock()
	j.stopped = true
	j.mu.Unlock()
	_ = syscall.Kill(-j.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-j.drained:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-j.cmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-j.drained:
		case <-time.After(2 * time.Second):
			// A process that left the group (setsid) still holds the pipe:
			// stop reading it rather than wait for it.
			if j.rd != nil {
				j.rd.Close()
			}
			<-j.drained
		}
	}
	<-j.done
	<-j.watched
}

// closeJobs ends the session's jobs.
func (s *Session) closeJobs() {
	js := s.jobSet()
	js.mu.Lock()
	jobs := slices.Clone(js.jobs)
	js.mu.Unlock()
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() { defer wg.Done(); stopJob(j) }()
	}
	wg.Wait()
}

// waitJob waits until a notice comes that the model has not seen (of job id,
// or of any job when id is 0), or timeout. It returns the notices.
func (s *Session) waitJob(ctx context.Context, id int, timeout time.Duration) ([]string, error) {
	var only *job
	if id != 0 {
		if only = s.findJob(id); only == nil {
			return nil, fmt.Errorf("no job %d", id)
		}
	}
	deadline := time.After(timeout)
	for {
		js := s.jobSet()
		js.mu.Lock()
		changed := js.changed
		js.mu.Unlock()
		if ns := s.takeNotices(id); len(ns) > 0 {
			return ns, nil
		}
		if id == 0 && !s.anyJobRunning() {
			return nil, errors.New("no job is running, and none has news")
		}
		if only != nil && !only.running() {
			only.mu.Lock()
			code := only.exit
			only.mu.Unlock()
			return nil, fmt.Errorf("%s has ended (exit %d) and has no news since", only.label(), code)
		}
		select {
		case <-changed:
		case <-deadline:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *Session) anyJobRunning() bool {
	js := s.jobSet()
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.jobs {
		if j.running() {
			return true
		}
	}
	return false
}

// runningJobsNote is said to a model that ends its turn with jobs running:
// under a driver that starts the agent for one turn they end with it, and
// the agent cannot tell which driver it has. Each job is named once, the
// first time a turn ends while it runs; it is "" when every running job has
// been told about already.
func (s *Session) runningJobsNote() string {
	js := s.jobSet()
	js.mu.Lock()
	var names []string
	for _, j := range js.jobs {
		if j.running() && !j.told {
			j.told = true
			names = append(names, j.label())
		}
	}
	js.mu.Unlock()
	if len(names) == 0 {
		return ""
	}
	verb := "is"
	if len(names) > 1 {
		verb = "are"
	}
	if s.EndsWithTurn {
		return "[harness] You are ending your turn while " + strings.Join(names, ", ") + " " + verb + " still running. " +
			"This agent process ends with your turn, and its jobs with it. " +
			"If you need a job's result, `" + selfName() + " job wait` now; otherwise say in your reply that it will be stopped.\n"
	}
	return "[harness] You are ending your turn while " + strings.Join(names, ", ") + " " + verb + " still running. " +
		"A job lasts only as long as this agent process, and some drivers (`studio-agent run`, Sandbox Studio) end it when your turn ends. " +
		"If you need a job's result, `" + selfName() + " job wait`; if you are done with it, `job stop` it; if it should keep running, say so in your reply.\n"
}

// runJob answers `studio-agent job ...`.
func (s *Session) runJob(ctx context.Context, req HelperRequest) HelperResult {
	switch req.Kind {
	case "job_start":
		// A job runs a command like any other, so it passes the same gate;
		// with no prompt running or no one to ask, a flagged one is refused.
		s.promptMu.Lock()
		ev := Events{}
		if s.promptEv != nil {
			ev = *s.promptEv
		}
		s.promptMu.Unlock()
		dir := req.Cwd
		if dir == "" {
			dir = s.Meta.Cwd
		}
		refused, note := s.gateAs(ctx, llm.ToolCall{ID: fmt.Sprintf("job-%d", s.jobAsks.Add(1)), Command: req.Text}, ev, true, dir)
		if refused != "" {
			return HelperResult{Error: refused}
		}
		j, err := s.startJob(req.Name, req.Text, req.Watch, req.Cwd)
		if err != nil {
			return HelperResult{Error: err.Error()}
		}
		var b strings.Builder
		if note != "" {
			b.WriteString(note + "\n")
		}
		fmt.Fprintf(&b, "%s started; output goes to %s\n", j.label(), sessionRef(j.log))
		if s.cfg.Decision != nil {
			b.WriteString("A decision model reads its output as it comes. You are told, in a [harness] note after your command results or when `studio-agent job wait` returns, when it looks ready, shows a failure, waits for input")
			if j.watch != "" {
				b.WriteString(", or shows: " + j.watch)
			}
			b.WriteString("; and when it exits.\n")
		} else {
			b.WriteString("No decision model is configured, so you are told only when it exits; read its log for the rest.\n")
		}
		b.WriteString(s.jobLife(j.id) + "\n")
		return HelperResult{Stdout: b.String()}
	case "job_list":
		js := s.jobSet()
		js.mu.Lock()
		jobs := slices.Clone(js.jobs)
		js.mu.Unlock()
		if len(jobs) == 0 {
			return HelperResult{Stdout: "no jobs\n"}
		}
		var b strings.Builder
		for _, j := range jobs {
			state := "running " + time.Since(j.started).Round(time.Second).String()
			if !j.running() {
				j.mu.Lock()
				state = fmt.Sprintf("exited %d", j.exit)
				j.mu.Unlock()
				if j.draining() {
					state += ", background process still running"
				}
			}
			fmt.Fprintf(&b, "%d\t%s\t%s\t%s\t%s\n", j.id, state, j.name, oneLine(j.command, 60), sessionRef(j.log))
		}
		return HelperResult{Stdout: b.String()}
	case "job_stop":
		j := s.findJob(req.ID)
		if j == nil {
			return HelperResult{Error: fmt.Sprintf("no job %d", req.ID)}
		}
		stopJob(j)
		j.mu.Lock()
		code := j.exit
		j.mu.Unlock()
		return HelperResult{Stdout: fmt.Sprintf("%s stopped (exit %d)\n", j.label(), code)}
	case "job_wait":
		t := time.Duration(req.TimeoutS) * time.Second
		if t <= 0 {
			t = 10 * time.Minute
		}
		ns, err := s.waitJob(ctx, req.ID, t)
		if err != nil {
			return HelperResult{Error: err.Error()}
		}
		if len(ns) == 0 {
			return HelperResult{Stdout: fmt.Sprintf("nothing to report after %s\n", t)}
		}
		return HelperResult{Stdout: strings.Join(ns, "\n") + "\n"}
	}
	return HelperResult{Error: "unknown job request " + req.Kind}
}

// JobDetail is what a client shows of one job: its state, how long it has
// run, the command and the end of its output.
type JobDetail struct {
	ID      int     `json:"id"`
	Name    string  `json:"name,omitempty"`
	Command string  `json:"command"`
	Watch   string  `json:"watch,omitempty"`
	State   string  `json:"state"` // "running", "exited", "stopped"
	Exit    int     `json:"exit"`
	Seconds float64 `json:"seconds"`
	// Draining: bash has exited but a process it started still holds the output.
	Draining bool   `json:"draining,omitempty"`
	Log      string `json:"log"`
	// Done: the job has ended, the model has been given its end and the turn
	// that got the news has ended, or the user stopped it. Clients leave a
	// done job out of their lists; the job and its log remain.
	Done bool `json:"done,omitempty"`
	// Output is the end of the job's log, at most jobDetailBytes, from a line start.
	Output string `json:"output"`
}

// jobDetailBytes is how much of a job's log JobDetails returns.
const jobDetailBytes = 16 << 10

// JobDetails describes the session's jobs, oldest first, with the end of
// each one's output when output is true.
func (s *Session) JobDetails(output bool) []JobDetail {
	js := s.jobSet()
	js.mu.Lock()
	jobs := slices.Clone(js.jobs)
	js.mu.Unlock()
	out := []JobDetail{}
	for _, j := range jobs {
		d := JobDetail{ID: j.id, Name: j.name, Command: j.command, Watch: j.watch, Log: j.log, State: "running"}
		end := time.Now()
		if !j.running() {
			j.mu.Lock()
			d.Exit, d.State = j.exit, "exited"
			if j.stopped {
				d.State = "stopped"
			}
			end = j.ended
			j.mu.Unlock()
			d.Draining = j.draining()
		}
		d.Seconds = end.Sub(j.started).Seconds()
		d.Done = d.State != "running" && !d.Draining && s.jobHeard(j)
		if output {
			d.Output = s.jobLogTail(j)
		}
		out = append(out, d)
	}
	return out
}

// jobHeard says whether an ended job's news is dealt with: none of its
// notices wait for the model, and a turn has ended since the model got the
// last one (or since the job ended, when there was none). A stop by the user
// is no news to wait for.
func (s *Session) jobHeard(j *job) bool {
	js := s.jobSet()
	js.mu.Lock()
	defer js.mu.Unlock()
	after := j.endSeq
	for _, n := range js.notices {
		if n.job != j.id {
			continue
		}
		if n.quiet {
			return true
		}
		if !n.delivered {
			return false
		}
		after = max(after, n.seq)
	}
	return js.turns > after
}

// turnEnded counts a finished turn, for jobHeard.
func (s *Session) turnEnded() {
	js := s.jobSet()
	js.mu.Lock()
	js.turns++
	js.mu.Unlock()
}

// jobLogTail is the end of the job's log. A log that cannot be read safely (a
// link or a file with several names in its place) shows as an error, not as an
// empty output; one that is not there yet shows as "".
func (s *Session) jobLogTail(j *job) string {
	rel, err := filepath.Rel(s.Dir, j.log)
	if err == nil && !filepath.IsLocal(rel) {
		err = fmt.Errorf("%s is outside the session directory", j.log)
	}
	if err != nil {
		return readFailed(err)
	}
	t, err := tailOfFile(s.Dir, rel, jobDetailBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		return readFailed(err)
	}
	return t
}

// tailOfFile is the last max bytes of base/rel, from a line start where
// there is one.
func tailOfFile(base, rel string, limit int64) (string, error) {
	f, err := openIn(base, rel)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	from := max(st.Size()-limit, 0)
	b := make([]byte, st.Size()-from)
	n, _ := f.ReadAt(b, from)
	t := string(b[:n])
	if from > 0 {
		if i := strings.IndexByte(t, '\n'); i >= 0 && i < len(t)-1 {
			t = t[i+1:]
		}
	}
	return strings.TrimRight(t, "\n"), nil
}

// StopJobByUser stops job id for the person at the client. Unlike a stop by
// the model, which asked for it, the model is told, with the next prompt; the
// stop does not start a turn of its own.
func (s *Session) StopJobByUser(id int) error {
	j := s.findJob(id)
	if j == nil {
		return fmt.Errorf("no job %d", id)
	}
	if !j.running() && !j.draining() {
		return fmt.Errorf("%s is not running", j.label())
	}
	stopJob(j)
	js := s.jobSet()
	js.mu.Lock()
	js.notices = append(js.notices, notice{job: j.id, quiet: true,
		text: fmt.Sprintf("%s `%s`: stopped by the user\nFull output: %s", j.label(), oneLine(j.command, 80), sessionRef(j.log))})
	js.mu.Unlock()
	s.mcpEvent("job", map[string]any{"id": j.id, "notice": "stopped by the user"})
	return nil
}

// ShellJoin is the shell command that runs args[0] with the other args, each
// quoted so that it reaches the program whole.
func ShellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

func shellQuote(a string) string {
	if a != "" && strings.IndexFunc(a, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@%", r))
	}) < 0 {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}
