package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// On a chat completions tier whose replies carry reasoning_details, the loop
// sends them back after each command. An edit of the transcript drops the
// reasoning from the first changed message on, as on the other formats.
func TestChatReasoningGoesBackUntilAnEdit(t *testing.T) {
	llm.Retries = 0
	var commands []string
	var requests []string // the reasoning in each request's replies
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Details []struct {
					Text string `json:"text"`
				} `json:"reasoning_details"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var got []string
		for _, m := range body.Messages {
			if m.Role == "assistant" {
				text := "-"
				if len(m.Details) > 0 {
					text = m.Details[0].Text
				}
				got = append(got, text)
			}
		}
		n := len(requests)
		requests = append(requests, strings.Join(got, " "))
		w.Header().Set("Content-Type", "application/json")
		if n >= len(commands) {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Done."},"finish_reason":"stop"}]}`)
			return
		}
		args, _ := json.Marshal(map[string]any{"command": commands[n]})
		call, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("c%d", n), "type": "function", "function": map[string]any{"name": "bash", "arguments": string(args)}})
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"","reasoning_details":[{"type":"reasoning.text","text":"r%d","index":0}],"tool_calls":[%s]},"finish_reason":"tool_calls"}]}`, n, call)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
	t.Setenv("TEST_KEY", "k")
	s, err := New(&config.Config{Main: "strong", DefaultTimeoutS: 20, Tiers: map[string]llm.Model{
		"strong": {API: "openai", BaseURL: srv.URL, KeyEnv: "TEST_KEY", Model: "m", Stream: "off"},
	}}, Options{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	commands = []string{"echo one", "echo two", `python3 -c '
import json, sys
m = json.load(open(sys.argv[1]))
m[3]["content"] = "edited"
json.dump(m, open(sys.argv[1], "w"))' '` + filepath.Join(s.Dir, "transcript.json") + `'`}
	if res, err := s.Prompt(context.Background(), "go", nil, Events{}); err != nil || res.Text != "Done." {
		t.Fatalf("result = %+v, %v", res, err)
	}
	// Messages: prompt, reply 0, result, reply 1 (edited), result, reply 2.
	if got, want := strings.Join(requests, "|"), "|r0|r0 r1|r0 - -"; got != want {
		t.Errorf("reasoning sent per request = %q, want %q", got, want)
	}
}
