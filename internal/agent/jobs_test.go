package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// fastWatch makes the job watcher judge output soon after it comes.
func fastWatch(t *testing.T) {
	q, m, g := jobQuiet, jobMaxWait, jobMinGap
	jobQuiet, jobMaxWait, jobMinGap = 100*time.Millisecond, 300*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { jobQuiet, jobMaxWait, jobMinGap = q, m, g })
}

func jobSession(t *testing.T, d *fakellm.Decisions) *Session {
	t.Helper()
	s, err := New(guidedConfig(t, fakellm.New(t), nil, d), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestJobWaitReturnsWhenTheDecisionModelSaysReady(t *testing.T) {
	fastWatch(t)
	d := fakellm.NewDecisions(t, map[string]float64{"ready": 0.95})
	s := jobSession(t, d)
	res := s.runJob(context.Background(), HelperRequest{Kind: "job_start", Name: "web", Text: "echo listening on :8080; exec sleep 60"})
	if res.Error != "" || !strings.Contains(res.Stdout, "job 1 (web) started") {
		t.Fatalf("start: %+v", res)
	}
	got := s.runJob(context.Background(), HelperRequest{Kind: "job_wait", ID: 1, TimeoutS: 10})
	if got.Error != "" || !strings.Contains(got.Stdout, "looks ready") || !strings.Contains(got.Stdout, "listening on :8080") {
		t.Fatalf("wait: %+v", got)
	}
	inputs, _ := d.Calls()
	if len(inputs) == 0 || !strings.Contains(inputs[0], "listening on :8080") || !strings.Contains(inputs[0], "exec sleep 60") {
		t.Errorf("the decision model was not shown the command and its output: %q", inputs)
	}
	if note := s.jobNote(); note != "" {
		t.Errorf("a notice job wait returned comes again in the status line: %q", note)
	}
	if j := s.findJob(1); !j.running() {
		t.Error("the job ended")
	}
	if strings.Contains(s.runJob(context.Background(), HelperRequest{Kind: "job_list"}).Stdout, "running") == false {
		t.Error("job list does not show it running")
	}
}

func TestAFlaggedQuestionIsNotAskedAgain(t *testing.T) {
	fastWatch(t)
	d := fakellm.NewDecisions(t, map[string]float64{"ready": 0.95})
	s := jobSession(t, d)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "echo up; sleep 1; echo more; exec sleep 60"})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, names := d.Calls(); len(names) >= 2 {
			if slices.Contains(names[1], "ready") {
				t.Errorf("ready was asked again: %v", names)
			}
			if !slices.Contains(names[1], "failure") {
				t.Errorf("the other questions were not asked again: %v", names)
			}
			break
		}
		if time.Now().After(deadline) {
			_, names := d.Calls()
			t.Fatalf("the second output was not judged: %v", names)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if ns := s.takeNotices(0); len(ns) != 1 {
		t.Errorf("notices = %q, want one", ns)
	}
}

func TestAJobsExitReachesTheNextStatusLineAndPrompt(t *testing.T) {
	s := jobSession(t, nil) // no decision model: only the exit is news
	res := s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "echo built; exit 3"})
	if !strings.Contains(res.Stdout, "told only when it exits") {
		t.Errorf("start does not say what it will be told: %q", res.Stdout)
	}
	<-s.findJob(1).done
	note := s.jobNote()
	if !strings.Contains(note, "exited with code 3") || !strings.Contains(note, "built") || !strings.Contains(note, "jobs/1.log") {
		t.Fatalf("note = %q", note)
	}
	if again := s.jobNote(); again != "" {
		t.Errorf("the notice came twice: %q", again)
	}

	// One that ends while the agent is idle comes with the next prompt.
	f := fakellm.New(t, fakellm.Step{Text: "ok"})
	s2, err := New(guidedConfig(t, f, nil, nil), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s2.Close)
	s2.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "echo migrated; exit 0"})
	<-s2.findJob(1).done
	if _, err := s2.Prompt(context.Background(), "what happened?", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if msgs := strings.Join(f.Messages(0), "\n"); !strings.Contains(msgs, "what happened?") || !strings.Contains(msgs, "exited with code 0") {
		t.Errorf("the prompt lacks the job's news:\n%s", msgs)
	}
}

func TestJobStopAndWaitOnAnEndedJob(t *testing.T) {
	s := jobSession(t, nil)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "exec sleep 60"})
	res := s.runJob(context.Background(), HelperRequest{Kind: "job_stop", ID: 1})
	if res.Error != "" || !strings.Contains(res.Stdout, "stopped") {
		t.Fatalf("stop: %+v", res)
	}
	if note := s.jobNote(); note != "" {
		t.Errorf("a job the model stopped is news: %q", note)
	}
	if w := s.runJob(context.Background(), HelperRequest{Kind: "job_wait", ID: 1, TimeoutS: 5}); !strings.Contains(w.Error, "has ended") {
		t.Errorf("wait on an ended job: %+v", w)
	}
	if w := s.runJob(context.Background(), HelperRequest{Kind: "job_wait", TimeoutS: 5}); !strings.Contains(w.Error, "no job is running") {
		t.Errorf("wait with nothing running: %+v", w)
	}
	if w := s.runJob(context.Background(), HelperRequest{Kind: "job_stop", ID: 9}); !strings.Contains(w.Error, "no job 9") {
		t.Errorf("stop of a job that does not exist: %+v", w)
	}
}

// Under --sandbox a job outlives the command that started it, keeps the
// box's rules, and ends with the session.
func TestSandboxedJobOutlivesItsCommand(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	secret := filepath.Join(home, "secret.txt")
	mustWrite(t, secret, "do not read")
	s := sandboxSession(t, proj)
	t.Cleanup(s.Close)
	res := s.runJob(context.Background(), HelperRequest{Kind: "job_start",
		Text: "cat " + secret + " > seen.txt 2>&1; touch " + filepath.Join(home, "made.txt") + " 2>/dev/null; while :; do date +%s%N > tick; sleep 0.1; done"})
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	if out, exit := runIn(t, s, "true"); exit != 0 {
		t.Fatalf("a command: %s", out)
	}
	tick := filepath.Join(proj, "tick")
	// Poll rather than assume a fixed delay: the job writes tick every 100ms,
	// but a loaded machine can take longer to start the box and the first tick.
	var a, b []byte
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if a, _ = os.ReadFile(tick); len(a) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for time.Now().Before(deadline) {
		if b, _ = os.ReadFile(tick); len(b) > 0 && string(b) != string(a) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(a) == 0 || string(a) == string(b) {
		t.Fatalf("the job is not running after a command ended: %q, %q", a, b)
	}
	if seen, _ := os.ReadFile(filepath.Join(proj, "seen.txt")); strings.Contains(string(seen), "do not read") {
		t.Errorf("the job read a file the box hides: %q", seen)
	}
	if _, err := os.Stat(filepath.Join(home, "made.txt")); err == nil {
		t.Error("the job wrote into the host's home")
	}
	pid := s.findJob(1).cmd.Process.Pid
	s.Close()
	if err := syscall.Kill(pid, 0); err == nil {
		t.Error("the job still runs after Close")
	}
}

func TestAboutSaysWhatTheSessionHas(t *testing.T) {
	d := fakellm.NewDecisions(t, nil)
	s := jobSession(t, d)
	a := s.about()
	for _, want := range []string{"studio-agent", "at the same time", "transcript.json", "job start", "mcp list|call: MCP client",
		"decision model", "Directly on the host", "claude-opus-5-5 (runs this session)"} {
		if !strings.Contains(a, want) {
			t.Errorf("about lacks %q:\n%s", want, a)
		}
	}

	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	sb := sandboxSession(t, proj)
	a = sb.about()
	for _, want := range []string{"bubblewrap", "ends with it", "is empty in the box", "that is the sandbox, not the disk", "--sandbox-ro"} {
		if !strings.Contains(a, want) {
			t.Errorf("sandboxed about lacks %q:\n%s", want, a)
		}
	}
}

// Output the watcher had not judged when the job exited is judged before the
// exit is told, and the notice shows the failing lines, not just the end.
func TestUnjudgedOutputIsJudgedBeforeTheExit(t *testing.T) {
	q, m := jobQuiet, jobMaxWait
	jobQuiet, jobMaxWait = time.Hour, time.Hour // a stream the watcher never paused on
	t.Cleanup(func() { jobQuiet, jobMaxWait = q, m })
	d := fakellm.NewDecisions(t, map[string]float64{"failure": 0.9})
	s := jobSession(t, d)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start",
		Text: "echo ok 1; echo 'FAIL test_total: got 0'; echo '    total_test.go:8'; for i in $(seq 2 60); do echo ok $i; done; exit 1"})
	<-s.findJob(1).done
	ns := s.takeNotices(1)
	if len(ns) != 2 || !strings.Contains(ns[0], "shows a failure") || !strings.Contains(ns[1], "exited with code 1") {
		t.Fatalf("notices = %q", ns)
	}
	if !strings.Contains(ns[0], "FAIL test_total: got 0") || !strings.Contains(ns[0], "total_test.go:8") {
		t.Errorf("the failure notice does not show the failing lines:\n%s", ns[0])
	}
}

// A job's box comes up while the session saves meta.json, which replaces the
// file; the box must not depend on that file staying put, nor let the job
// write the session's files.
func TestSandboxedJobStartsWhileTheSessionSaves(t *testing.T) {
	home := sandboxed(t, Sandbox{})
	proj := filepath.Join(home, "proj")
	mustWrite(t, filepath.Join(proj, "a.txt"), "x")
	s := sandboxSession(t, proj)
	t.Cleanup(s.Close)
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	stop, saving := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(saving)
		for {
			select {
			case <-stop:
				return
			default:
				_ = s.save()
			}
		}
	}()
	defer func() { close(stop); <-saving }() // no save may outlive the test's temp dir
	for i := 1; i <= 10; i++ {
		res := s.runJob(context.Background(), HelperRequest{Kind: "job_start",
			Text: "echo x > $STUDIO_AGENT_SESSION/meta.json 2>/dev/null && echo WROTE; echo started"})
		if res.Error != "" {
			t.Fatal(res.Error)
		}
		<-s.findJob(i).done
		log, _ := os.ReadFile(s.findJob(i).log)
		if !strings.Contains(string(log), "started") {
			t.Fatalf("job %d did not start: %s", i, log)
		}
		if strings.Contains(string(log), "WROTE") {
			t.Errorf("job %d wrote the session's meta.json", i)
		}
	}
}

// A job is reminded about on the first turn that ends while it runs only; a
// later job gets its own single reminder.
func TestJobReminderComesOncePerJob(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Text: "r1"}, fakellm.Step{Text: "r1 again"}, // turn 1: note, second call
		fakellm.Step{Text: "r2"},                                 // turn 2: no note, one call
		fakellm.Step{Text: "r3"}, fakellm.Step{Text: "r3 again"}) // turn 3: note for the new job
	s, err := New(guidedConfig(t, f, nil, nil), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx := context.Background()
	s.runJob(ctx, HelperRequest{Kind: "job_start", Name: "web", Text: "exec sleep 60"})
	if _, err := s.Prompt(ctx, "turn one", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if n := f.Requests(); n != 2 {
		t.Fatalf("turn 1 made %d model calls, want 2", n)
	}
	if !strings.Contains(strings.Join(f.Messages(1), "\n"), "job 1 (web) is still running") {
		t.Error("turn 1: no note")
	}
	res, err := s.Prompt(ctx, "turn two", nil, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if n := f.Requests(); n != 3 || res.Text != "r2" {
		t.Fatalf("turn 2: %d model calls in all, reply %q; want 3 and r2", n, res.Text)
	}
	s.runJob(ctx, HelperRequest{Kind: "job_start", Name: "db", Text: "exec sleep 60"})
	if _, err := s.Prompt(ctx, "turn three", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if n := f.Requests(); n != 5 {
		t.Fatalf("turn 3: %d model calls in all, want 5", n)
	}
	m := f.Messages(4)
	note := m[len(m)-1]
	if !strings.Contains(note, "job 2 (db) is still running") || strings.Contains(note, "job 1 (web) is still running") {
		t.Errorf("turn 3 note should name only the new job:\n%s", note)
	}
}

// A turn that ends with a job running is told once which jobs run and that
// they may end with it; the second finish ends the turn.
func TestEndingATurnWithAJobRunningIsToldOnce(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "done"}, fakellm.Step{Text: "it keeps running"})
	s, err := New(guidedConfig(t, f, nil, nil), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Name: "web", Text: "exec sleep 60"})
	res, err := s.Prompt(context.Background(), "start the server", nil, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "it keeps running" {
		t.Errorf("reply = %q", res.Text)
	}
	second := strings.Join(f.Messages(1), "\n")
	if !strings.Contains(second, "job 1 (web) is still running") || !strings.Contains(second, "job wait") {
		t.Errorf("the second call lacks the note:\n%s", second)
	}

	// With nothing running, a finish is not held up.
	g := fakellm.New(t, fakellm.Step{Text: "done"})
	s2, err := New(guidedConfig(t, g, nil, nil), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s2.Close)
	s2.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "exit 0"})
	<-s2.findJob(1).done
	if res, err := s2.Prompt(context.Background(), "hi", nil, Events{}); err != nil || res.Text != "done" {
		t.Errorf("finish with an ended job: %+v, %v", res, err)
	}
}

// Under `run` the agent knows its jobs end with the turn, and says so.
func TestRunSaysJobsEndWithTheTurn(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "done"}, fakellm.Step{Text: "ok"})
	s, err := New(guidedConfig(t, f, nil, nil), Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.EndsWithTurn = true
	start := s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "exec sleep 60"})
	if !strings.Contains(start.Stdout, "or your turn ends") || strings.Contains(start.Stdout, "some drivers") {
		t.Errorf("job start: %q", start.Stdout)
	}
	if a := s.about(); !strings.Contains(a, "ends with this turn") {
		t.Errorf("about:\n%s", a)
	}
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if note := strings.Join(f.Messages(1), "\n"); !strings.Contains(note, "This agent process ends with your turn") || strings.Contains(note, "some drivers") {
		t.Errorf("the note:\n%s", note)
	}
}

func confirmJobSession(t *testing.T, answer *ConfirmAnswer, asked *int) *Session {
	t.Helper()
	cfg := guidedConfig(t, fakellm.New(t), nil, nil)
	cfg.Confirm = config.ConfirmDestructive
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if answer != nil {
		s.promptEv = &Events{Confirm: func(context.Context, ConfirmRequest) ConfirmAnswer {
			*asked++
			return *answer
		}}
	}
	return s
}

func TestJobStartIsGated(t *testing.T) {
	dir := nonTempDir(t)
	target := filepath.Join(dir, "x")
	mk := func() {
		if err := os.Mkdir(target, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	there := func() bool { _, err := os.Stat(target); return err == nil }
	// An absolute path outside the working directory is flagged by the list.
	flagged := "rm -rf " + target + "; exec sleep 60"
	start := func(s *Session, cmd string) HelperResult {
		return s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: cmd})
	}
	count := func(s *Session) int { return len(s.jobSet().jobs) }

	allow, reject := ConfirmAllowOnce, ConfirmReject
	asked := 0
	mk()
	s := confirmJobSession(t, &reject, &asked)
	if res := start(s, flagged); !strings.Contains(res.Error, "not run") || asked != 1 || count(s) != 0 || !there() {
		t.Errorf("reject: %+v asked=%d jobs=%d there=%v", res, asked, count(s), there())
	}
	asked = 0
	s = confirmJobSession(t, nil, &asked)
	if res := start(s, flagged); !strings.Contains(res.Error, "not run") || count(s) != 0 || !there() {
		t.Errorf("unasked: %+v jobs=%d there=%v", res, count(s), there())
	}
	s = confirmJobSession(t, &allow, &asked)
	if res := start(s, flagged); res.Error != "" || asked != 1 || count(s) != 1 {
		t.Errorf("allow: %+v asked=%d jobs=%d", res, asked, count(s))
	}
	for i := 0; i < 100 && there(); i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if there() {
		t.Error("the allowed job did not run")
	}
	asked = 0
	asked = 0
	s = confirmJobSession(t, &reject, &asked)
	if res := start(s, "exec sleep 60"); res.Error != "" || asked != 0 || count(s) != 1 {
		t.Errorf("unflagged: %+v asked=%d jobs=%d", res, asked, count(s))
	}
}

// The gate judges and reports a job in the directory it will run in.
func TestJobStartGateUsesTheJobsCwd(t *testing.T) {
	var got ConfirmRequest
	s := confirmJobSession(t, nil, new(int))
	reject := ConfirmReject
	s.promptEv = &Events{Confirm: func(_ context.Context, r ConfirmRequest) ConfirmAnswer { got = r; return reject }}
	other := t.TempDir()
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "rm -rf /var/log/x", Cwd: other})
	if got.Cwd != other {
		t.Errorf("confirm cwd = %q, want %q", got.Cwd, other)
	}
}

// A background process that keeps the output pipe open does not hold back
// the job's exit, and its later output still reaches the log.
func TestJobExitIsNotHeldByABackgroundProcess(t *testing.T) {
	s := jobSession(t, nil)
	start := time.Now()
	res := s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "(sleep 5; echo late) & echo hi"})
	if res.Error != "" {
		t.Fatal(res.Error)
	}
	w := s.runJob(context.Background(), HelperRequest{Kind: "job_wait", ID: 1, TimeoutS: 10})
	if !strings.Contains(w.Stdout, "exited with code 0") {
		t.Fatalf("wait: %+v", w)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("exit reported after %s", d)
	}
	<-s.findJob(1).done
	if l := s.runJob(context.Background(), HelperRequest{Kind: "job_list"}); !strings.Contains(l.Stdout, "background process still running") {
		t.Errorf("list: %q", l.Stdout)
	}
	j := s.findJob(1)
	select {
	case <-j.drained:
	case <-time.After(10 * time.Second):
		t.Fatal("pipe never closed")
	}
	b, _ := os.ReadFile(j.log)
	if !strings.Contains(string(b), "hi") || !strings.Contains(string(b), "late") {
		t.Errorf("log: %q", b)
	}
}

func TestConcurrentJobStartsStayWithinTheLimit(t *testing.T) {
	s := jobSession(t, nil)
	errs := make(chan string, 9)
	for i := 0; i < 9; i++ {
		go func() {
			errs <- s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "exec sleep 60"}).Error
		}()
	}
	failed := 0
	for i := 0; i < 9; i++ {
		if <-errs != "" {
			failed++
		}
	}
	if failed != 1 {
		t.Errorf("%d starts refused, want 1", failed)
	}
	n := 0
	js := s.jobSet()
	js.mu.Lock()
	defer js.mu.Unlock()
	for _, j := range js.jobs {
		if j.running() {
			n++
		}
	}
	if n > maxJobs {
		t.Errorf("%d running", n)
	}
}

// A process that left the job's group holds the pipe and survives the kill:
// stopping the job still returns.
func TestJobStopDoesNotWaitForAProcessOutsideTheGroup(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid")
	}
	s := jobSession(t, nil)
	if res := s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "setsid sleep 30 & echo hi"}); res.Error != "" {
		t.Fatal(res.Error)
	}
	start := time.Now()
	done := make(chan struct{})
	go func() { s.runJob(context.Background(), HelperRequest{Kind: "job_stop", ID: 1}); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("job stop hangs")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("stop took %s", d)
	}
	s.closeJobs()
}

func jobDone(s *Session, id int) bool {
	for _, d := range s.JobDetails(false) {
		if d.ID == id {
			return d.Done
		}
	}
	return false
}

func TestAJobIsDoneOnceATurnEndedAfterTheModelHeardOfItsEnd(t *testing.T) {
	s := jobSession(t, nil)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "echo hi; exit 0"})
	<-s.findJob(1).done
	// It ended while the agent was idle: the news waits for the wake-up turn.
	s.turnEnded() // an earlier turn's end does not count
	if jobDone(s, 1) {
		t.Fatal("done with its notice undelivered")
	}
	if !strings.Contains(s.jobNote(), "exited with code 0") {
		t.Fatal("no notice")
	}
	if jobDone(s, 1) {
		t.Fatal("done before the turn that got the news ended")
	}
	s.turnEnded()
	if !jobDone(s, 1) {
		t.Fatal("not done after that turn ended")
	}
}

func TestAJobEndedDuringATurnIsDoneWhenThatTurnEnds(t *testing.T) {
	s := jobSession(t, nil)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "echo hi"})
	<-s.findJob(1).done
	s.jobNote() // the turn's status line delivers it
	s.turnEnded()
	if !jobDone(s, 1) {
		t.Fatal("not done")
	}
}

func TestARunningJobIsNeverDone(t *testing.T) {
	s := jobSession(t, nil)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "exec sleep 60"})
	s.turnEnded()
	s.turnEnded()
	if jobDone(s, 1) {
		t.Fatal("a running job is done")
	}
}

func TestAJobStoppedByTheUserIsDoneAtOnce(t *testing.T) {
	s := jobSession(t, nil)
	s.runJob(context.Background(), HelperRequest{Kind: "job_start", Text: "exec sleep 60"})
	if err := s.StopJobByUser(1); err != nil {
		t.Fatal(err)
	}
	if !jobDone(s, 1) {
		t.Fatal("not done")
	}
}
