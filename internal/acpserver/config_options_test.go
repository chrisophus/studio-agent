package acpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

func optionsConfig(t *testing.T, strong, cheap *fakellm.Model) *config.Config {
	t.Helper()
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	return &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "anthropic", BaseURL: strong.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5", Effort: "high"},
		"cheap":  {API: "anthropic", BaseURL: cheap.URL(), KeyEnv: "TEST_KEY", Model: "claude-haiku-5"},
	}}
}

// optionValues maps option ids to current values and checks the select values.
func optionValues(t *testing.T, opts []acp.SessionConfigOption) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, o := range opts {
		if o.Select == nil {
			t.Fatalf("not a select: %+v", o)
		}
		got[string(o.Select.Id)] = string(o.Select.CurrentValue)
	}
	return got
}

func optionNames(opts []acp.SessionConfigOption, id string) []string {
	var out []string
	for _, o := range opts {
		if string(o.Select.Id) == id {
			for _, v := range *o.Select.Options.Ungrouped {
				out = append(out, string(v.Value)+"="+v.Name)
			}
		}
	}
	return out
}

func setOption(conn *acp.ClientSideConnection, id acp.SessionId, option, value string) (acp.SetSessionConfigOptionResponse, error) {
	return conn.SetSessionConfigOption(context.Background(), acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{
		SessionId: id, ConfigId: acp.SessionConfigId(option), Value: acp.SessionConfigValueId(value)}})
}

func runPrompt(t *testing.T, conn *acp.ClientSideConnection, id acp.SessionId) {
	t.Helper()
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}}); err != nil {
		t.Fatal(err)
	}
}

func TestConfigOptionsModelAndEffort(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "one"}, fakellm.Step{Text: "two"})
	cheap := fakellm.New(t, fakellm.Step{Text: "three"}, fakellm.Step{Text: "four"}, fakellm.Step{Text: "five"})
	conn, rec := connectWith(t, optionsConfig(t, strong, cheap))
	sess := newSession(t, conn, t.TempDir(), nil)
	if got := optionValues(t, sess.ConfigOptions); got["model"] != "strong" || got["effort"] != "default" || len(got) != 2 {
		t.Fatalf("options: %v", got)
	}
	if got := strings.Join(optionNames(sess.ConfigOptions, "model"), ","); got != "strong=strong: claude-opus-5-5,cheap=cheap: claude-haiku-5" {
		t.Errorf("model values: %s", got)
	}
	if got := strings.Join(optionNames(sess.ConfigOptions, "effort"), ","); !strings.HasPrefix(got, "default=") || !strings.HasSuffix(got, "xhigh=xhigh,max=max") {
		t.Errorf("effort values: %s", got)
	}
	id := sess.SessionId
	runPrompt(t, conn, id)
	if got := strong.Field(0, "output_config"); !strings.Contains(got, `"high"`) {
		t.Errorf("configured effort: %s", got)
	}
	// Effort low overrides the tier's.
	resp, err := setOption(conn, id, "effort", "low")
	if err != nil {
		t.Fatal(err)
	}
	if got := optionValues(t, resp.ConfigOptions); got["effort"] != "low" || got["model"] != "strong" {
		t.Errorf("after effort: %v", got)
	}
	runPrompt(t, conn, id)
	if got := strong.Field(1, "output_config"); !strings.Contains(got, `"low"`) {
		t.Errorf("set effort: %s", got)
	}
	// It stays on the next tier; the cheap tier has none of its own.
	resp, err = setOption(conn, id, "model", "cheap")
	if err != nil {
		t.Fatal(err)
	}
	if got := optionValues(t, resp.ConfigOptions); got["model"] != "cheap" || got["effort"] != "low" {
		t.Errorf("after model: %v", got)
	}
	runPrompt(t, conn, id)
	if cheap.Requests() != 1 || strong.Requests() != 2 {
		t.Fatalf("cheap %d, strong %d requests", cheap.Requests(), strong.Requests())
	}
	if got := cheap.Field(0, "output_config"); !strings.Contains(got, `"low"`) {
		t.Errorf("effort did not follow the move: %s", got)
	}
	// Back to default: the cheap tier configures none.
	if _, err := setOption(conn, id, "effort", "default"); err != nil {
		t.Fatal(err)
	}
	runPrompt(t, conn, id)
	if got := cheap.Field(1, "output_config"); got != "" {
		t.Errorf("default effort on a tier with none sent %s", got)
	}
	// Saved in meta.json and logged.
	data, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(id), "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m agent.Meta
	if err := json.Unmarshal(data, &m); err != nil || m.Tier != "cheap" || m.Effort != "" {
		t.Errorf("meta: %+v %v", m, err)
	}
	var tierEv, effortEvs int
	log, err := os.ReadFile(filepath.Join(agent.Home(), "sessions", string(id), agent.EventsFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(log), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		switch {
		case e["type"] == "tier" && e["reason"] == "driver" && e["tier"] == "cheap" && e["from"] == "strong":
			tierEv++
		case e["type"] == "effort":
			effortEvs++
		}
	}
	if tierEv != 1 || effortEvs != 2 {
		t.Errorf("events: tier %d, effort %d", tierEv, effortEvs)
	}
	// The client was told, and the usage update followed the model change.
	rec.mu.Lock()
	var updates, usage int
	for _, u := range rec.updates {
		if u.ConfigOptionUpdate != nil {
			updates++
		}
		if u.UsageUpdate != nil {
			usage++
		}
	}
	rec.mu.Unlock()
	if updates != 3 || usage < 3 {
		t.Errorf("config_option_update %d, usage_update %d", updates, usage)
	}
	// A later load reports the tier.
	loaded, err := conn.LoadSession(context.Background(), acp.LoadSessionRequest{SessionId: id, Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := optionValues(t, loaded.ConfigOptions); got["model"] != "cheap" || got["effort"] != "default" {
		t.Errorf("loaded: %v", got)
	}
	resumed, err := conn.ResumeSession(context.Background(), acp.ResumeSessionRequest{SessionId: id, Cwd: t.TempDir(), McpServers: []acp.McpServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := optionValues(t, resumed.ConfigOptions); got["model"] != "cheap" {
		t.Errorf("resumed: %v", got)
	}
}

func TestConfigOptionRefusals(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Commands: []string{"touch started; sleep 30"}}, fakellm.Step{Text: "done"})
	cheap := fakellm.New(t)
	conn, _ := connectWith(t, optionsConfig(t, strong, cheap))
	cwd := t.TempDir()
	id := newSession(t, conn, cwd, nil).SessionId
	for _, c := range [][2]string{{"model", "auto"}, {"model", "nope"}, {"effort", "ultra"}, {"mode", "x"}} {
		if _, err := setOption(conn, id, c[0], c[1]); err == nil || !strings.Contains(err.Error(), "Invalid params") && !strings.Contains(err.Error(), "-32602") {
			t.Errorf("set %v: %v", c, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		done <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(cwd, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command never started")
		}
	}
	if _, err := setOption(conn, id, "model", "cheap"); err == nil || !strings.Contains(err.Error(), "working on a prompt") {
		t.Errorf("set while working: %v", err)
	}
	if err := conn.Cancel(context.Background(), acp.CancelNotification{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestModelChangeReportsTrim(t *testing.T) {
	strong := fakellm.New(t, fakellm.Step{Text: "one"})
	cheap := fakellm.New(t)
	conn, _ := connectWith(t, optionsConfig(t, strong, cheap))
	sess := newSession(t, conn, t.TempDir(), nil)
	runPrompt(t, conn, sess.SessionId)
	resp, err := setOption(conn, sess.SessionId, "model", "cheap")
	if err != nil {
		t.Fatal(err)
	}
	var trim map[string]any
	if err := json.Unmarshal(resp.Meta["trim"], &trim); err != nil || trim["skipped"] == nil {
		t.Errorf("_meta.trim = %s, %v", resp.Meta["trim"], err)
	}
	if strong.Requests() != 1 {
		t.Errorf("strong requests = %d", strong.Requests())
	}
}

// A model change across APIs hands the conversation over, and the reply says so.
func TestModelChangeAcrossAPIsReportsHandoff(t *testing.T) {
	gpt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"completed","output":[{"type":"message","id":"m","role":"assistant","content":[{"type":"output_text","text":"Done."}]}],"usage":{"input_tokens":10,"output_tokens":2}}`))
	}))
	t.Cleanup(gpt.Close)
	opus := fakellm.New(t)
	llm.Retries = 0
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "gpt", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"gpt":  {API: "responses", BaseURL: gpt.URL, KeyEnv: "TEST_KEY", Model: "gpt-6-luna", Stream: "off"},
		"opus": {API: "anthropic", BaseURL: opus.URL(), KeyEnv: "TEST_KEY", Model: "claude-opus-5-5"},
	}}
	conn, _ := connectWith(t, cfg)
	sess := newSession(t, conn, t.TempDir(), nil)
	runPrompt(t, conn, sess.SessionId)
	resp, err := setOption(conn, sess.SessionId, "model", "opus")
	if err != nil {
		t.Fatal(err)
	}
	var trim map[string]any
	if err := json.Unmarshal(resp.Meta["trim"], &trim); err != nil || trim["handoff"] == nil {
		t.Errorf("_meta.trim = %s, %v", resp.Meta["trim"], err)
	}
}
