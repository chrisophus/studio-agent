package acpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/agent"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	acp "github.com/coder/acp-go-sdk"
)

func TestCopyArchiveAfterCompactionAndResume(t *testing.T) {
	steps := []fakellm.Step{{Text: "the old reply"}}
	for range 7 {
		steps = append(steps, fakellm.Step{Text: "a recent reply"})
	}
	steps = append(steps, fakellm.Step{Text: "the compacted summary"})
	f := fakellm.New(t, steps...)
	conn, _, cfg := confirmSetup(t, f, nil, choose(optReject))
	cwd := t.TempDir()
	id := newSession(t, conn, cwd, nil).SessionId
	ctx := context.Background()
	prompt(t, conn, id, "the old question")
	for range 7 {
		prompt(t, conn, id, "a recent question")
	}
	raw, err := conn.CallExtension(ctx, CompactMethod, map[string]any{"sessionId": id})
	if err != nil || strings.Contains(string(raw), `"skipped"`) {
		t.Fatalf("compact: %s, %v", raw, err)
	}
	if strings.Contains(sessionFile(t, id, "transcript.json"), "the old reply") {
		t.Fatal("the old reply is still in the context")
	}
	if _, err := conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: id}); err != nil {
		t.Fatal(err)
	}
	resumed := connectClient(t, cfg, &recorder{})
	if _, err := resumed.LoadSession(ctx, acp.LoadSessionRequest{SessionId: id, Cwd: cwd, McpServers: []acp.McpServer{}}); err != nil {
		t.Fatal(err)
	}
	calls := f.Requests()
	raw, err = resumed.CallExtension(ctx, CopyArchiveMethod, map[string]any{"sessionId": id})
	var got struct {
		Snapshots  [][]agent.CopyBlock
		Incomplete bool
	}
	if err != nil || json.Unmarshal(raw, &got) != nil || got.Incomplete || len(got.Snapshots) != 1 {
		t.Fatalf("copy archive: %s, %v", raw, err)
	}
	if blocks := got.Snapshots[0]; len(blocks) < 2 || blocks[0].Text != "> the old question" || blocks[1].Text != "the old reply" {
		t.Fatalf("archive is missing the older exchange: %v", blocks)
	}
	if f.Requests() != calls {
		t.Fatal("copying the archive called the model")
	}
}
