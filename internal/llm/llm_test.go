package llm

import (
	"context"
	"encoding/json"
	"fmt"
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
		if _, ok := got["stream"]; ok {
			t.Errorf("stream asked for although it is off")
		}
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":"Checking.",
			"tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\",\"timeout_s\":30}"}},
			              {"id":"c2","type":"function","function":{"name":"python","arguments":"{}"}}]}}],
			"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":60}}}`)
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, err := New(Model{API: "openai", BaseURL: srv.URL + "/v1", KeyEnv: "K", Model: "gpt-6-luna", Effort: "low", Stream: "off",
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

// Search on a chat completions tier sends OpenRouter's web_search server
// tool, reads the searches the usage reports, and keeps the message in the
// chat completions shape.
func TestOpenAISearch(t *testing.T) {
	var got map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"Go 1.27.5, https://go.dev/dl/"}}],
			"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":40},
			         "server_tool_use_details":{"web_search_requests":3}}}`)
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, err := New(Model{API: "openai", BaseURL: srv.URL, KeyEnv: "K", Model: "m", Stream: "off", Search: OpenRouterSearch})
	if err != nil {
		t.Fatal(err)
	}
	if !c.Model().CanSearch() {
		t.Fatal("an openrouter search tier cannot search")
	}
	reply, err := c.(Searcher).Search(context.Background(), "SYS", "latest Go?", 3)
	if err != nil {
		t.Fatal(err)
	}
	tools := string(got["tools"])
	if !strings.Contains(tools, `"openrouter:web_search"`) || !strings.Contains(tools, `"max_uses":3`) {
		t.Errorf("tools = %s", tools)
	}
	msgs := string(got["messages"])
	if !strings.Contains(msgs, `"role":"system"`) || !strings.Contains(msgs, "latest Go?") {
		t.Errorf("messages = %s", msgs)
	}
	if string(got["max_completion_tokens"]) != "8000" {
		t.Errorf("max_completion_tokens = %s", got["max_completion_tokens"])
	}
	if reply.Text != "Go 1.27.5, https://go.dev/dl/" || reply.Stop != StopEnd || reply.Searches != 3 {
		t.Errorf("reply = %+v", reply)
	}
	if reply.Usage != (Usage{In: 60, Out: 20, CacheRead: 40}) {
		t.Errorf("usage = %+v", reply.Usage)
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
	retries, firstBytes := 0, 0
	reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{
		Retry:     func(error) { retries++ },
		FirstByte: func() { firstBytes++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 || reply.Text != "ok" || reply.Stop != StopEnd || reply.Usage.In != 4 || reply.Usage.Out != 2 {
		t.Errorf("n = %d reply = %+v", n, reply)
	}
	// Two tries failed; the two that answered 200 each streamed a first byte.
	if retries != 2 || firstBytes != 2 {
		t.Errorf("retries = %d, first bytes = %d", retries, firstBytes)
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
	out := withCacheMark(msgs, json.RawMessage(`{"type":"ephemeral"}`))
	if string(msgs[1]) != orig {
		t.Errorf("the stored message was changed: %s", msgs[1])
	}
	if !strings.Contains(string(out[1]), `{"cache_control":{"type":"ephemeral"},"text":"a","type":"text"}`) {
		t.Errorf("the mark should be on the text block, not the reasoning: %s", out[1])
	}
	one := withCacheMark(msgs[:1], json.RawMessage(`{"type":"ephemeral"}`))
	if !strings.Contains(string(one[0]), `"cache_control"`) || !strings.Contains(string(one[0]), `"text":"hello"`) {
		t.Errorf("string content should become a marked text block: %s", one[0])
	}
}

// With cache_ttl "1h" both breakpoints, the system prompt and the last
// message, carry the one-hour lifetime; otherwise neither carries a ttl.
func TestAnthropicCacheTTL(t *testing.T) {
	for _, ttl := range []string{"", "5m", "1h"} {
		t.Run("ttl="+ttl, func(t *testing.T) {
			var body struct {
				System   []map[string]json.RawMessage `json:"system"`
				Messages []struct {
					Content []map[string]json.RawMessage `json:"content"`
				} `json:"messages"`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Errorf("body: %v", err)
				}
				sse(w, `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
					`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
					`{"type":"message_stop"}`)
			}))
			defer srv.Close()
			c, _ := New(Model{API: "anthropic", BaseURL: srv.URL, Model: "m", CacheTTL: ttl})
			if _, err := c.Send(context.Background(), "be brief", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{}); err != nil {
				t.Fatal(err)
			}
			want := `{"type":"ephemeral"}`
			if ttl == "1h" {
				want = `{"type":"ephemeral","ttl":"1h"}`
			}
			if len(body.System) != 1 || string(body.System[0]["cache_control"]) != want {
				t.Errorf("system = %v, want mark %s", body.System, want)
			}
			last := body.Messages[len(body.Messages)-1].Content
			if got := string(last[len(last)-1]["cache_control"]); got != want {
				t.Errorf("last message mark = %s, want %s", got, want)
			}
		})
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

// A one-hour cache write costs twice the input price, or the tier's own
// cache_write_1h; a five-minute write costs the table's cache_write.
func TestCacheWriteCostByTTL(t *testing.T) {
	u := Usage{CacheWrite: 1_000_000}
	for _, tc := range []struct {
		m    Model
		want float64
	}{
		{Model{Model: "claude-opus-5-5"}, 5},
		{Model{Model: "claude-opus-5-5", CacheTTL: "5m"}, 5},
		{Model{Model: "claude-opus-5-5", CacheTTL: "1h"}, 8},
		{Model{Model: "x", CacheTTL: "1h", Price: &Price{In: 3, CacheWrite: 3.75}}, 6},
		{Model{Model: "x", CacheTTL: "1h", Price: &Price{In: 3, CacheWrite: 3.75, CacheWrite1h: 7}}, 7},
		{Model{Model: "x", Price: &Price{In: 3, CacheWrite: 3.75, CacheWrite1h: 7}}, 3.75},
	} {
		if got := u.Cost(tc.m.PriceOf()); got != tc.want {
			t.Errorf("%s ttl %q price %+v: cost = %v, want %v", tc.m.Model, tc.m.CacheTTL, tc.m.Price, got, tc.want)
		}
	}
}

// sse writes chunks as server-sent events.
func sse(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, c := range chunks {
		_, _ = io.WriteString(w, "data: "+c+"\n\n")
	}
}

// The chat completions reply streams: text is reported as it arrives, and
// tool calls are rebuilt from pieces matched by index.
func TestOpenAIStream(t *testing.T) {
	var got map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		sse(w,
			`{"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
			`{"choices":[{"index":0,"delta":{"reasoning_content":"think"}}]}`,
			`{"choices":[{"index":0,"delta":{"content":"Check"}}]}`,
			`{"choices":[{"index":0,"delta":{"content":"ing."}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"bash","arguments":""}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"comm"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"ba","arguments":"{\"command\""}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"and\":\"ls\",\"timeout_s\":30}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"name":"sh","arguments":":\"pwd\"}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":null}`,
			`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":60}}}`,
			`[DONE]`)
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, err := New(Model{API: "openai", BaseURL: srv.URL, KeyEnv: "K", Model: "gpt-6-luna"})
	if err != nil {
		t.Fatal(err)
	}
	var texts, thoughts []string
	reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, true, Events{
		Text:    func(d string) { texts = append(texts, d) },
		Thought: func(d string) { thoughts = append(thoughts, d) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got["stream"]) != "true" || string(got["stream_options"]) != `{"include_usage":true}` {
		t.Errorf("body = %v", got)
	}
	if strings.Join(texts, "|") != "Check|ing." || strings.Join(thoughts, "|") != "think" {
		t.Errorf("texts %q, thoughts %q", texts, thoughts)
	}
	if reply.Text != "Checking." || reply.Stop != StopTool || len(reply.Calls) != 2 ||
		reply.Calls[0] != (ToolCall{ID: "c1", Command: "ls", TimeoutS: 30}) || reply.Calls[1] != (ToolCall{ID: "c2", Command: "pwd"}) {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Usage != (Usage{In: 40, Out: 7, CacheRead: 60}) {
		t.Errorf("usage = %+v", reply.Usage)
	}
	want := `{"content":"Checking.","role":"assistant","tool_calls":[` +
		`{"id":"c1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\",\"timeout_s\":30}"}},` +
		`{"id":"c2","type":"function","function":{"name":"bash","arguments":"{\"command\":\"pwd\"}"}}]}`
	if string(reply.Message) != want {
		t.Errorf("message:\n%s\nwant:\n%s", reply.Message, want)
	}
}

// Streamed or not, the finish reason and a refusal map to the same stops.
func TestOpenAIStreamStops(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		stop   string
		detail string
	}{
		{"end", []string{`{"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`, `[DONE]`}, StopEnd, ""},
		{"length", []string{`{"choices":[{"delta":{"content":"hi"},"finish_reason":"length"}]}`, `[DONE]`}, StopMaxTokens, ""},
		{"filter", []string{`{"choices":[{"delta":{},"finish_reason":"content_filter"}]}`, `[DONE]`}, StopRefusal, ""},
		{"refusal", []string{`{"choices":[{"delta":{"refusal":"I can"}}]}`, `{"choices":[{"delta":{"refusal":"not."},"finish_reason":"stop"}]}`, `[DONE]`}, StopRefusal, "I cannot."},
		// A server that leaves out [DONE] has still finished.
		{"no done", []string{`{"choices":[{"delta":{"content":"hi"},"finish_reason":"stop"}]}`}, StopEnd, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sse(w, tc.chunks...) }))
			defer srv.Close()
			t.Setenv("K", "secret")
			c, _ := New(Model{API: "openai", BaseURL: srv.URL, KeyEnv: "K", Model: "m"})
			reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, true, Events{})
			if err != nil {
				t.Fatal(err)
			}
			if reply.Stop != tc.stop || reply.Detail != tc.detail {
				t.Errorf("stop %q detail %q", reply.Stop, reply.Detail)
			}
		})
	}
}

// A stream cut off before it finished is retried; a server that ignores
// stream and answers whole is read all the same.
func TestOpenAIStreamRetriesAndWholeAnswers(t *testing.T) {
	Retries, RetryBase = 3, time.Millisecond
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		switch n {
		case 1:
			sse(w, `{"choices":[{"delta":{"content":"par"}}]}`)
		case 2:
			sse(w, `{"error":{"message":"overloaded"}}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"whole"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
		}
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, _ := New(Model{API: "openai", BaseURL: srv.URL, KeyEnv: "K", Model: "m"})
	var text string
	reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false,
		Events{Text: func(d string) { text += d }})
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 || reply.Text != "whole" || reply.Stop != StopEnd || reply.Usage.In != 5 || !strings.HasSuffix(text, "whole") {
		t.Errorf("n %d, reply %+v, text %q", n, reply, text)
	}
}

func TestAnthropicEndpoint(t *testing.T) {
	for base, want := range map[string]string{
		"":                          "https://api.anthropic.com/v1/messages",
		"https://api.anthropic.com": "https://api.anthropic.com/v1/messages",
		"https://proxy.example/v1/": "https://proxy.example/v1/messages",
		"http://127.0.0.1:8899/anthropic/messages": "http://127.0.0.1:8899/anthropic/messages",
	} {
		if got := anthropicEndpoint(base); got != want {
			t.Errorf("anthropicEndpoint(%q) = %q, want %q", base, got, want)
		}
	}
}

func anthropicDelta(text string) string {
	return "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" + text + "\"}}\n\n"
}

const (
	anthropicStart = "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"
	anthropicStop = "data: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n"
)

// streamCase runs Send against a server whose first try is dead and whose
// second is good, for both wire formats.
func holdClients(t *testing.T, first, second func(w http.ResponseWriter), api string) Client {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			first(w)
		} else {
			second(w)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("K", "secret")
	c, _ := New(Model{API: api, BaseURL: srv.URL, KeyEnv: "K", Model: "m"})
	return c
}

func TestRetriedStreamShowsTextOnce(t *testing.T) {
	Retries, RetryBase = 3, time.Millisecond
	oldHold := Hold
	defer func() { Hold = oldHold }()

	type wire struct {
		api          string
		dead         func(w http.ResponseWriter)
		afterRelease func(w http.ResponseWriter)
		good         func(w http.ResponseWriter)
	}
	wires := map[string]wire{
		"anthropic": {
			api:  "anthropic",
			dead: func(w http.ResponseWriter) { _, _ = io.WriteString(w, anthropicStart+anthropicDelta("Hel")) },
			afterRelease: func(w http.ResponseWriter) {
				_, _ = io.WriteString(w, anthropicStart+anthropicDelta("Hel")+"data: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			},
			good: func(w http.ResponseWriter) {
				_, _ = io.WriteString(w, anthropicStart+anthropicDelta("Hello")+anthropicStop)
			},
		},
		"openai": {
			api:  "openai",
			dead: func(w http.ResponseWriter) { sse(w, `{"choices":[{"delta":{"content":"Hel"}}]}`) },
			afterRelease: func(w http.ResponseWriter) {
				sse(w, `{"choices":[{"delta":{"content":"Hel"}}]}`, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"bash","arguments":"{"}}]}}]}`)
			},
			good: func(w http.ResponseWriter) {
				sse(w, `{"choices":[{"delta":{"content":"Hello"}}]}`, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, "[DONE]")
			},
		},
	}
	for name, wr := range wires {
		t.Run(name+"/dies in the hold", func(t *testing.T) {
			Hold = time.Minute
			c := holdClients(t, wr.dead, wr.good, wr.api)
			var log []string
			reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{
				Text:    func(d string) { log = append(log, "text:"+d) },
				Discard: func(n int) { log = append(log, "discard") },
			})
			if err != nil || reply.Text != "Hello" {
				t.Fatalf("reply %+v err %v", reply, err)
			}
			if strings.Join(log, ",") != "text:Hello" {
				t.Errorf("log = %v", log)
			}
		})
		t.Run(name+"/dies after release", func(t *testing.T) {
			Hold = time.Minute
			c := holdClients(t, wr.afterRelease, wr.good, wr.api)
			var log []string
			reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{
				Text:    func(d string) { log = append(log, "text:"+d) },
				Discard: func(n int) { log = append(log, fmt.Sprintf("discard:%d", n)) },
			})
			if err != nil || reply.Text != "Hello" {
				t.Fatalf("reply %+v err %v", reply, err)
			}
			if strings.Join(log, ",") != "text:Hel,discard:3,text:Hello" {
				t.Errorf("log = %v", log)
			}
		})
		t.Run(name+"/dies after the hold time", func(t *testing.T) {
			Hold = 20 * time.Millisecond
			c := holdClients(t, func(w http.ResponseWriter) {
				wr.dead(w)
				w.(http.Flusher).Flush()
				time.Sleep(200 * time.Millisecond)
			}, wr.good, wr.api)
			var log []string
			_, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{
				Text:    func(d string) { log = append(log, "text:"+d) },
				Discard: func(n int) { log = append(log, fmt.Sprintf("discard:%d", n)) },
			})
			if err != nil || strings.Join(log, ",") != "text:Hel,discard:3,text:Hello" {
				t.Errorf("log = %v err %v", log, err)
			}
		})
		t.Run(name+"/uninterrupted", func(t *testing.T) {
			Hold = time.Minute
			c := holdClients(t, wr.good, wr.good, wr.api)
			start := time.Now()
			var got string
			_, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{
				Text: func(d string) { got += d },
			})
			if err != nil || got != "Hello" || time.Since(start) > 5*time.Second {
				t.Errorf("got %q err %v after %v", got, err, time.Since(start))
			}
		})
	}
}

func TestPostKeepsCompleteReplyAfterCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	lost, err := post(ctx, Model{}, srv.URL, map[string]any{}, Events{}, func(resp *http.Response, _ Events, _ *Usage) error {
		_, _ = io.ReadAll(resp.Body)
		cancel() // the context ends after the reply was read in full
		return nil
	})
	if err != nil || lost != (Usage{}) {
		t.Errorf("err = %v lost = %+v, want the reply kept", err, lost)
	}
}

func TestHaikuLongPromptCost(t *testing.T) {
	p := Model{Model: "claude-haiku-5-5"}.PriceOf()
	near := func(got, want float64) {
		t.Helper()
		if d := got - want; d > 1e-9 || d < -1e-9 {
			t.Errorf("cost = %v, want %v", got, want)
		}
	}
	short := Usage{In: 50_000, Out: 1000, CacheRead: 50_000}
	long := Usage{In: 50_001, Out: 1000, CacheRead: 50_000}
	near(short.Cost(p), (50_000*0.10+1000*0.50+50_000*0.01)/1e6)
	near(long.Cost(p), (50_001*0.50+1000*2.50+50_000*0.05)/1e6)
	w := Usage{CacheWrite: 100_001, Out: 10}
	near(w.Cost(p), (100_001*0.625+10*2.50)/1e6)
	// summed usage would be priced wrongly; per-reply sum is what counts
	sum := short
	sum.Add(long)
	if sum.Cost(p) == short.Cost(p)+long.Cost(p) {
		t.Error("expected summed usage to differ from per-reply sum")
	}
	h := Model{Model: "claude-haiku-5-5", CacheTTL: "1h"}.PriceOf()
	near(Usage{CacheWrite: 1000}.Cost(h), 1000*0.20/1e6)
	near(Usage{CacheWrite: 100_001}.Cost(h), 100_001*1.00/1e6)
	o := Model{Model: "claude-opus-5-5"}.PriceOf()
	near(Usage{In: 200_000, Out: 1000}.Cost(o), (200_000*4+1000*20)/1e6)
}

func TestCheckPriceLong(t *testing.T) {
	bad := Model{Price: &Price{In: 1, Out: 2, Long: &LongPrice{In: 5, Out: 10}}}
	if bad.CheckPrice("x") == nil {
		t.Error("long price without over accepted")
	}
	ok := Model{Price: &Price{In: 1, Out: 2, Long: &LongPrice{Over: 10, In: 5, Out: 10, CacheRead: 1, CacheWrite: 6}}}
	if err := ok.CheckPrice("x"); err != nil {
		t.Error(err)
	}
	noCache := Model{Price: &Price{In: 1, Out: 2, Long: &LongPrice{Over: 10, In: 5, Out: 10}}}
	if noCache.CheckPrice("x") == nil {
		t.Error("long price without cache rates accepted")
	}
	u := Usage{In: 11}
	if got := ok.PriceOf().For(u).In; got != 5 {
		t.Errorf("For in = %v", got)
	}
}

func TestNoKeyTierExplainsAuthError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") == "" {
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"x-api-key header is required"}}`)
			return
		}
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"error":{"message":"invalid x-api-key"}}`)
	}))
	defer srv.Close()
	send := func(m Model) error {
		m.API, m.BaseURL, m.Model, m.Tier, m.ConfigPath = "anthropic", srv.URL, "claude-haiku-5-5", "cheap", "/cfg.json"
		c, err := New(m)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Send(context.Background(), "sys", []json.RawMessage{c.UserMessage("hi", nil)}, true, Events{})
		return err
	}
	err := send(Model{})
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"the cheap tier (claude-haiku-5-5) sent no key and the API answered 401", `"key_env"`, "/cfg.json", "ANTHROPIC_API_KEY", "x-api-key header is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "authentication_error") {
		t.Errorf("error shows the raw body: %q", err)
	}
	err = send(Model{Headers: map[string]string{"X-Api-Key": "bad"}})
	if err == nil || !strings.HasPrefix(err.Error(), "model API returned 401: ") {
		t.Errorf("tier with an auth header: %v", err)
	}
	t.Setenv("TEST_KEY_180", "k")
	err = send(Model{KeyEnv: "TEST_KEY_180"})
	if err == nil || !strings.HasPrefix(err.Error(), "model API returned 401: ") {
		t.Errorf("tier with key_env: %v", err)
	}
}

// NoCache puts no mark anywhere; CachePrefix(n) marks only message n-1 and
// leaves the system prompt's mark, so a request that extends a cached one
// reads the same prefix and writes nothing new.
func TestCacheModes(t *testing.T) {
	msgs := func(c Client) []json.RawMessage {
		return []json.RawMessage{
			c.UserMessage("one", nil),
			json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"two"}]}`),
			c.UserMessage("three", nil),
		}
	}
	for _, tc := range []struct {
		name       string
		wrap       func(context.Context) context.Context
		wantSystem bool
		wantMarked []bool // per message
	}{
		{"default", func(c context.Context) context.Context { return c }, true, []bool{false, false, true}},
		{"none", NoCache, false, []bool{false, false, false}},
		{"prefix 2", func(c context.Context) context.Context { return CachePrefix(c, 2) }, true, []bool{false, true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body struct {
				System   []map[string]json.RawMessage `json:"system"`
				Messages []struct {
					Content []map[string]json.RawMessage `json:"content"`
				} `json:"messages"`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Errorf("body: %v", err)
				}
				sse(w, `{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
					`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
					`{"type":"message_stop"}`)
			}))
			defer srv.Close()
			c, _ := New(Model{API: "anthropic", BaseURL: srv.URL, Model: "m"})
			if _, err := c.Send(tc.wrap(context.Background()), "sys", msgs(c), false, Events{}); err != nil {
				t.Fatal(err)
			}
			if got := len(body.System) == 1 && body.System[0]["cache_control"] != nil; got != tc.wantSystem {
				t.Errorf("system marked = %v, want %v", got, tc.wantSystem)
			}
			for i, m := range body.Messages {
				got := false
				for _, b := range m.Content {
					if b["cache_control"] != nil {
						got = true
					}
				}
				if got != tc.wantMarked[i] {
					t.Errorf("message %d marked = %v, want %v", i, got, tc.wantMarked[i])
				}
			}
		})
	}
}

func TestPriceKnownAndOutputCap(t *testing.T) {
	if !(Model{Model: "claude-opus-5-5"}).PriceKnown() || !(Model{Model: "x", Price: &Price{}}).PriceKnown() {
		t.Error("a listed or configured price is known")
	}
	if (Model{Model: "mystery-1"}).PriceKnown() {
		t.Error("an unlisted model has no known price")
	}
	if got := outputLimit(CapMaxTokens(context.Background(), 500), 0); got != 500 {
		t.Errorf("cap over no limit = %d", got)
	}
	if got := outputLimit(CapMaxTokens(context.Background(), 500), 300); got != 300 {
		t.Errorf("a cap above the tier's own limit = %d, want 300", got)
	}
	if got := outputLimit(context.Background(), 300); got != 300 {
		t.Errorf("no cap = %d", got)
	}
}

// Reasoning beside the content is reported under either name servers give it,
// once when both come, streamed or whole. It stays out of the kept message:
// only reasoning_details is known to be read back.
func TestOpenAIReasoningNames(t *testing.T) {
	for _, fields := range []string{`"reasoning_content":"why"`, `"reasoning":"why"`, `"reasoning":"why","reasoning_content":"why"`} {
		for _, stream := range []string{"", "off"} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if stream == "off" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"Hi.",`+fields+`},"finish_reason":"stop"}]}`)
					return
				}
				sse(w, `{"choices":[{"index":0,"delta":{"content":"",`+fields+`}}]}`,
					`{"choices":[{"index":0,"delta":{"content":"Hi."},"finish_reason":"stop"}]}`, `[DONE]`)
			}))
			t.Setenv("K", "secret")
			c, err := New(Model{API: "openai", BaseURL: srv.URL, KeyEnv: "K", Model: "m", Stream: stream})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, true, Events{
				Text:    func(d string) { got = append(got, "text "+d) },
				Thought: func(d string) { got = append(got, "thought "+d) },
			})
			srv.Close()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, "|") != "thought why|text Hi." {
				t.Errorf("%s, stream %q: reported %q", fields, stream, got)
			}
			if strings.Contains(string(reply.Message), "why") {
				t.Errorf("%s, stream %q: the kept message holds the reasoning: %s", fields, stream, reply.Message)
			}
		}
	}
}
