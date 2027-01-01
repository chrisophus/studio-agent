package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// kept is the reasoning_details of a stored message, "" when it has none.
func kept(t *testing.T, msg json.RawMessage) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(msg, &m); err != nil {
		t.Fatal(err)
	}
	return string(m[detailsField])
}

// OpenRouter's reasoning_details goes into the kept message, and so back with
// the next request: a stream's pieces joined into the blocks the model wrote,
// and blocks that are encrypted or of a type not known here as they came.
func TestOpenAIReasoningDetailsAreKept(t *testing.T) {
	pieces := []string{
		`{"type":"reasoning.text","text":"one ","id":"a","format":"f","index":0,"signature":null}`,
		`{"type":"reasoning.text","text":"<two>","index":0}`,
		`{"type":"reasoning.text","signature":"S","index":0}`,
		`{"type":"reasoning.text","text":"next","index":0}`,
		`{"type":"reasoning.summary","summary":"s","index":1}`,
		`{"type":"reasoning.summary","summary":"um","index":1}`,
		`{"type":"reasoning.summary","summary":"other","index":2}`,
		`{"type":"reasoning.encrypted","data":"AA","id":"e1","index":3}`,
		`{"type":"reasoning.encrypted","data":"BB","id":"e1","index":3}`,
		`{"type":"reasoning.new","x":1}`,
		`null`,
	}
	joined := `[{"type":"reasoning.text","text":"one <two>","id":"a","format":"f","index":0,"signature":"S"},` +
		`{"type":"reasoning.text","text":"next","index":0},` +
		`{"type":"reasoning.summary","summary":"sum","index":1},{"type":"reasoning.summary","summary":"other","index":2},` +
		`{"type":"reasoning.encrypted","data":"AA","id":"e1","index":3},{"type":"reasoning.encrypted","data":"BB","id":"e1","index":3},` +
		`{"type":"reasoning.new","x":1}]`
	for _, tc := range []struct{ name, stream, thinking, want string }{
		{"streamed", "", "", joined},
		{"whole", "off", "", joined},
		{"thinking off", "", "off", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []struct{ Messages []json.RawMessage }
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Messages []json.RawMessage }
				_ = json.NewDecoder(r.Body).Decode(&body)
				sent = append(sent, body)
				if tc.stream == "off" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Hi.","reasoning_details":`+joined+`},"finish_reason":"stop"}]}`)
					return
				}
				var chunks []string
				for _, p := range pieces {
					chunks = append(chunks, `{"choices":[{"index":0,"delta":{"content":"","reasoning_details":[`+p+`]}}]}`)
				}
				sse(w, append(chunks, `{"choices":[{"index":0,"delta":{"content":"Hi."},"finish_reason":"stop"}]}`, `[DONE]`)...)
			}))
			defer srv.Close()
			t.Setenv("K", "secret")
			c, err := New(Model{API: "openai", BaseURL: srv.URL, KeyEnv: "K", Model: "m", Stream: tc.stream, Thinking: tc.thinking})
			if err != nil {
				t.Fatal(err)
			}
			messages := []json.RawMessage{c.UserMessage("hi", nil)}
			for range 2 {
				reply, err := c.Send(context.Background(), "", messages, true, Events{})
				if err != nil {
					t.Fatal(err)
				}
				if reply.Text != "Hi." {
					t.Errorf("text = %q", reply.Text)
				}
				messages = append(messages, reply.Message, c.UserMessage("more", nil))
			}
			got := kept(t, sent[1].Messages[1])
			if tc.want == "" {
				if got != "" {
					t.Errorf("sent back %s, want none", got)
				}
				return
			}
			var a, b any
			if err := json.Unmarshal([]byte(got), &a); err != nil {
				t.Fatalf("sent back %q: %v", got, err)
			}
			_ = json.Unmarshal([]byte(tc.want), &b)
			if x, y := string(mustJSON(a)), string(mustJSON(b)); x != y {
				t.Errorf("sent back\n%s\nwant\n%s", x, y)
			}
		})
	}
}

func TestOpenAIStripThinking(t *testing.T) {
	reply := `{"role":"assistant","content":"x","reasoning_details":[{"type":"reasoning.text","text":"why"}],"tool_calls":[{"id":"c"}]}`
	in := raw(reply, `{"role":"user","content":"u"}`, reply)
	out := (&openaiClient{}).StripThinking(in, 1)
	if kept(t, out[0]) == "" || kept(t, out[2]) != "" {
		t.Errorf("from 1: %s", out)
	}
	if kept(t, in[2]) == "" {
		t.Error("the messages passed in were changed")
	}
	if want := `{"content":"x","role":"assistant","tool_calls":[{"id":"c"}]}`; string(out[2]) != want {
		t.Errorf("stripped = %s, want %s", out[2], want)
	}
}
