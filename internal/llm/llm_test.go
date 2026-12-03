package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOpenAIRoundTrip(t *testing.T) {
	var got map[string]json.RawMessage
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("authorization")
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"Checking.",
			"tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\",\"timeout_s\":30}"}},
			              {"id":"c2","type":"function","function":{"name":"python","arguments":"{}"}}]}}],
			"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":60}}}`)
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, err := New(Model{API: "openai", BaseURL: srv.URL + "/v1", KeyEnv: "K", Model: "gpt-6-luna", Effort: "low",
		Extra: map[string]json.RawMessage{"user": json.RawMessage(`"team-a"`)}})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := c.Send(context.Background(), "SYS", []json.RawMessage{c.UserMessage("hi", nil)}, true, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer secret" {
		t.Errorf("auth = %q", auth)
	}
	if string(got["user"]) != `"team-a"` || string(got["reasoning_effort"]) != `"low"` {
		t.Errorf("body = %v", got)
	}
	if !strings.Contains(string(got["messages"]), `{"content":"SYS","role":"system"}`) {
		t.Errorf("system message missing: %s", got["messages"])
	}
	if reply.Stop != StopTool || len(reply.Calls) != 2 || reply.Calls[0].Command != "ls" || reply.Calls[0].TimeoutS != 30 {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Calls[1].Bad == "" {
		t.Errorf("an unknown tool should be answered with an error")
	}
	if reply.Usage != (Usage{In: 40, Out: 7, CacheRead: 60}) {
		t.Errorf("usage = %+v", reply.Usage)
	}
	// The results answer each call by id, with the note on the last one.
	res := c.ToolResults(reply.Calls, []string{"a.txt", "nope"}, "[harness] turn 1")
	if len(res) != 2 || !strings.Contains(string(res[0]), `"tool_call_id":"c1"`) || !strings.Contains(string(res[1]), `nope\n\n[harness] turn 1`) {
		t.Errorf("results = %s", res)
	}
}

func TestAnthropicRetriesThenSucceeds(t *testing.T) {
	Retries, RetryBase = 3, time.Millisecond
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if r.Header.Get("x-api-key") != "secret" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("headers = %v", r.Header)
		}
		switch n {
		case 1:
			http.Error(w, `{"error":{"type":"overloaded_error"}}`, 529)
		case 2: // the stream ends before message_stop
			_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n")
		default:
			_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3}}}\n\n"+
				"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n"+
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n"+
				"data: {\"type\":\"message_stop\"}\n\n")
		}
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, _ := New(Model{API: "anthropic", BaseURL: srv.URL, KeyEnv: "K", Model: "claude-opus-5-5"})
	reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{})
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 || reply.Text != "ok" || reply.Stop != StopEnd || reply.Usage.In != 3 || reply.Usage.Out != 2 {
		t.Errorf("n = %d reply = %+v", n, reply)
	}
}

func TestBadRequestIsNotRetried(t *testing.T) {
	Retries, RetryBase = 3, time.Millisecond
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		http.Error(w, `{"error":{"type":"invalid_request_error","message":"nope"}}`, 400)
	}))
	defer srv.Close()
	c, _ := New(Model{API: "anthropic", BaseURL: srv.URL, Model: "m"})
	_, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{})
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Status != 400 || n != 1 {
		t.Errorf("err = %v after %d requests", err, n)
	}
}

func TestCacheMarkGoesOnACopy(t *testing.T) {
	msgs := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"hello"}`),
		json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"thinking","thinking":"t","signature":"s"}]}`),
	}
	orig := string(msgs[1])
	out := withCacheMark(msgs)
	if string(msgs[1]) != orig {
		t.Errorf("the stored message was changed: %s", msgs[1])
	}
	if !strings.Contains(string(out[1]), `{"cache_control":{"type":"ephemeral"},"text":"a","type":"text"}`) {
		t.Errorf("the mark should be on the text block, not the reasoning: %s", out[1])
	}
	one := withCacheMark(msgs[:1])
	if !strings.Contains(string(one[0]), `"cache_control"`) || !strings.Contains(string(one[0]), `"text":"hello"`) {
		t.Errorf("string content should become a marked text block: %s", one[0])
	}
}

func TestStripThinkingKeepsToolCalls(t *testing.T) {
	c, _ := New(Model{API: "anthropic", Model: "m"})
	msgs := []json.RawMessage{
		json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"a","signature":"s"},{"type":"text","text":"x"}]}`),
		json.RawMessage(`{"role":"assistant","content":[{"type":"thinking","thinking":"b","signature":"s"},{"type":"tool_use","id":"1","name":"bash","input":{}}]}`),
		json.RawMessage(`{"role":"assistant","content":[{"type":"redacted_thinking","data":"zz"}]}`),
	}
	out := c.StripThinking(msgs, 1)
	if !strings.Contains(string(out[0]), `"thinking"`) {
		t.Errorf("messages before the start index keep their reasoning: %s", out[0])
	}
	if strings.Contains(string(out[1]), `thinking`) || !strings.Contains(string(out[1]), `tool_use`) {
		t.Errorf("out[1] = %s", out[1])
	}
	if strings.Contains(string(out[2]), `redacted`) || !strings.Contains(string(out[2]), `"type":"text"`) {
		t.Errorf("a message left empty gets a placeholder: %s", out[2])
	}
}

func TestPriceOf(t *testing.T) {
	if p := (Model{Model: "anthropic/claude-opus-5-5"}).PriceOf(); p.In != 4 || p.Out != 20 {
		t.Errorf("opus price = %+v", p)
	}
	if p := (Model{Model: "unknown-model"}).PriceOf(); p != (Price{}) {
		t.Errorf("unknown price = %+v", p)
	}
	u := Usage{In: 1_000_000, Out: 100_000, CacheRead: 2_000_000}
	if got := u.Cost(Price{In: 4, Out: 20, CacheRead: 0.2}); got != 4+2+0.4 {
		t.Errorf("cost = %v", got)
	}
}
