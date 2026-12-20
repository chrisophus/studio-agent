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

// A turn a job wakes continues the budget of the prompt that started the job:
// it has what that prompt left, not a new allowance.
func TestWokenTurnIsBoundByThePromptsLimit(t *testing.T) {
	realBinary(t)
	gate := filepath.Join(t.TempDir(), "go")
	f := fakellm.New(t,
		fakellm.Step{Commands: []string{"studio-agent job start -- sh -c 'while [ ! -e " + gate + " ]; do sleep 0.1; done; echo built'"}},
		// A helper spends most of the limit.
		fakellm.Step{Commands: []string{`echo '{"kind":"ask","cost":0.105}' >> "$STUDIO_AGENT_SESSION/ledger.jsonl"`}},
		fakellm.Step{Text: "watching"},
		fakellm.Step{Text: "it keeps running"},
		fakellm.Step{Text: "the job is done"})
	conn, _, cfg := confirmSetup(t, f, nil, choose(optReject))
	m := cfg.Tiers["strong"]
	m.MaxTokens = 5000 // worst case $0.10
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
	for deadline := time.Now().Add(15 * time.Second); f.Requests() < 5; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no turn started when the job ended")
		}
	}
	// $0.2 less the $0.106 the prompt spent pays for about 4640 tokens; a new
	// allowance of $0.2 would leave the 5000 uncut.
	n, _ := strconv.Atoi(f.Field(4, "max_tokens"))
	if n < 4500 || n > 4700 {
		t.Errorf("the woken turn's max_tokens = %s, want about 4640", f.Field(4, "max_tokens"))
	}
}
