package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A whole reply: the request is in the Responses shape, the reply's items are
// kept as they came, and the next request sends them back with the results.
func TestResponsesRoundTrip(t *testing.T) {
	var bodies []map[string]json.RawMessage
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("authorization")
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path = %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var got map[string]json.RawMessage
		_ = json.Unmarshal(raw, &got)
		bodies = append(bodies, got)
		w.Header().Set("Content-Type", "application/json")
		if len(bodies) > 1 {
			_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"message","id":"msg_2","role":"assistant","content":[{"type":"output_text","text":"Done."}]}],"usage":{"input_tokens":9,"output_tokens":2}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"resp_1","status":"completed","output":[
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"plan"}],"encrypted_content":"ENC"},
			{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Checking.","annotations":[]}]},
			{"type":"function_call","id":"fc_1","call_id":"c1","name":"bash","arguments":"{\"command\":\"ls\",\"timeout_s\":30}","status":"completed"},
			{"type":"function_call","id":"fc_2","call_id":"c2","name":"python","arguments":"{}"}],
			"usage":{"input_tokens":100,"output_tokens":7,"input_tokens_details":{"cached_tokens":60}}}`)
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, err := New(Model{API: "responses", BaseURL: srv.URL + "/v1", KeyEnv: "K", Model: "gpt-6-luna", Effort: "low", Stream: "off",
		MaxTokens: 500, Extra: map[string]json.RawMessage{"user": json.RawMessage(`"team-a"`)}})
	if err != nil {
		t.Fatal(err)
	}
	msgs := []json.RawMessage{c.UserMessage("hi", []Image{{MediaType: "image/png", Data: "AAA"}})}
	reply, err := c.Send(context.Background(), "SYS", msgs, true, Events{})
	if err != nil {
		t.Fatal(err)
	}
	got := bodies[0]
	if auth != "Bearer secret" {
		t.Errorf("auth = %q", auth)
	}
	for field, want := range map[string]string{
		"user": `"team-a"`, "instructions": `"SYS"`, "store": `false`, "reasoning": `{"effort":"low"}`,
		"include": `["reasoning.encrypted_content"]`, "max_output_tokens": `500`,
		"input": `[{"content":[{"image_url":"data:image/png;base64,AAA","type":"input_image"},{"text":"hi","type":"input_text"}],"role":"user"}]`,
	} {
		if string(got[field]) != want {
			t.Errorf("%s = %s, want %s", field, got[field], want)
		}
	}
	if _, ok := got["stream"]; ok {
		t.Errorf("stream asked for although it is off")
	}
	if !strings.Contains(string(got["tools"]), `"name":"bash"`) || !strings.Contains(string(got["tools"]), `"type":"function"`) {
		t.Errorf("tools = %s", got["tools"])
	}
	if reply.Text != "Checking." || reply.Stop != StopTool || len(reply.Calls) != 2 ||
		reply.Calls[0] != (ToolCall{ID: "c1", Command: "ls", TimeoutS: 30}) {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Calls[1].Bad == "" {
		t.Errorf("an unknown tool should be answered with an error")
	}
	if reply.Usage != (Usage{In: 40, Out: 7, CacheRead: 60}) {
		t.Errorf("usage = %+v", reply.Usage)
	}
	if !strings.HasPrefix(string(reply.Message), `{"output":[{"type":"reasoning","id":"rs_1",`) || !strings.HasSuffix(string(reply.Message), `"role":"assistant"}`) {
		t.Errorf("message = %s", reply.Message)
	}

	// The results answer each call by id, with the note on the last one, and
	// the next request holds the reply's items and the results as items.
	res := c.ToolResults(reply.Calls, []string{"a.txt", "nope"}, "[harness] turn 1")
	msgs = append(append(msgs, reply.Message), res...)
	if _, err := c.Send(context.Background(), "SYS", msgs, true, Events{}); err != nil {
		t.Fatal(err)
	}
	var input []map[string]any
	if err := json.Unmarshal(bodies[1]["input"], &input); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range input {
		kind, _ := it["type"].(string)
		if kind == "" {
			kind, _ = it["role"].(string)
		}
		kinds = append(kinds, kind)
	}
	if strings.Join(kinds, " ") != "user reasoning message function_call function_call function_call_output function_call_output" {
		t.Fatalf("input items: %v", kinds)
	}
	if input[1]["encrypted_content"] != "ENC" || input[1]["id"] != "rs_1" || input[3]["id"] != "fc_1" {
		t.Errorf("the reply's items changed on the way back: %v", input[1:4])
	}
	if input[5]["call_id"] != "c1" || input[5]["output"] != "a.txt" || input[6]["output"] != "nope\n\n[harness] turn 1" {
		t.Errorf("results = %v", input[5:])
	}
	if _, ok := input[5]["role"]; ok {
		t.Errorf("a result item was sent with a role: %v", input[5])
	}
}

// The reply streams: text and reasoning summaries are reported as they
// arrive, and the items come from their done events.
func TestResponsesStream(t *testing.T) {
	var got map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got)
		sse(w,
			`{"type":"response.created","response":{"status":"in_progress","output":[]}}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`,
			`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":0}`,
			`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"think"}`,
			`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":1}`,
			`{"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"more"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"think"},{"type":"summary_text","text":"more"}],"encrypted_content":"ENC"}}`,
			`{"type":"response.output_text.delta","output_index":1,"delta":"Check"}`,
			`{"type":"response.output_text.delta","output_index":1,"delta":"ing."}`,
			`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"Checking."}]}}`,
			`{"type":"response.function_call_arguments.delta","output_index":2,"delta":"{\"comm"}`,
			`{"type":"response.output_item.done","output_index":2,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"bash","arguments":"{\"command\":\"ls\"}"}}`,
			// The last event of this server leaves the items out.
			`{"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":100,"output_tokens":7,"input_tokens_details":{"cached_tokens":60}}}}`)
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, err := New(Model{API: "responses", BaseURL: srv.URL + "/responses", KeyEnv: "K", Model: "gpt-6-luna", ThinkingDisplay: "on"})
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
	if string(got["stream"]) != "true" || string(got["reasoning"]) != `{"summary":"auto"}` || string(got["input"]) != `[{"content":"hi","role":"user"}]` {
		t.Errorf("body = %v", got)
	}
	if strings.Join(texts, "|") != "Check|ing." || strings.Join(thoughts, "|") != "think|\n\n|more" {
		t.Errorf("texts %q, thoughts %q", texts, thoughts)
	}
	if reply.Text != "Checking." || reply.Stop != StopTool || len(reply.Calls) != 1 || reply.Calls[0] != (ToolCall{ID: "c1", Command: "ls"}) {
		t.Fatalf("reply = %+v", reply)
	}
	if reply.Usage != (Usage{In: 40, Out: 7, CacheRead: 60}) {
		t.Errorf("usage = %+v", reply.Usage)
	}
	if n := strings.Count(string(reply.Message), `"type":"`); !strings.Contains(string(reply.Message), `"encrypted_content":"ENC"`) || n < 3 {
		t.Errorf("message = %s", reply.Message)
	}
}

// Streamed or not, the status and a refusal map to the same stops.
func TestResponsesStops(t *testing.T) {
	msg := func(part string) string {
		return `"output":[{"type":"message","role":"assistant","content":[` + part + `]}]`
	}
	for _, tc := range []struct {
		name     string
		response string
		stop     string
		detail   string
	}{
		{"end", `{"status":"completed",` + msg(`{"type":"output_text","text":"hi"}`) + `}`, StopEnd, ""},
		{"length", `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` + msg(`{"type":"output_text","text":"hi"}`) + `}`, StopMaxTokens, ""},
		{"filter", `{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[]}`, StopRefusal, ""},
		{"refusal", `{"status":"completed",` + msg(`{"type":"refusal","refusal":"I cannot."}`) + `}`, StopRefusal, "I cannot."},
	} {
		for _, stream := range []string{"", "off"} {
			t.Run(tc.name+stream, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if stream == "off" {
						w.Header().Set("Content-Type", "application/json")
						_, _ = io.WriteString(w, tc.response)
						return
					}
					kind := "response.completed"
					if strings.Contains(tc.response, `"incomplete"`) {
						kind = "response.incomplete"
					}
					sse(w, `{"type":"`+kind+`","response":`+tc.response+`}`)
				}))
				defer srv.Close()
				t.Setenv("K", "secret")
				c, _ := New(Model{API: "responses", BaseURL: srv.URL, KeyEnv: "K", Model: "m", Stream: stream})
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
}

// A stream that is cut off, one that reports an error and a response that
// failed are each retried; a server that ignores stream and answers whole is
// read all the same.
func TestResponsesStreamRetriesAndWholeAnswers(t *testing.T) {
	Retries, RetryBase = 4, time.Millisecond
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		switch n {
		case 1:
			sse(w, `{"type":"response.output_text.delta","delta":"par"}`)
		case 2:
			sse(w, `{"type":"error","code":"server_error","message":"overloaded"}`)
		case 3:
			sse(w, `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"try again"}}}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"whole"}]}],"usage":{"input_tokens":5,"output_tokens":1}}`)
		}
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	c, _ := New(Model{API: "responses", BaseURL: srv.URL, KeyEnv: "K", Model: "m"})
	var text string
	reply, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false,
		Events{Text: func(d string) { text += d }})
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 || reply.Text != "whole" || reply.Stop != StopEnd || reply.Usage.In != 5 || !strings.HasSuffix(text, "whole") {
		t.Errorf("n %d, reply %+v, text %q", n, reply, text)
	}
}

func TestResponsesRequestFields(t *testing.T) {
	var got map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(raw, &got)
		sse(w, `{"type":"response.completed","response":{"status":"completed","output":[]}}`)
	}))
	defer srv.Close()
	t.Setenv("K", "secret")
	// Thinking off sends no reasoning field at all, for a model or a relay
	// that refuses them.
	c, _ := New(Model{API: "responses", BaseURL: srv.URL, KeyEnv: "K", Model: "m", Effort: "high", Thinking: "off", ThinkingDisplay: "on"})
	if _, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{}); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"reasoning", "include", "tools", "instructions", "max_output_tokens"} {
		if v, ok := got[field]; ok {
			t.Errorf("%s = %s, want it left out", field, v)
		}
	}
	// With nothing configured there is no reasoning field, but the reasoning
	// is still asked for in the form that can be sent back.
	c, _ = New(Model{API: "responses", BaseURL: srv.URL, KeyEnv: "K", Model: "m"})
	if _, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["reasoning"]; ok || string(got["include"]) != `["reasoning.encrypted_content"]` {
		t.Errorf("body = %v", got)
	}
}

func TestResponsesEndpoint(t *testing.T) {
	for base, want := range map[string]string{
		"":                               "https://api.openai.com/v1/responses",
		"https://api.openai.com/v1":      "https://api.openai.com/v1/responses",
		"http://relay/openai/":           "http://relay/openai/responses",
		"http://relay/openai/responses":  "http://relay/openai/responses",
		"http://relay/openai/responses/": "http://relay/openai/responses",
	} {
		if got := responsesEndpoint(base); got != want {
			t.Errorf("responsesEndpoint(%q) = %q, want %q", base, got, want)
		}
	}
}

// What is sent differs from what is kept in three ways: a reply's items are
// laid out flat, a result becomes a function_call_output, and reasoning the
// API could not read back is left out, with the ids that point at it.
func TestResponsesInput(t *testing.T) {
	in := responsesInput(raw(
		`{"role":"user","content":"hi"}`,
		`{"role":"assistant","output":[{"type":"reasoning","id":"rs_1","summary":[]},{"type":"function_call","id":"fc_1","call_id":"c1","name":"bash","arguments":"{}"}]}`,
		`{"role":"tool","tool_call_id":"c1","content":"out"}`,
		`{"role":"assistant","output":[{"type":"reasoning","id":"rs_2","encrypted_content":"E"},{"type":"message","id":"msg_2","role":"assistant","content":[]}]}`,
		`{"role":"assistant","content":"rewritten by the model"}`,
	))
	var got []string
	for _, it := range in {
		got = append(got, string(it))
	}
	want := []string{
		`{"role":"user","content":"hi"}`,
		`{"arguments":"{}","call_id":"c1","name":"bash","type":"function_call"}`,
		`{"call_id":"c1","output":"out","type":"function_call_output"}`,
		`{"type":"reasoning","id":"rs_2","encrypted_content":"E"}`,
		`{"type":"message","id":"msg_2","role":"assistant","content":[]}`,
		`{"role":"assistant","content":"rewritten by the model"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestResponsesStripThinking(t *testing.T) {
	c := &responsesClient{}
	msgs := raw(
		`{"role":"assistant","output":[{"type":"reasoning","id":"rs_1","encrypted_content":"E"},{"type":"function_call","id":"fc_1","call_id":"c1","name":"bash","arguments":"{}"}]}`,
		`{"role":"tool","tool_call_id":"c1","content":"out"}`,
		`{"role":"assistant","output":[{"type":"reasoning","id":"rs_2","encrypted_content":"E"},{"type":"function_call","id":"fc_2","call_id":"c2","name":"bash","arguments":"{}"}]}`,
		`{"role":"assistant","output":[{"type":"reasoning","id":"rs_3","encrypted_content":"E"}]}`,
	)
	out := c.StripThinking(msgs, 2)
	if string(out[0]) != string(msgs[0]) || string(out[1]) != string(msgs[1]) {
		t.Errorf("messages before the start changed: %s", out[:2])
	}
	if string(out[2]) != `{"output":[{"arguments":"{}","call_id":"c2","name":"bash","type":"function_call"}],"role":"assistant"}` {
		t.Errorf("stripped reply = %s", out[2])
	}
	if string(out[3]) != `{"output":[{"content":"(reasoning removed)","role":"assistant"}],"role":"assistant"}` {
		t.Errorf("a reply of reasoning alone = %s", out[3])
	}
	if strings.Contains(string(msgs[2]), "removed") || !strings.Contains(string(msgs[2]), "rs_2") {
		t.Errorf("the input was changed: %s", msgs[2])
	}
}

func TestResponsesHistory(t *testing.T) {
	c := &responsesClient{}
	got := show(c.History(raw(
		`{"role":"user","content":"hello"}`,
		`{"role":"user","content":[{"type":"input_image","image_url":"data:image/jpeg;base64,BBB"},{"type":"input_text","text":"see"}]}`,
		`{"role":"assistant","output":[
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"why"}],"encrypted_content":"E"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Looking."}]},
			{"type":"function_call","call_id":"c1","name":"bash","arguments":"{\"command\":\"pwd\"}"}]}`,
		`{"role":"tool","tool_call_id":"c1","content":"/w\n[exit code: 0]"}`,
		`{"role":"assistant","output":[{"role":"assistant","content":"(reasoning removed)"}]}`,
		`{"role":"user","content":"[harness] Before this prompt ends"}`,
		`{"role":"assistant","content":"Done."}`,
	)))
	want := `user "hello"
user "see" +image/jpeg:BBB
thought "why"
text "Looking."
call c1 "pwd" 0 ""
result c1 false "/w\n[exit code: 0]"
text "(reasoning removed)"
note "[harness] Before this prompt ends"
text "Done."`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// Search on a responses tier sends OpenRouter's web_search server tool and
// reads the searches the usage reports, whether the reply is whole or
// streamed.
func TestResponsesSearch(t *testing.T) {
	const response = `{"status":"completed","output":[
		{"type":"openrouter:web_search","id":"ws_1","status":"completed","action":{"type":"search","query":"go"}},
		{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"Go 1.27.5, https://go.dev/dl/"}]}],
		"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":40},
		         "server_tool_use_details":{"web_search_requests":3}}}`
	for _, stream := range []string{"off", ""} {
		var got map[string]json.RawMessage
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &got)
			if stream == "off" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, response)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"type":"response.completed","response":`+strings.ReplaceAll(response, "\n", "")+"}\n\n")
		}))
		defer srv.Close()
		t.Setenv("K", "secret")
		c, err := New(Model{API: "responses", BaseURL: srv.URL, KeyEnv: "K", Model: "m", Stream: stream, Search: OpenRouterSearch})
		if err != nil {
			t.Fatal(err)
		}
		reply, err := c.(Searcher).Search(context.Background(), "SYS", "latest Go?", 3)
		if err != nil {
			t.Fatalf("stream %q: %v", stream, err)
		}
		for field, want := range map[string]string{
			"tools":        `[{"parameters":{"max_uses":3},"type":"openrouter:web_search"}]`,
			"instructions": `"SYS"`, "store": `false`, "max_output_tokens": `8000`,
			"input": `[{"content":"latest Go?","role":"user"}]`,
		} {
			if string(got[field]) != want {
				t.Errorf("stream %q: %s = %s, want %s", stream, field, got[field], want)
			}
		}
		if reply.Text != "Go 1.27.5, https://go.dev/dl/" || reply.Stop != StopEnd || reply.Searches != 3 {
			t.Errorf("stream %q: reply = %+v", stream, reply)
		}
		if reply.Usage != (Usage{In: 60, Out: 20, CacheRead: 40}) {
			t.Errorf("stream %q: usage = %+v", stream, reply.Usage)
		}
	}
}

const missingCall = "No tool call found for function call output with call_id call_abc."

// The API's refusal of the conversation's tool pairing is the same on every
// try: it is sent once, whether it arrives as a stream error, a failed
// response or a 5xx body, and the caller sees a 400.
func TestResponsesMissingCallIsNotRetried(t *testing.T) {
	Retries, RetryBase = 6, time.Millisecond
	for name, reply := range map[string]func(w http.ResponseWriter){
		"stream error": func(w http.ResponseWriter) {
			sse(w, `{"type":"error","code":"invalid_request_error","message":"`+missingCall+`"}`)
		},
		"failed response": func(w http.ResponseWriter) {
			sse(w, `{"type":"response.failed","response":{"status":"failed","error":{"code":"invalid_request_error","message":"`+missingCall+`"}}}`)
		},
		"5xx body": func(w http.ResponseWriter) {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"error":{"message":"`+missingCall+`"}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			n := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { n++; reply(w) }))
			defer srv.Close()
			t.Setenv("K", "secret")
			c, _ := New(Model{API: "responses", BaseURL: srv.URL, KeyEnv: "K", Model: "m"})
			_, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{})
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != 400 || !strings.Contains(apiErr.Body, "No tool call found") {
				t.Fatalf("err = %v", err)
			}
			if n != 1 {
				t.Errorf("sent %d times, want 1", n)
			}
		})
	}
}

// Calls and results are paired on the wire after an edit broke them, and
// nothing is dropped.
func TestResponsesInputPairsCalls(t *testing.T) {
	msgs := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"hi"}`),
		json.RawMessage(`{"role":"tool","tool_call_id":"gone","content":"kept text"}`),
		json.RawMessage(`{"role":"assistant","output":[{"type":"function_call","call_id":"a","name":"bash","arguments":"{}"},{"type":"function_call","call_id":"b","name":"bash","arguments":"{}"}]}`),
		json.RawMessage(`{"role":"tool","tool_call_id":"a","content":"ok"}`),
	}
	in := responsesInput(msgs)
	var s []string
	for _, it := range in {
		s = append(s, string(it))
	}
	all := strings.Join(s, "\n")
	for _, want := range []string{`"call_id":"a","output":"ok"`, `"call_id":"b","output":"(no result was recorded`, "kept text", "not in the conversation"} {
		if !strings.Contains(all, want) {
			t.Errorf("input lacks %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, `"call_id":"gone"`) {
		t.Errorf("orphan output sent as is:\n%s", all)
	}
	// A whole history is left as it was.
	ok := []json.RawMessage{msgs[0], msgs[2], msgs[3], json.RawMessage(`{"role":"tool","tool_call_id":"b","content":"x"}`)}
	if got := responsesInput(ok); len(got) != 5 {
		t.Errorf("len = %d", len(got))
	}
}

// A placeholder for an unanswered call sits right after its call, so the
// user's newest prompt stays the last item.
func TestPairCallsPlaceholderFollowsCall(t *testing.T) {
	in := responsesInput([]json.RawMessage{
		json.RawMessage(`{"role":"user","content":"hi"}`),
		json.RawMessage(`{"role":"assistant","output":[{"type":"function_call","call_id":"a","name":"bash","arguments":"{}"}]}`),
		json.RawMessage(`{"role":"user","content":"continue"}`),
	})
	if len(in) != 4 {
		t.Fatalf("got %d items: %s", len(in), in)
	}
	if !strings.Contains(string(in[2]), `"call_id":"a"`) || !strings.Contains(string(in[2]), "function_call_output") {
		t.Errorf("item 2 = %s, want the placeholder", in[2])
	}
	if !strings.Contains(string(in[3]), "continue") {
		t.Errorf("last item = %s, want the user prompt", in[3])
	}
}

func inputKinds(in []json.RawMessage) string {
	var k []string
	for _, it := range in {
		var p struct {
			Type   string `json:"type"`
			Role   string `json:"role"`
			CallID string `json:"call_id"`
		}
		_ = json.Unmarshal(it, &p)
		name := p.Type
		if name == "" {
			name = p.Role
		}
		if p.CallID != "" {
			name += ":" + p.CallID
		}
		k = append(k, name)
	}
	return strings.Join(k, " ")
}

// One reply can hold a call followed by a message or more calls around a
// reasoning item; its results come in the next entries, so nothing is added
// inside the reply, and an unanswered call is answered before the next prompt.
func TestPairCallsKeepsRepliesWhole(t *testing.T) {
	call := func(id string) string {
		return `{"type":"function_call","call_id":"` + id + `","name":"bash","arguments":"{}"}`
	}
	shapes := map[string]string{
		"call, message":         `[` + call("a") + `,{"type":"message","role":"assistant","content":[]}]`,
		"call, reasoning, call": `[` + call("a") + `,{"type":"reasoning","id":"r","summary":[]},` + call("b") + `]`,
	}
	wantIDs := map[string][]string{"call, message": {"a"}, "call, reasoning, call": {"a", "b"}}
	for name, reply := range shapes {
		ids := wantIDs[name]
		t.Run(name+"/answered", func(t *testing.T) {
			msgs := []json.RawMessage{json.RawMessage(`{"role":"user","content":"go"}`), json.RawMessage(`{"role":"assistant","output":` + reply + `}`)}
			for _, id := range ids {
				msgs = append(msgs, json.RawMessage(`{"role":"tool","tool_call_id":"`+id+`","content":"ok"}`))
			}
			msgs = append(msgs, json.RawMessage(`{"role":"user","content":"next"}`))
			got := inputKinds(responsesInput(msgs))
			if strings.Contains(got, "no result") || strings.Contains(got, "harness") {
				t.Errorf("repair of a valid history: %s", got)
			}
			want := "user function_call:a"
			switch name {
			case "call, message":
				want += " message"
			default:
				want += " function_call:b" // the reasoning item is not sent
			}
			for _, id := range ids {
				want += " function_call_output:" + id
			}
			if got != want+" user" {
				t.Errorf("got  %s\nwant %s user", got, want)
			}
		})
		t.Run(name+"/unanswered", func(t *testing.T) {
			msgs := []json.RawMessage{json.RawMessage(`{"role":"user","content":"go"}`), json.RawMessage(`{"role":"assistant","output":` + reply + `}`), json.RawMessage(`{"role":"user","content":"next"}`)}
			in := responsesInput(msgs)
			var placeholders int
			for _, it := range in {
				if strings.Contains(string(it), "no result was recorded") {
					placeholders++
				}
			}
			if placeholders != len(ids) {
				t.Errorf("%d placeholders, want %d: %s", placeholders, len(ids), inputKinds(in))
			}
			if last := string(in[len(in)-1]); !strings.Contains(last, `"next"`) {
				t.Errorf("last item = %s", last)
			}
			if strings.Contains(inputKinds(in), "harness") {
				t.Errorf("note without an orphan: %s", inputKinds(in))
			}
		})
	}
}

func TestInvalidHistoryIgnoresBackticks(t *testing.T) {
	for _, msg := range []string{
		"`tool_use` ids were found without `tool_result` blocks immediately after",
		"No tool call found for function call output with call_id x",
	} {
		if !invalidHistory(msg) {
			t.Errorf("not matched: %q", msg)
		}
	}
	if invalidHistory("server overloaded") {
		t.Error("matched an unrelated message")
	}
}

// The refusal's text tells the person what to do next.
func TestPairingRefusalNamesRecovery(t *testing.T) {
	e := NewAPIError(400, `{"error":{"message":"No tool call found for function call output with call_id x"}}`, "")
	if !strings.Contains(e.Error(), InvalidHistoryHint) {
		t.Errorf("error = %s", e)
	}
	other := NewAPIError(400, `{"error":{"message":"bad"}}`, "")
	if strings.Contains(other.Error(), InvalidHistoryHint) {
		t.Errorf("hint on an unrelated 400: %s", other)
	}
}

// The hint is for a person: it names no protocol call, and every slash
// command in it is one the terminal app and the web page both have.
func TestInvalidHistoryHintIsForAPerson(t *testing.T) {
	for _, call := range []string{"_studio-agent/", "session/", "_meta"} {
		if strings.Contains(InvalidHistoryHint, call) {
			t.Errorf("the hint names a protocol call (%s): %s", call, InvalidHistoryHint)
		}
	}
	tui, err := os.ReadFile("../../tui/src/commands.ts")
	if err != nil {
		t.Fatal(err)
	}
	order := regexp.MustCompile(`const order = \[([^\]]*)\]`).FindSubmatch(tui)
	if order == nil {
		t.Fatal("no command list in tui/src/commands.ts")
	}
	inTUI := map[string]bool{}
	for _, m := range regexp.MustCompile(`"([a-z]+)"`).FindAllSubmatch(order[1], -1) {
		inTUI[string(m[1])] = true
	}
	web, err := os.ReadFile("../../cmd/studio-agent-web/web/core/client.js")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`(?s)export const commands = \[(.*?)\n\];`).FindSubmatch(web)
	if list == nil {
		t.Fatal("no command list in the web client")
	}
	inWeb := map[string]bool{}
	for _, m := range regexp.MustCompile(`name: '([a-z]+)'`).FindAllSubmatch(list[1], -1) {
		inWeb[string(m[1])] = true
	}
	cmds := regexp.MustCompile(`(?:^|\s)/([a-z]+)`).FindAllStringSubmatch(InvalidHistoryHint, -1)
	if len(cmds) == 0 {
		t.Fatal("the hint names no command")
	}
	for _, m := range cmds {
		if !inTUI[m[1]] || !inWeb[m[1]] {
			t.Errorf("/%s is not a command of both clients (terminal %v, web %v)", m[1], inTUI[m[1]], inWeb[m[1]])
		}
	}
}
