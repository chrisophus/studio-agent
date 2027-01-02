package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
	"github.com/chrisophus/studio-agent/internal/version"
)

func TestJSONPrinterReportsGuidance(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	ev := printer(true, false)
	ev.Tier(agent.TierChoice{Tier: "medium", P: 0.9, Threshold: 0.8})
	ev.Checks([]agent.CheckAnswer{{Name: "asks_user", P: 0.85, Threshold: 0.8, Flagged: true}})
	os.Stdout = stdout
	w.Close()
	out, _ := io.ReadAll(r)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("output: %s", out)
	}
	var tier struct {
		Type   string
		Choice agent.TierChoice
	}
	var checks struct {
		Type    string
		Answers []agent.CheckAnswer
	}
	if json.Unmarshal([]byte(lines[0]), &tier) != nil || tier.Type != "tier" || tier.Choice.Tier != "medium" {
		t.Errorf("tier line: %s", lines[0])
	}
	if json.Unmarshal([]byte(lines[1]), &checks) != nil || checks.Type != "checks" || !checks.Answers[0].Flagged {
		t.Errorf("checks line: %s", lines[1])
	}
}

// run -json ends with a result event even when the model API fails, so the
// driver learns what was spent.
func TestRunJSONReportsSpendOnFailure(t *testing.T) {
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"true"}},
		fakellm.Step{Status: 400, Body: `{"error":"no"}`},
	)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"tiers": {"strong": {"api": "anthropic", "base_url": "` + f.URL() + `", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	out := captureStdout(t, func() {
		if err := cmdRun(context.Background(), []string{"-C", t.TempDir(), "-json", "go"}); err == nil {
			t.Error("run did not fail")
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var final struct {
		Type  string
		Stop  string
		Error string
		Cost  float64
		Turns int
		Usage llm.Usage
		// The session is new, so the prompt's cost is the session's.
		PromptCost float64 `json:"prompt_cost"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &final); err != nil {
		t.Fatalf("last line %q: %v", lines[len(lines)-1], err)
	}
	var first struct{ Type, Commit string }
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil || first.Type != "start" {
		t.Fatalf("first line %q: %v", lines[0], err)
	}
	if want := version.Get().Commit; first.Commit != want {
		t.Errorf("first event commit %q, want %q", first.Commit, want)
	}
	if final.Type != "result" || final.Stop != "error" || !strings.Contains(final.Error, "400") ||
		final.Cost <= 0 || final.PromptCost != final.Cost || final.Turns != 1 || final.Usage.Out != 20 {
		t.Errorf("final event: %s", lines[len(lines)-1])
	}
}

// A usage limit shows in run -json's error event as a class and a sentence.
func TestRunJSONNamesAUsageLimit(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Status: 400, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC."}}`})
	retries := llm.Retries
	t.Cleanup(func() { llm.Retries = retries })
	llm.Retries = 3
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"tiers": {"strong": {"api": "anthropic", "base_url": "` + f.URL() + `", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	out := captureStdout(t, func() {
		if err := cmdRun(context.Background(), []string{"-C", t.TempDir(), "-json", "go"}); err == nil {
			t.Error("run did not fail")
		}
	})
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var final struct {
		Error string
		Class string `json:"error_class"`
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &final); err != nil {
		t.Fatal(err)
	}
	if final.Class != "usage_limit" || !strings.HasPrefix(final.Error, "The strong tier (claude-opus-5-5) has reached its usage limit") || f.Requests() != 1 {
		t.Errorf("final event: %s after %d requests", lines[len(lines)-1], f.Requests())
	}
}

// captureStdout returns what fn prints on stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	done := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	fn()
	os.Stdout = stdout
	w.Close()
	return string(<-done)
}

func TestRunTimeLimitShowsTimeLeft(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{{[]string{"-time-limit", "2m"}, true}, {nil, false}} {
		f := fakellm.New(t,
			fakellm.Step{Commands: []string{"true"}},
			fakellm.Step{Text: "done"},
		)
		llm.Retries = 0
		t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
		t.Setenv("TEST_KEY", "k")
		cfgPath := filepath.Join(t.TempDir(), "config.json")
		cfg := `{"tiers": {"strong": {"api": "anthropic", "base_url": "` + f.URL() + `", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
		args := append(append([]string{"-C", t.TempDir(), "-quiet"}, tc.args...), "go")
		captureStdout(t, func() {
			if err := cmdRun(context.Background(), args); err != nil {
				t.Error(err)
			}
		})
		got := f.Messages(1)[2]
		if has := strings.Contains(got, "| 2 min left") && strings.Contains(got, "[harness] about 2 minutes left"); has != tc.want {
			t.Errorf("%v: time left shown = %v: %s", tc.args, has, got)
		}
		if !tc.want && strings.Contains(got, "min left") {
			t.Errorf("no limit, but: %s", got)
		}
	}
	if err := cmdRun(context.Background(), []string{"-time-limit", "-1m", "go"}); err == nil {
		t.Error("a negative limit was accepted")
	}
}

func TestSandboxFlagsNeedSandbox(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	enable := sandboxFlags(fs)
	if err := fs.Parse([]string{"--sandbox-rw", "/tmp"}); err != nil {
		t.Fatal(err)
	}
	if err := enable(); err == nil || !strings.Contains(err.Error(), "need --sandbox") {
		t.Fatalf("err = %v", err)
	}
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	enable = sandboxFlags(fs)
	if err := fs.Parse([]string{"--sandbox-hide", "/etc"}); err != nil {
		t.Fatal(err)
	}
	if err := enable(); err == nil || !strings.Contains(err.Error(), "need --sandbox") {
		t.Fatalf("hide: err = %v", err)
	}
	// Without any flag nothing is enabled and nothing fails.
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	enable = sandboxFlags(fs)
	_ = fs.Parse(nil)
	if err := enable(); err != nil {
		t.Fatal(err)
	}
}

func TestSearchRejectsABadQueryOrCount(t *testing.T) {
	if err := cmdSearch(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "needs a query") {
		t.Fatalf("empty query: err = %v", err)
	}
	if err := cmdSearch(context.Background(), []string{"-n", "0", "go"}); err == nil || !strings.Contains(err.Error(), "at least 1") {
		t.Fatalf("n=0: err = %v", err)
	}
}

func TestJobCommandKeepsEachArgumentWhole(t *testing.T) {
	for args, want := range map[string]string{
		"make dev && tail -f log":           "make dev && tail -f log",
		"bash\x00-c\x00sleep 20; echo done": `bash -c 'sleep 20; echo done'`,
		"python3\x00server.py":              "python3 server.py",
		"echo\x00it's":                      `echo 'it'\''s'`,
	} {
		if got := jobCommand(strings.Split(args, "\x00")); got != want {
			t.Errorf("%q: %q, want %q", args, got, want)
		}
	}
}

// run -resume keeps the session's tier, and -tier moves it.
func TestRunResumeTakesATier(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"}, fakellm.Step{Text: "three"})
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	tier := func(model string) string {
		return `{"api": "anthropic", "base_url": "` + f.URL() + `", "key_env": "TEST_KEY", "model": "` + model + `"}`
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"tiers": {"strong": ` + tier("claude-opus-5-5") + `, "cheap": ` + tier("claude-haiku-5-5") + `}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	run := func(args ...string) error {
		var err error
		captureStdout(t, func() { err = cmdRun(context.Background(), args) })
		return err
	}
	if err := run("-C", t.TempDir(), "-quiet", "go"); err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join(agent.Home(), "sessions", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("sessions: %v, %v", dirs, err)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-resume", dirs[0], "-quiet", "go on"}, "strong"},
		{[]string{"-resume", dirs[0], "-tier", "cheap", "-quiet", "go on"}, "cheap"},
	} {
		if err := run(c.args...); err != nil {
			t.Fatal(err)
		}
		if sum, err := agent.Peek(dirs[0]); err != nil || sum.Meta.Tier != c.want {
			t.Errorf("run %v: tier %q, %v, want %q", c.args, sum.Meta.Tier, err, c.want)
		}
	}
	if err := run("-resume", dirs[0], "-tier", "nosuch", "go on"); err == nil || !strings.Contains(err.Error(), `no tier "nosuch"`) {
		t.Errorf("an unknown tier: %v", err)
	}
}

// run -resume refuses a session a live agent holds, and leaves its files as
// they were; a holder file that names a gone process does not stop it.
func TestRunResumeRefusesAHeldSession(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"})
	// A short home: a socket's path has a limit (104 bytes on macOS), and
	// t.TempDir() there is longer.
	home, err := os.MkdirTemp("", "sa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("STUDIO_AGENT_HOME", home)
	t.Setenv("TEST_KEY", "k")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"tiers": {"strong": {"api": "anthropic", "base_url": "` + f.URL() + `", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	run := func(args ...string) error {
		var err error
		captureStdout(t, func() { err = cmdRun(context.Background(), args) })
		return err
	}
	if err := run("-C", t.TempDir(), "-quiet", "go"); err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join(agent.Home(), "sessions", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("sessions: %v, %v", dirs, err)
	}
	dir := filepath.Join(dirs[0])
	hold := func(pid int) {
		if err := os.MkdirAll(agent.AgentsDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		sock := filepath.Join(agent.AgentsDir(), fmt.Sprintf("%d.sock", pid))
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		if err := agent.WriteHolder(dir, agent.Holder{PID: pid, Socket: sock}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot := func() map[string]string {
		got := map[string]string{}
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			got[e.Name()] = string(b)
		}
		return got
	}

	// The parent process is alive and is not this one.
	holder := os.Getppid()
	hold(holder)
	before := snapshot()
	err = run("-resume", dir, "-quiet", "go on")
	if err == nil {
		t.Fatal("run -resume on a held session succeeded")
	}
	for _, want := range []string{fmt.Sprintf("pid %d", holder), "studio-agent attach " + filepath.Base(dir)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if after := snapshot(); !reflect.DeepEqual(before, after) {
		t.Errorf("the session's files changed: before %v, after %v", before, after)
	}
	if f.Requests() != 1 {
		t.Errorf("the model was called %d times", f.Requests())
	}

	// A holder that is gone is stale.
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	hold(gone.Process.Pid)
	if err := run("-resume", dir, "-quiet", "go on"); err != nil {
		t.Fatalf("a stale holder stopped run -resume: %v", err)
	}
	if f.Requests() != 2 {
		t.Errorf("the model was called %d times", f.Requests())
	}
}

// run -resume -tier moves a session to a tier on another API by handing the
// conversation over, and the session keeps its directory.
func TestRunResumeTierAcrossAPIs(t *testing.T) {
	gpt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"completed","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"Done."}]}],"usage":{"input_tokens":10,"output_tokens":2}}`))
	}))
	t.Cleanup(gpt.Close)
	opus := fakellm.New(t, fakellm.Step{Text: "on opus"})
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"main": "gpt", "tiers": {"gpt": {"api": "responses", "base_url": "` + gpt.URL + `", "key_env": "TEST_KEY", "model": "gpt-6-luna", "stream": "off"},
		"opus": {"api": "anthropic", "base_url": "` + opus.URL() + `", "key_env": "TEST_KEY", "model": "claude-opus-5-5"}}}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STUDIO_AGENT_CONFIG", cfgPath)
	run := func(args ...string) error {
		var err error
		captureStdout(t, func() { err = cmdRun(context.Background(), args) })
		return err
	}
	if err := run("-C", t.TempDir(), "-quiet", "go"); err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join(agent.Home(), "sessions", "*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("sessions: %v, %v", dirs, err)
	}
	if err := run("-resume", dirs[0], "-tier", "opus", "-quiet", "go on"); err != nil {
		t.Fatal(err)
	}
	sum, err := agent.Peek(dirs[0])
	if err != nil || sum.Meta.Tier != "opus" || sum.Meta.Handoffs != 1 {
		t.Errorf("tier %q, handoffs %d, %v", sum.Meta.Tier, sum.Meta.Handoffs, err)
	}
}
