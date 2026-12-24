package acpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// asker is a client that answers permission requests from a script and keeps
// them.
type asker struct {
	*recorder
	pmu      sync.Mutex
	answer   func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
	requests []acp.RequestPermissionRequest
}

func (a *asker) RequestPermission(_ context.Context, r acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	a.pmu.Lock()
	a.requests = append(a.requests, r)
	a.pmu.Unlock()
	return a.answer(r)
}

func choose(id string) func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
		return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{
			Selected: &acp.RequestPermissionOutcomeSelected{OptionId: acp.PermissionOptionId(id)}}}, nil
	}
}

// confirmSetup starts the agent with the gate on (unless cfg.Confirm is
// emptied by the caller) and a client that answers with answer.
func confirmSetup(t *testing.T, f *fakellm.Model, d *fakellm.Decisions, answer func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)) (*acp.ClientSideConnection, *asker, *config.Config) {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Confirm: config.ConfirmDestructive,
		Tiers: map[string]llm.Model{"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}}}
	if d != nil {
		cfg.Decision = &config.Decision{API: "decisions", URL: d.URL(), KeyEnv: "TEST_KEY", Model: "decision-3.0", Checks: []config.Check{}}
	}
	a := &asker{recorder: &recorder{}, answer: answer}
	return connectClient(t, cfg, a), a, cfg
}

// victim makes a directory in dir that `rm -r victim` removes, and says
// whether it is still there.
func victim(t *testing.T, dir string) func() bool {
	t.Helper()
	p := filepath.Join(dir, "victim")
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return func() bool { _, err := os.Stat(p); return err == nil }
}

func prompt(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId, text string) {
	t.Helper()
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock(text)}}); err != nil {
		t.Fatal(err)
	}
}

func newSession(t *testing.T, conn *acp.ClientSideConnection, cwd string, m map[string]any) acp.NewSessionResponse {
	t.Helper()
	sess, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}, Meta: meta(m)})
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func confirmEvents(t *testing.T, id acp.SessionId) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(id), agent.EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["type"] == "confirm" {
			out = append(out, e)
		}
	}
	return out
}

func TestConfirmIsOffByDefault(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"rm -r victim"}}, fakellm.Step{Text: "done"})
	conn, rec := connect(t, f)
	cwd := t.TempDir()
	exists := victim(t, cwd)
	init, err := conn.Initialize(context.Background(), acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber})
	if err != nil {
		t.Fatal(err)
	}
	if string(init.Meta["requestsPermission"]) != "false" {
		t.Errorf("requestsPermission = %s", init.Meta["requestsPermission"])
	}
	sess := newSession(t, conn, cwd, nil)
	prompt(t, conn, sess.SessionId, "clean up")
	if exists() {
		t.Error("the command did not run")
	}
	if len(rec.updates) == 0 {
		t.Error("no updates")
	}
}

func TestConfirmAnswers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
		runs   bool
	}{
		{"allow once", choose(optAllowOnce), true},
		{"allow for the session", choose(optAllowSession), true},
		{"reject", choose(optReject), false},
		{"cancelled", func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
			return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Cancelled: &acp.RequestPermissionOutcomeCancelled{}}}, nil
		}, false},
		{"client without support", func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
			return acp.RequestPermissionResponse{}, errors.New("method not found")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The same command twice: the second is `mkdir victim` again,
			// then `rm -r victim` again, in separate replies.
			f := fakellm.New(t,
				fakellm.Step{Commands: []string{"rm -r victim"}},
				fakellm.Step{Commands: []string{"mkdir -p victim && rm -r victim"}},
				fakellm.Step{Text: "done"})
			conn, a, _ := confirmSetup(t, f, nil, tc.answer)
			cwd := t.TempDir()
			exists := victim(t, cwd)
			init, _ := conn.Initialize(context.Background(), acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber})
			if string(init.Meta["requestsPermission"]) != "true" {
				t.Errorf("requestsPermission = %s", init.Meta["requestsPermission"])
			}
			sess := newSession(t, conn, cwd, nil)
			prompt(t, conn, sess.SessionId, "clean up")
			if got := !exists(); got != tc.runs {
				t.Errorf("command ran = %v, want %v", got, tc.runs)
			}
			a.pmu.Lock()
			n := len(a.requests)
			var req acp.RequestPermissionRequest
			if n > 0 {
				req = a.requests[0]
			}
			a.pmu.Unlock()
			// "mkdir -p victim && rm -r victim" is another command text.
			if n != 2 {
				t.Errorf("%d requests, want 2 (two different command texts)", n)
			}
			if len(req.Options) != 3 || req.ToolCall.ToolCallId == "" {
				t.Errorf("request = %+v", req)
			}
			transcript := strings.Join(f.Messages(1), "\n")
			if declined := strings.Contains(transcript, "was not run"); declined == tc.runs {
				t.Errorf("model told it was not run = %v; transcript: %s", declined, transcript)
			}
			evs := confirmEvents(t, sess.SessionId)
			if len(evs) < 2 || evs[1]["flagged"] != true || evs[1]["by"] != "list" || evs[1]["command"] != "rm -r victim" {
				t.Errorf("events = %v", evs)
			}
			if want := map[string]string{"allow once": "allow_once", "allow for the session": "allow_session", "reject": "reject", "client without support": "no_answer"}[tc.name]; want != "" && evs[1]["answer"] != want {
				t.Errorf("answer = %v, want %s", evs[1]["answer"], want)
			}
		})
	}
}

// "Allow for the session" covers that exact command text and nothing else.
func TestAllowForSessionIsForThatTextOnly(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"mkdir -p victim; rm -r victim"}},
		fakellm.Step{Commands: []string{"mkdir -p victim; rm -r victim"}},
		fakellm.Step{Commands: []string{"mkdir -p victim; rm -r  victim"}},
		fakellm.Step{Text: "done"})
	conn, a, _ := confirmSetup(t, f, nil, choose(optAllowSession))
	sess := newSession(t, conn, t.TempDir(), nil)
	prompt(t, conn, sess.SessionId, "go")
	a.pmu.Lock()
	defer a.pmu.Unlock()
	if len(a.requests) != 2 {
		t.Errorf("%d requests, want 2: the repeat is covered, the respelled command is not", len(a.requests))
	}
}

func TestConfirmWithDecisionModel(t *testing.T) {
	cwd := t.TempDir()
	ask := func(cmd string) string { return "Working directory: " + cwd + "\nCommand:\n" + cmd }
	d := fakellm.NewDecisions(t, map[string]float64{"destructive": 0.1, "ask": 0.9})
	d.ByInput(map[string]map[string]float64{
		ask("echo risky > flag.txt"):      {"destructive": 0.9},
		ask("echo borderline > b.txt"):    {"destructive": 0.69},
		ask("echo atthreshold > t.txt"):   {"destructive": 0.7},
		ask("echo harmless > h.txt"):      {"destructive": 0.05},
		ask("psql -c 'select 1' > s.txt"): {"destructive": 0.2},
	})
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo harmless > h.txt", "echo borderline > b.txt"}},
		fakellm.Step{Commands: []string{"echo risky > flag.txt"}},
		fakellm.Step{Commands: []string{"echo atthreshold > t.txt"}},
		fakellm.Step{Text: "done"})
	conn, a, _ := confirmSetup(t, f, d, choose(optReject))
	sess := newSession(t, conn, cwd, nil)
	prompt(t, conn, sess.SessionId, "go")

	has := func(name string) bool { _, err := os.Stat(filepath.Join(cwd, name)); return err == nil }
	if !has("h.txt") || !has("b.txt") {
		t.Error("commands under the threshold did not run at once")
	}
	if has("flag.txt") || has("t.txt") {
		t.Error("commands at or over the threshold ran although the client rejected them")
	}
	a.pmu.Lock()
	n := len(a.requests)
	a.pmu.Unlock()
	if n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
	// One question per command, and for each flagged one whether the
	// person's message asked for it ("go" did not: the fake says 0.9).
	_, names := d.Calls()
	count := map[string]int{}
	for _, n := range names {
		for _, q := range n {
			count[q]++
		}
	}
	if count["destructive"] != 4 || count["ask"] != 2 || len(names) != 6 {
		t.Errorf("decision model asked %v in %d calls, want destructive once per command (4) and ask once per flagged one (2)", count, len(names))
	}
	evs := confirmEvents(t, sess.SessionId)
	var flagged []map[string]any
	for _, e := range evs {
		if e["flagged"] == true {
			flagged = append(flagged, e)
		}
	}
	if len(flagged) != 2 || flagged[0]["by"] != "model" || flagged[0]["p"] != 0.9 || flagged[0]["threshold"] != 0.7 || flagged[0]["answer"] != "reject" {
		t.Errorf("flagged events = %v", flagged)
	}
}

func TestConfirmThresholdFromConfig(t *testing.T) {
	cwd := t.TempDir()
	d := fakellm.NewDecisions(t, map[string]float64{"destructive": 0.3, "ask": 0.9})
	f := fakellm.New(t, fakellm.Step{Commands: []string{"echo x > x.txt"}}, fakellm.Step{Text: "done"})
	conn, a, cfg := confirmSetup(t, f, d, choose(optAllowOnce))
	cfg.Decision.ConfirmThreshold = 0.25
	sess := newSession(t, conn, cwd, nil)
	prompt(t, conn, sess.SessionId, "go")
	a.pmu.Lock()
	defer a.pmu.Unlock()
	if len(a.requests) != 1 {
		t.Errorf("%d requests, want 1 with confirm_threshold 0.25", len(a.requests))
	}
}

func TestConfirmBuiltInListWithoutDecisionModel(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"echo fine", "git push --force origin main"}},
		fakellm.Step{Text: "done"})
	conn, a, _ := confirmSetup(t, f, nil, choose(optReject))
	sess := newSession(t, conn, t.TempDir(), nil)
	var confirm struct {
		Mode          string `json:"mode"`
		DecisionModel bool   `json:"decisionModel"`
	}
	if err := json.Unmarshal(sess.Meta["confirm"], &confirm); err != nil || confirm.Mode != "destructive" || confirm.DecisionModel {
		t.Errorf("session _meta.confirm = %s", sess.Meta["confirm"])
	}
	prompt(t, conn, sess.SessionId, "go")
	a.pmu.Lock()
	n := len(a.requests)
	a.pmu.Unlock()
	if n != 1 {
		t.Errorf("%d requests, want 1 (only the force push)", n)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !strings.Contains(a.thought.String(), "No decision model is configured") {
		t.Errorf("the user was not told only the built-in list applies: %q", a.thought.String())
	}
}

func TestConfirmFromSessionMeta(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"rm -r victim"}}, fakellm.Step{Text: "done"})
	conn, a, cfg := confirmSetup(t, f, nil, choose(optReject))
	cfg.Confirm = ""
	cwd := t.TempDir()
	exists := victim(t, cwd)
	sess := newSession(t, conn, cwd, map[string]any{"confirm": "destructive"})
	prompt(t, conn, sess.SessionId, "go")
	if !exists() {
		t.Error("the command ran although the client rejected it")
	}
	a.pmu.Lock()
	defer a.pmu.Unlock()
	if len(a.requests) != 1 {
		t.Errorf("%d requests, want 1", len(a.requests))
	}
	if _, err := conn.NewSession(context.Background(), acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}, Meta: meta(map[string]any{"confirm": "sometimes"})}); err == nil {
		t.Error("a bad confirm value was accepted")
	}
}

// An unflagged command runs at once, without a request to the client.
func TestUnflaggedCommandRunsAtOnce(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Commands: []string{"rm -rf build", "ls", "git status"}}, fakellm.Step{Text: "done"})
	conn, a, _ := confirmSetup(t, f, nil, choose(optReject))
	cwd := t.TempDir()
	if err := os.Mkdir(filepath.Join(cwd, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	sess := newSession(t, conn, cwd, nil)
	prompt(t, conn, sess.SessionId, "go")
	a.pmu.Lock()
	defer a.pmu.Unlock()
	if len(a.requests) != 0 {
		t.Errorf("%d requests, want none", len(a.requests))
	}
	if _, err := os.Stat(filepath.Join(cwd, "build")); err == nil {
		t.Error("rm -rf build did not run")
	}
}

// Two job starts answered while a prompt runs each put their own permission
// request to the client, under ids that are not tool calls it has seen.
func TestConfirmForJobStartsHasDistinctIDs(t *testing.T) {
	cwd := t.TempDir()
	sockFile := filepath.Join(t.TempDir(), "sock")
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{`echo "$STUDIO_AGENT_SOCKET" > ` + sockFile + `.tmp && mv ` + sockFile + `.tmp ` + sockFile + `; sleep 5`}},
		fakellm.Step{Text: "done"})
	conn, a, _ := confirmSetup(t, f, nil, choose(optReject))
	sess := newSession(t, conn, cwd, nil)
	done := make(chan struct{})
	go func() { defer close(done); prompt(t, conn, sess.SessionId, "go") }()

	var socket string
	for i := 0; i < 200 && socket == ""; i++ {
		if b, err := os.ReadFile(sockFile); err == nil {
			socket = strings.TrimSpace(string(b))
		} else {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if socket == "" {
		t.Fatal("the command never reported its socket")
	}
	target := filepath.Join(nonTempDir(t), "x")
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := agent.CallHelper(context.Background(), socket, agent.HelperRequest{Kind: "job_start", Text: "rm -rf " + target})
			if err != nil || !strings.Contains(res.Error, "not run") {
				t.Errorf("job start: %+v %v", res, err)
			}
		}()
	}
	wg.Wait()
	a.pmu.Lock()
	reqs := append([]acp.RequestPermissionRequest(nil), a.requests...)
	a.pmu.Unlock()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	if reqs[0].ToolCall.ToolCallId == "" || reqs[0].ToolCall.ToolCallId == reqs[1].ToolCall.ToolCallId ||
		len(reqs[0].Options) != 3 || reqs[0].SessionId != sess.SessionId {
		t.Errorf("requests = %+v / %+v", reqs[0], reqs[1])
	}
	<-done
}

// A person prompting a fork that is a sub-agent is asked about a flagged
// command like the main session: the client gets a permission request for the
// fork's id, and the answer decides.
func TestForkPromptAsksPermission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer string
		runs   bool
	}{{"allowed", optAllowOnce, true}, {"rejected", optReject, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := fakellm.New(t,
				fakellm.Step{Commands: []string{"rm -r victim"}},
				fakellm.Step{Text: "done"})
			llm.Retries = 0
			t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
			t.Setenv("TEST_KEY", "k")
			cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Confirm: config.ConfirmDestructive,
				Tiers: map[string]llm.Model{"strong": {API: "anthropic", BaseURL: f.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"}}}
			a := &asker{recorder: &recorder{}, answer: choose(tc.answer)}
			conn := connectCaps(t, cfg, a, acp.ClientCapabilities{Meta: meta(map[string]any{"subSessions": true})})
			cwd := t.TempDir()
			exists := victim(t, cwd)
			parent := newSession(t, conn, cwd, nil)
			fork, err := conn.UnstableForkSession(context.Background(), acp.UnstableForkSessionRequest{SessionId: parent.SessionId, Cwd: cwd,
				McpServers: []acp.McpServer{}, Meta: meta(map[string]any{"asSub": true, "task": "clean"})})
			if err != nil {
				t.Fatal(err)
			}
			prompt(t, conn, fork.SessionId, "clean up")
			a.pmu.Lock()
			reqs := append([]acp.RequestPermissionRequest(nil), a.requests...)
			a.pmu.Unlock()
			if len(reqs) != 1 || reqs[0].SessionId != fork.SessionId {
				t.Fatalf("permission requests = %+v, want one for the fork %s", reqs, fork.SessionId)
			}
			if got := !exists(); got != tc.runs {
				t.Errorf("command ran = %v, want %v", got, tc.runs)
			}
			evs := confirmEvents(t, fork.SessionId)
			if len(evs) == 0 || evs[0]["answer"] != tc.answer {
				t.Errorf("events = %v", evs)
			}
		})
	}
}

// nonTempDir makes a directory outside the system temp folder, where the
// confirm gate still asks about rm -r. It lies in the package directory.
func nonTempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp(".", "victim-")
	if err != nil {
		t.Fatal(err)
	}
	d, err = filepath.Abs(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	for _, r := range []string{"/tmp", "/private/tmp", "/var/tmp", os.TempDir(), os.Getenv("TMPDIR")} {
		if r == "" || !strings.HasPrefix(d, strings.TrimSuffix(r, "/")+"/") {
			continue
		}
		t.Skip("the package directory is in the system temp folder")
	}
	return d
}
