package acpserver

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

func TestPromptSpendLimitFromMeta(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "ok"})
	conn, _, cfg := confirmSetup(t, f, nil, choose(optReject))
	m := cfg.Tiers["strong"]
	m.MaxTokens = 10000
	cfg.Tiers["strong"] = m
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	// Worst case $0.20 against $0.10: the call is cut to what $0.10 pays for.
	resp, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Meta: meta(map[string]any{"maxCostUSD": 0.10}), Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := strconv.Atoi(f.Field(0, "max_tokens")); n < 4900 || n > 5000 {
		t.Errorf("max_tokens = %s, want just under 5000", f.Field(0, "max_tokens"))
	}
	if string(resp.Meta["costLimitReached"]) != "false" {
		t.Errorf("costLimitReached = %s", resp.Meta["costLimitReached"])
	}
	for _, bad := range []any{0, -1, "5"} {
		_, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Meta: meta(map[string]any{"maxCostUSD": bad}), Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
		if err == nil || !strings.Contains(err.Error(), "maxCostUSD") {
			t.Errorf("maxCostUSD %v: err = %v", bad, err)
		}
	}
	// A limit too small for 4096 tokens ends the prompt with the harness's reply.
	resp, err = conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Meta: meta(map[string]any{"maxCostUSD": 0.01}), Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Meta["costLimitReached"]) != "true" || f.Requests() != 1 {
		t.Errorf("costLimitReached = %s after %d requests", resp.Meta["costLimitReached"], f.Requests())
	}
}

func TestUnpricedModelReportsCostUnknown(t *testing.T) {
	f := fakellm.New(t, fakellm.Step{Text: "ok"})
	conn, _, cfg := confirmSetup(t, f, nil, choose(optReject))
	m := cfg.Tiers["strong"]
	m.Model = "mystery-1"
	cfg.Tiers["strong"] = m
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	resp, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Meta["costUnknown"]) != "true" {
		t.Errorf("costUnknown = %s", resp.Meta["costUnknown"])
	}
	for _, k := range []string{"costUSD", "promptCostUSD"} {
		if _, ok := resp.Meta[k]; ok {
			t.Errorf("%s is present for a model with no price: %s", k, resp.Meta[k])
		}
	}
	_, err = conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Meta: meta(map[string]any{"maxCostUSD": 1}), Prompt: []acp.ContentBlock{acp.TextBlock("go")}})
	if err == nil || !strings.Contains(err.Error(), "price") {
		t.Errorf("a limit on an unpriced model: %v", err)
	}
}

// A turn a job wakes is bound by the limit of the prompt that started the job.
func TestWokenTurnIsBoundByThePromptsLimit(t *testing.T) {
	realBinary(t)
	gate := filepath.Join(t.TempDir(), "go")
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"studio-agent job start -- sh -c 'while [ ! -e " + gate + " ]; do sleep 0.1; done; echo built'"}},
		fakellm.Step{Text: "watching"},
		fakellm.Step{Text: "it keeps running"},
		fakellm.Step{Text: "the job is done"})
	conn, _, cfg := confirmSetup(t, f, nil, choose(optReject))
	m := cfg.Tiers["strong"]
	m.MaxTokens = 20000 // worst case $0.40
	cfg.Tiers["strong"] = m
	id := newSession(t, conn, t.TempDir(), nil).SessionId
	t.Cleanup(func() { closeAndWait(t, conn, id, false) })
	if _, err := conn.Prompt(context.Background(), acp.PromptRequest{SessionId: id, Meta: meta(map[string]any{"maxCostUSD": 0.2}), Prompt: []acp.ContentBlock{acp.TextBlock("start it")}}); err != nil {
		t.Fatal(err)
	}
	jobStarted(t, f)
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); f.Requests() < 4; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no turn started when the job ended")
		}
	}
	n, _ := strconv.Atoi(f.Field(3, "max_tokens"))
	if n < 9000 || n >= 10000 {
		t.Errorf("the woken turn's max_tokens = %s; the $0.20 limit allows just under 10000 (unbound would be 20000)", f.Field(3, "max_tokens"))
	}
}
