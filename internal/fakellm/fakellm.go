// Package fakellm is a scripted stand-in for Anthropic's Messages API, for
// tests that run the agent without a model.
package fakellm

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Step is one scripted model reply: bash commands to call, or final text.
type Step struct {
	Thinking string
	Text     string
	Commands []string
	// Status, when set, is returned instead of a reply.
	Status int
	Body   string
	// Header is set on the answer when Status is.
	Header map[string]string
	// Usage, when set, is the token counts the reply reports instead of
	// the fixed defaults (10 uncached, 100 read, 5 written, 20 out).
	Usage *Usage
	// Stop, when set, is the stop reason in place of end_turn or tool_use.
	Stop string
	// Delay holds the reply back this long, or until the request is
	// cancelled, when it fails.
	Delay time.Duration
}

// Usage is the tokens a scripted reply reports.
type Usage struct {
	In, CacheRead, CacheWrite, Out int
	// Searches is the web searches the reply reports having run.
	Searches int
}

// Model is an Anthropic Messages API that replies from a script and
// records every request it was sent.
type Model struct {
	mu sync.Mutex
	// script is consumed one step per request.
	script []Step
	// route, when set, answers the requests the script has not.
	route func(Request) Step
	// then answers every request once the script has run out; nil means
	// an error.
	then *Step
	// strict makes the model refuse a conversation whose tool calls and
	// results do not match, as the API does.
	strict   bool
	requests []map[string]json.RawMessage
	srv      *httptest.Server
}

// New starts a fake model that replies with script, one step per request.
func New(t *testing.T, script ...Step) *Model {
	f := Start(script...)
	t.Cleanup(f.Close)
	return f
}

// Start starts a fake model outside a test, for a program that runs the
// agent without a key (the benchmark's -fake). Close stops it.
func Start(script ...Step) *Model {
	f := &Model{script: script}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// StartAt is Start on a given address, for a program whose clients know the
// port beforehand. The caller closes the model.
func StartAt(addr string, script ...Step) (*Model, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	f := &Model{script: script}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	_ = f.srv.Listener.Close()
	f.srv.Listener = ln
	f.srv.Start()
	return f, nil
}

// Then makes the model answer every request after the script with st,
// instead of failing.
func (f *Model) Then(st Step) *Model {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.then = &st
	return f
}

// Request is what a routed reply is chosen from.
type Request struct {
	// N is the request's number, from 1.
	N int
	// Prompt is the text of the last user message that holds no command
	// results: what the person last said.
	Prompt string
	// Results is how many command results have come back since Prompt, so a
	// route can answer the first request of a prompt with commands and the
	// next with text.
	Results int
}

// Route makes the model answer by what it is asked: fn gets each request
// the script has not answered, and the Step it returns is the reply. It
// stands in for a model that talks to people, where the script's order
// would not do; a Then after it only answers when fn is not set.
func (f *Model) Route(fn func(Request) Step) *Model {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.route = fn
	return f
}

// RefuseBrokenHistory makes the model answer a request with a 400, as the API
// does, when a tool call has no result right after it or a result has no call
// before it. The refused request takes no step of the script.
func (f *Model) RefuseBrokenHistory() *Model {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.strict = true
	return f
}

// pairsMatch says whether every tool_use of the messages is answered by a
// tool_result in the next message, and every tool_result answers a tool_use
// of the message before it.
func pairsMatch(raw json.RawMessage) bool {
	var msgs []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &msgs) != nil {
		return true
	}
	ids := func(content json.RawMessage, typ, field string) map[string]bool {
		var blocks []map[string]any
		out := map[string]bool{}
		if json.Unmarshal(content, &blocks) != nil {
			return out
		}
		for _, b := range blocks {
			if b["type"] == typ {
				id, _ := b[field].(string)
				out[id] = true
			}
		}
		return out
	}
	var calls map[string]bool
	for _, m := range msgs {
		var results map[string]bool
		if m.Role == "user" {
			results = ids(m.Content, "tool_result", "tool_use_id")
		}
		if len(results) != len(calls) {
			return false
		}
		for id := range results {
			if !calls[id] {
				return false
			}
		}
		calls = nil
		if m.Role == "assistant" {
			calls = ids(m.Content, "tool_use", "id")
		}
	}
	return len(calls) == 0
}

// Close stops the fake model.
func (f *Model) Close() { f.srv.Close() }

func (f *Model) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req map[string]json.RawMessage
	_ = json.Unmarshal(raw, &req)
	f.mu.Lock()
	f.requests = append(f.requests, req)
	n := len(f.requests)
	if f.strict && !pairsMatch(req["messages"]) {
		f.mu.Unlock()
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.2: `+"`tool_use`"+` ids were found without `+"`tool_result`"+` blocks immediately after"}}`)
		return
	}
	var st Step
	switch {
	case len(f.script) > 0:
		st = f.script[0]
		f.script = f.script[1:]
	case f.route != nil:
		st = f.route(requestOf(n, req))
	case f.then != nil:
		st = *f.then
	default:
		f.mu.Unlock()
		http.Error(w, `{"error":"script ran out"}`, 500)
		return
	}
	f.mu.Unlock()
	if st.Delay > 0 {
		select {
		case <-time.After(st.Delay):
		case <-r.Context().Done():
			return
		}
	}
	if st.Status != 0 {
		for k, v := range st.Header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(st.Status)
		_, _ = io.WriteString(w, st.Body)
		return
	}
	w.Header().Set("content-type", "text/event-stream")
	ev := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: x\ndata: %s\n\n", b)
	}
	u := Usage{In: 10, CacheRead: 100, CacheWrite: 5, Out: 20}
	if st.Usage != nil {
		u = *st.Usage
	}
	ev(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]any{
		"input_tokens": u.In, "cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheWrite, "output_tokens": 1}}})
	idx := 0
	if st.Thinking != "" {
		ev(map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{"type": "thinking", "thinking": "", "signature": ""}})
		ev(map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "thinking_delta", "thinking": st.Thinking}})
		ev(map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "signature_delta", "signature": "sig"}})
		ev(map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	if st.Text != "" {
		ev(map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{"type": "text", "text": ""}})
		half := len(st.Text) / 2
		ev(map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "text_delta", "text": st.Text[:half]}})
		ev(map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "text_delta", "text": st.Text[half:]}})
		ev(map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	for i, c := range st.Commands {
		ev(map[string]any{"type": "content_block_start", "index": idx, "content_block": map[string]any{
			"type": "tool_use", "id": fmt.Sprintf("call_%d_%d", n, i), "name": "bash", "input": map[string]any{}}})
		in, _ := json.Marshal(map[string]any{"command": c})
		half := len(in) / 2
		ev(map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(in[:half])}})
		ev(map[string]any{"type": "content_block_delta", "index": idx, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(in[half:])}})
		ev(map[string]any{"type": "content_block_stop", "index": idx})
		idx++
	}
	stop := "end_turn"
	if len(st.Commands) > 0 {
		stop = "tool_use"
	}
	if st.Stop != "" {
		stop = st.Stop
	}
	ev(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": u.Out,
		"server_tool_use": map[string]any{"web_search_requests": u.Searches}}})
	ev(map[string]any{"type": "message_stop"})
}

// requestOf reads the last prompt and the results after it from a request.
func requestOf(n int, req map[string]json.RawMessage) Request {
	r := Request{N: n}
	var msgs []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	_ = json.Unmarshal(req["messages"], &msgs)
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			r.Prompt, r.Results = text, 0
			continue
		}
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(m.Content, &blocks)
		var said []string
		results := 0
		for _, b := range blocks {
			switch b.Type {
			case "text":
				said = append(said, b.Text)
			case "tool_result":
				results++
			}
		}
		// The text a message of results carries beside them is the framework's
		// (the status line), not what the person said.
		if results == 0 && len(said) > 0 {
			r.Prompt, r.Results = strings.Join(said, "\n"), 0
		}
		r.Results += results
	}
	return r
}

// Messages returns the messages of request i, each compacted.
func (f *Model) Messages(i int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var msgs []json.RawMessage
	_ = json.Unmarshal(f.requests[i]["messages"], &msgs)
	out := make([]string, len(msgs))
	for j, m := range msgs {
		out[j] = string(m)
	}
	return out
}

// Tools returns the tools field of request i, as JSON ("" when it had none).
func (f *Model) Tools(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.requests[i]["tools"])
}

// Field returns one top-level field of request i, as JSON ("" when absent).
func (f *Model) Field(i int, name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.requests[i][name])
}

// URL is the fake API's base address.
func (f *Model) URL() string { return f.srv.URL }

// Requests is how many requests have arrived.
func (f *Model) Requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// System returns the system prompt text of request i.
func (f *Model) System(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var blocks []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(f.requests[i]["system"], &blocks)
	if len(blocks) == 0 {
		return ""
	}
	return blocks[0].Text
}
