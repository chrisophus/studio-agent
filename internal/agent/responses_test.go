package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/fakellm"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// responsesFake answers the Responses API: step i runs commands[i] with a
// reasoning item before the call, and the step after the last one replies.
type responsesFake struct {
	mu       sync.Mutex
	commands []string
	// reply is the text that ends the script; "Done." when empty.
	reply string
	// fail makes every request an error.
	fail   bool
	inputs [][]map[string]any
}

func (f *responsesFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Input []map[string]any `json:"input"`
	}
	_ = json.Unmarshal(raw, &body)
	if f.fail {
		http.Error(w, `{"error":{"message":"down"}}`, http.StatusBadRequest)
		return
	}
	n := len(f.inputs)
	f.inputs = append(f.inputs, body.Input)
	w.Header().Set("Content-Type", "application/json")
	if n >= len(f.commands) {
		text := f.reply
		if text == "" {
			text = "Done."
		}
		out, _ := json.Marshal([]any{map[string]any{"type": "message", "id": "msg_end", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": text}}}})
		_, _ = fmt.Fprintf(w, `{"status":"completed","output":%s,"usage":{"input_tokens":10,"output_tokens":2}}`, out)
		return
	}
	args, _ := json.Marshal(map[string]any{"command": f.commands[n]})
	out, _ := json.Marshal([]any{
		map[string]any{"type": "reasoning", "id": fmt.Sprintf("rs_%d", n), "summary": []any{}, "encrypted_content": fmt.Sprintf("ENC%d", n)},
		map[string]any{"type": "function_call", "id": fmt.Sprintf("fc_%d", n), "call_id": fmt.Sprintf("c%d", n), "name": "bash", "arguments": string(args)},
	})
	_, _ = fmt.Fprintf(w, `{"status":"completed","output":%s,"usage":{"input_tokens":10,"output_tokens":2}}`, out)
}

// kinds names each input item of request n by its type, or its role.
func (f *responsesFake) kinds(n int) string {
	var kinds []string
	for _, it := range f.inputs[n] {
		kind, _ := it["type"].(string)
		if kind == "" {
			kind, _ = it["role"].(string)
		}
		kinds = append(kinds, kind)
	}
	return strings.Join(kinds, " ")
}

func responsesSession(t *testing.T, f *responsesFake) *Session {
	t.Helper()
	llm.Retries = 0
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	cfg := &config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "responses", BaseURL: srv.URL, KeyEnv: "TEST_KEY", Model: "gpt-6-luna", Stream: "off"},
	}}
	s, err := New(cfg, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The loop on a Responses tier: each reply is one entry of the conversation,
// and the next request sends its reasoning back with the call and the result.
func TestResponsesLoop(t *testing.T) {
	f := &responsesFake{commands: []string{"echo one", "echo two"}}
	s := responsesSession(t, f)
	res, err := s.Prompt(context.Background(), "go", nil, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stop != llm.StopEnd || res.Text != "Done." {
		t.Fatalf("result = %+v", res)
	}
	if got := f.kinds(2); got != "user reasoning function_call function_call_output reasoning function_call function_call_output" {
		t.Fatalf("third request: %s", got)
	}
	in := f.inputs[2]
	if in[1]["encrypted_content"] != "ENC0" || in[4]["encrypted_content"] != "ENC1" {
		t.Errorf("reasoning was not sent back: %v %v", in[1], in[4])
	}
	if out, _ := in[3]["output"].(string); in[3]["call_id"] != "c0" || !strings.Contains(out, "one\n[exit code: 0]") {
		t.Errorf("first result = %v", in[3])
	}
	// user, reply, result, reply, result, reply
	if n := len(s.Messages()); n != 6 {
		t.Errorf("%d entries in the conversation, want 6: %s", n, s.Messages())
	}
	again, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Messages()) != 6 {
		t.Errorf("reloaded %d entries, want 6", len(again.Messages()))
	}
	var shown []string
	for _, p := range again.History() {
		shown = append(shown, string(p.Kind))
	}
	if strings.Join(shown, " ") != "user call result call result text" {
		t.Errorf("history: %v", shown)
	}
}

// When the model edits its transcript, the reasoning written after the edit
// goes, as on the other formats, and the request is still well formed.
func TestResponsesModelEditsItsTranscript(t *testing.T) {
	edit := `python3 - <<'EOF'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[2]["content"] = "(long output removed)"
json.dump(m, open(p, "w"))
EOF`
	f := &responsesFake{commands: []string{"seq 1 500", edit}}
	s := responsesSession(t, f)
	if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
		t.Fatal(err)
	}
	if got := f.kinds(2); got != "user reasoning function_call function_call_output function_call function_call_output" {
		t.Fatalf("third request: %s", got)
	}
	in := f.inputs[2]
	if in[3]["output"] != "(long output removed)" {
		t.Errorf("the edited result was not sent: %v", in[3])
	}
	if in[1]["encrypted_content"] != "ENC0" {
		t.Errorf("reasoning before the edit should stay: %v", in[1])
	}
	if _, ok := in[4]["id"]; ok {
		t.Errorf("a call whose reasoning was removed kept its id: %v", in[4])
	}
}

// A Responses tier's system prompt describes how the transcript is kept; the
// other formats keep the API's own messages and say nothing.
func TestResponsesPromptDescribesTheTranscript(t *testing.T) {
	s := responsesSession(t, &responsesFake{})
	for _, want := range []string{
		"$STUDIO_AGENT_SESSION/transcript.json is not the Responses API's input list",
		`{"role":"assistant","output":[...]}`,
		`{"role":"tool","tool_call_id":"<the function_call's call_id>","content":"<text>"}`,
	} {
		if !strings.Contains(s.Meta.System, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	a := newSession(t, fakellm.New(t))
	if strings.Contains(a.Meta.System, "input list") {
		t.Errorf("an Anthropic session's prompt describes the Responses layout")
	}
}

// The layout the prompt gives is the one the framework accepts: an edit in
// those shapes is sent, and a bare item at the top level is refused.
func TestResponsesEditShapes(t *testing.T) {
	for _, tc := range []struct{ name, entry, want string }{
		{"wrapped", `{"role": "tool", "tool_call_id": "c0", "content": "short"}`, "short"},
		{"bare", `{"type": "function_call_output", "call_id": "c0", "output": "short"}`, "one\n[exit code: 0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edit := `python3 - <<'EOF'
import json, os
p = os.environ["STUDIO_AGENT_SESSION"] + "/transcript.json"
m = json.load(open(p))
m[2] = json.loads('` + tc.entry + `')
json.dump(m, open(p, "w"))
EOF`
			f := &responsesFake{commands: []string{"echo one", edit}}
			s := responsesSession(t, f)
			if _, err := s.Prompt(context.Background(), editFirstMessage, nil, Events{}); err != nil {
				t.Fatal(err)
			}
			out, _ := f.inputs[2][3]["output"].(string)
			if f.inputs[2][3]["type"] != "function_call_output" || !strings.Contains(out, tc.want) {
				t.Errorf("first result as sent = %v", f.inputs[2][3])
			}
		})
	}
}

// dropFirstResult removes the tool result of the first call from the
// conversation, as an edit of transcript.json can.
func dropFirstResult(t *testing.T, s *Session) {
	t.Helper()
	msgs := s.Messages()
	if len(msgs) < 3 || !strings.Contains(string(msgs[2]), `"role":"tool"`) {
		t.Fatalf("entry 2 is not a tool result: %s", msgs)
	}
	s.messages = append(append([]json.RawMessage(nil), msgs[:2]...), msgs[3:]...)
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
}

// checkRepaired checks request n: the call the edit left unanswered has its
// placeholder right after the reply that made it, nothing of the history is
// dropped and the newest prompt is last.
func checkRepaired(t *testing.T, f *responsesFake, n int) {
	t.Helper()
	if got := f.kinds(n); got != "user reasoning function_call function_call_output message user" {
		t.Fatalf("request %d: %s", n, got)
	}
	in := f.inputs[n]
	if out, _ := in[3]["output"].(string); in[3]["call_id"] != "c0" || !strings.Contains(out, "no result was recorded") {
		t.Errorf("placeholder = %v", in[3])
	}
	if in[5]["content"] != "carry on" {
		t.Errorf("last item = %v", in[5])
	}
}

// An edit that deletes a tool result: the next request still pairs the call.
func TestResponsesPairsAfterDeletedResult(t *testing.T) {
	f := &responsesFake{commands: []string{"echo one"}}
	s := responsesSession(t, f)
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	dropFirstResult(t, s)
	if _, err := s.Prompt(context.Background(), "carry on", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	checkRepaired(t, f, 2)
}

// The same after the session is saved and resumed.
func TestResponsesPairsAfterDeletedResultAndResume(t *testing.T) {
	f := &responsesFake{commands: []string{"echo one"}}
	s := responsesSession(t, f)
	if _, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	dropFirstResult(t, s)
	again, err := Load(s.cfg, s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Prompt(context.Background(), "carry on", nil, Events{}); err != nil {
		t.Fatal(err)
	}
	checkRepaired(t, f, 2)
}
