package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// responsesClient speaks OpenAI's Responses format.
//
// A reply there is a list of output items (reasoning, a message, function
// calls), not one message, while the loop keeps one entry for each reply and
// starts a turn at an entry whose role is assistant. So the conversation is
// kept as entries with a role, and Send turns them into the API's input:
//
//	{"role":"user","content":...}                      sent as it is
//	{"role":"assistant","output":[the reply's items]}  its items are sent
//	{"role":"tool","tool_call_id":...,"content":...}   sent as a function_call_output
//
// The reply's items are kept as the API gave them, reasoning included: with
// store false and reasoning.encrypted_content the API reads its own reasoning
// back on the next request. Chat completions has no such field of its own;
// OpenRouter adds one (see detailsField).
type responsesClient struct{ m Model }

func (c *responsesClient) Model() Model { return c.m }

func (c *responsesClient) ImagePart() string {
	return `{"type":"input_image","image_url":"data:image/png;base64,<base64>"} in a user message's content array`
}

// Layout tells the model how the conversation is kept. It knows the Responses
// input items; the entries around them are this client's, and an edit that
// leaves an item outside one is refused when the file is read back.
func (c *responsesClient) Layout(path string) string {
	return path + ` is not the Responses API's input list. It is a JSON array of entries, each an object with a role: ` +
		`{"role":"user","content":...} for a user message; ` +
		`{"role":"assistant","output":[...]} for one reply of yours, where output holds that reply's items as the API returned them (reasoning, message, function_call); ` +
		`{"role":"tool","tool_call_id":"<the function_call's call_id>","content":"<text>"} for a command's result. ` +
		`The framework turns these into input items when it sends them. When you edit the file, keep every top-level entry in one of these three shapes: ` +
		`an edit that puts a bare item (function_call_output, function_call, reasoning) at the top level is refused. Keep each function_call together with its result.`
}

func (c *responsesClient) UserMessage(text string, images []Image) json.RawMessage {
	if len(images) == 0 {
		return mustJSON(map[string]any{"role": "user", "content": text})
	}
	content := []any{}
	for _, im := range images {
		content = append(content, map[string]any{"type": "input_image",
			"image_url": "data:" + im.MediaType + ";base64," + im.Data})
	}
	content = append(content, map[string]any{"type": "input_text", "text": text})
	return mustJSON(map[string]any{"role": "user", "content": content})
}

func (c *responsesClient) ToolResults(calls []ToolCall, outputs []string, note string) []json.RawMessage {
	return toolMessages(calls, outputs, note)
}

// itemType is the type of one output item.
func itemType(item json.RawMessage) string {
	var t struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(item, &t)
	return t.Type
}

// withoutReasoning drops reasoning items from a reply's items: all of them,
// or with onlyUnreadable just those without encrypted_content, which the API
// cannot read back when it stores nothing. When any went, the ids of the
// items left go too: an id ties an item to the reasoning that came with it,
// and the API refuses one without the other.
func withoutReasoning(items []json.RawMessage, onlyUnreadable bool) (kept []json.RawMessage, removed bool) {
	kept = make([]json.RawMessage, 0, len(items))
	for _, it := range items {
		if itemType(it) == "reasoning" {
			var r struct {
				Encrypted string `json:"encrypted_content"`
			}
			_ = json.Unmarshal(it, &r)
			if !onlyUnreadable || r.Encrypted == "" {
				removed = true
				continue
			}
		}
		kept = append(kept, it)
	}
	if !removed {
		return items, false
	}
	for i, it := range kept {
		var fields map[string]json.RawMessage
		if json.Unmarshal(it, &fields) != nil {
			continue
		}
		if _, ok := fields["id"]; ok {
			delete(fields, "id")
			kept[i] = mustJSON(fields)
		}
	}
	return kept, true
}

// StripThinking removes the reasoning items of the replies in messages[from:].
func (c *responsesClient) StripThinking(messages []json.RawMessage, from int) []json.RawMessage {
	out := append([]json.RawMessage(nil), messages...)
	for i := max(from, 0); i < len(out); i++ {
		var msg struct {
			Role   string            `json:"role"`
			Output []json.RawMessage `json:"output"`
		}
		if json.Unmarshal(out[i], &msg) != nil || msg.Role != "assistant" {
			continue
		}
		kept, removed := withoutReasoning(msg.Output, false)
		if !removed {
			continue
		}
		if len(kept) == 0 {
			kept = append(kept, mustJSON(map[string]any{"role": "assistant", "content": "(reasoning removed)"}))
		}
		out[i] = mustJSON(map[string]any{"role": "assistant", "output": kept})
	}
	return out
}

// responsesInput is the conversation as the API's input items.
func responsesInput(messages []json.RawMessage) []json.RawMessage {
	entries := make([][]json.RawMessage, 0, len(messages))
	for _, raw := range messages {
		var m struct {
			Role       string            `json:"role"`
			Output     []json.RawMessage `json:"output"`
			ToolCallID string            `json:"tool_call_id"`
			Content    json.RawMessage   `json:"content"`
		}
		switch err := json.Unmarshal(raw, &m); {
		case err != nil:
			entries = append(entries, []json.RawMessage{raw})
		case m.Role == "assistant" && m.Output != nil:
			items, _ := withoutReasoning(m.Output, true)
			entries = append(entries, items)
		case m.Role == "tool":
			entries = append(entries, []json.RawMessage{mustJSON(map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": textOf(m.Content)})})
		default:
			entries = append(entries, []json.RawMessage{raw})
		}
	}
	return pairCalls(entries)
}

// pairCalls flattens the transcript entries into input items and makes every
// function_call_output belong to an earlier function_call with its call_id,
// and every function_call have an output, as the API requires. A history edit
// (or a transcript another program wrote) can break that. Nothing is dropped:
// an output whose call is missing becomes a user message that says so and keeps
// its text, and a call with no output gets one that says none was recorded.
// Both are added only at the boundary between entries, before the first entry
// that is not a tool result (or at the end), never inside one reply, whose
// calls are answered by the entries that follow it. So the newest user prompt
// stays last.
func pairCalls(entries [][]json.RawMessage) []json.RawMessage {
	type probe struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Output string `json:"output"`
	}
	open := map[string]bool{} // calls seen whose output has not come
	var order []string
	var notes []json.RawMessage
	var out []json.RawMessage
	flush := func() {
		for _, id := range order {
			if open[id] {
				out = append(out, mustJSON(map[string]any{"type": "function_call_output", "call_id": id, "output": "(no result was recorded for this call)"}))
				delete(open, id)
			}
		}
		order = nil
		out = append(out, notes...)
		notes = nil
	}
	for _, items := range entries {
		probes := make([]probe, len(items))
		onlyResults := true
		for i, raw := range items {
			_ = json.Unmarshal(raw, &probes[i])
			if probes[i].Type != "function_call_output" {
				onlyResults = false
			}
		}
		if !onlyResults {
			flush()
		}
		for i, raw := range items {
			p := probes[i]
			switch {
			case p.Type == "function_call":
				open[p.CallID] = true
				order = append(order, p.CallID)
				out = append(out, raw)
			case p.Type == "function_call_output" && open[p.CallID]:
				delete(open, p.CallID)
				out = append(out, raw)
			case p.Type == "function_call_output":
				notes = append(notes, mustJSON(map[string]any{"role": "user", "content": "[harness] A tool result whose call is not in the conversation (call " + p.CallID + "):\n" + p.Output}))
			default:
				out = append(out, raw)
			}
		}
	}
	flush()
	return out
}

// responsesEndpoint is the address requests are posted to: OpenAI's own when
// the tier names none, a base URL that already ends in /responses as given,
// and any other with /responses added.
func responsesEndpoint(base string) string {
	url := strings.TrimRight(base, "/")
	switch {
	case url == "":
		return "https://api.openai.com/v1/responses"
	case strings.HasSuffix(url, "/responses"):
		return url
	}
	return url + "/responses"
}

func (c *responsesClient) Send(ctx context.Context, system string, messages []json.RawMessage, withBash bool, ev Events) (*Reply, error) {
	// store false: the agent keeps the conversation, and its model may edit
	// it, so nothing is left with the provider to disagree with it.
	body := map[string]any{"model": c.m.Model, "input": responsesInput(messages), "store": false}
	if system != "" {
		body["instructions"] = system
	}
	if withBash {
		body["tools"] = []any{map[string]any{"type": "function", "name": BashName,
			"description": BashDesc, "parameters": BashSchema, "strict": false}}
	}
	if c.m.Thinking != "off" {
		reasoning := map[string]any{}
		if c.m.Effort != "" {
			reasoning["effort"] = c.m.Effort
		}
		if c.m.ThinkingDisplay == "on" {
			reasoning["summary"] = "auto"
		}
		if len(reasoning) > 0 {
			body["reasoning"] = reasoning
		}
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	if n := outputLimit(ctx, c.m.MaxTokens); n > 0 {
		body["max_output_tokens"] = n
	}
	return c.respond(ctx, body, ev)
}

// Search asks the model to answer query through OpenRouter's web_search
// server tool, as openaiClient's Search does.
func (c *responsesClient) Search(ctx context.Context, system, query string, maxUses int) (*Reply, error) {
	body := map[string]any{"model": c.m.Model, "input": []json.RawMessage{c.UserMessage(query, nil)}, "store": false,
		"tools": []any{openRouterSearchTool(maxUses)}}
	if system != "" {
		body["instructions"] = system
	}
	n := outputLimit(ctx, c.m.MaxTokens)
	if n <= 0 {
		n = searchMaxTokens
	}
	body["max_output_tokens"] = n
	return c.respond(ctx, body, Events{})
}

// respond posts a Responses request and reads the reply, streamed or whole,
// as the tier's "stream" setting asks.
func (c *responsesClient) respond(ctx context.Context, body map[string]any, ev Events) (*Reply, error) {
	stream := c.m.Stream != "off"
	if stream {
		body["stream"] = true
	}
	var reply *Reply
	lost, err := post(ctx, c.m, responsesEndpoint(c.m.BaseURL), body, ev, func(resp *http.Response, gev Events, attempt *Usage) error {
		var r *responsesBody
		var err error
		// A server that ignores stream answers with the whole reply.
		whole := strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json")
		if stream && !whole {
			r, err = readResponsesStream(resp.Body, gev)
		} else {
			r, err = readResponsesReply(resp.Body)
		}
		if err != nil {
			if r != nil {
				*attempt = r.Usage.usage()
			}
			return err
		}
		reply = r.reply()
		if (!stream || whole) && ev.Text != nil && reply.Text != "" {
			ev.Text(reply.Text)
		}
		return nil
	})
	if reply != nil {
		reply.Usage.Add(lost)
	}
	return reply, err
}

// responsesUsage is the Responses format's token counts. ServerTools is
// OpenRouter's report of the server tools it ran for the request.
type responsesUsage struct {
	Input   int64 `json:"input_tokens"`
	Output  int64 `json:"output_tokens"`
	Details struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	ServerTools *struct {
		WebSearchRequests int `json:"web_search_requests"`
	} `json:"server_tool_use_details"`
}

func (u responsesUsage) usage() Usage {
	return Usage{In: u.Input - u.Details.Cached, Out: u.Output, CacheRead: u.Details.Cached}
}

// responsesBody is a response object, whether it came whole or at the end of
// a stream.
type responsesBody struct {
	Status     string            `json:"status"`
	Output     []json.RawMessage `json:"output"`
	Usage      responsesUsage    `json:"usage"`
	Incomplete *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// failure is the error of a response that failed, or nil.
func (r *responsesBody) failure() error {
	if r.Status != "failed" && r.Error == nil {
		return nil
	}
	msg := "no reason given"
	if r.Error != nil {
		msg = strings.TrimSpace(r.Error.Code + " " + r.Error.Message)
	}
	return failedReply(fmt.Errorf("the model's reply failed: %s", msg), msg)
}

// responsesItem is the part of an output item the loop and History read.
type responsesItem struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	// Content is a message's parts, or a reasoning item's own text.
	Content []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	Summary []struct {
		Text string `json:"text"`
	} `json:"summary"`
}

func (it responsesItem) call() ToolCall {
	call := ToolCall{ID: it.CallID}
	if it.Name != BashName {
		call.Bad = fmt.Sprintf("there is no tool named %q; the only tool is bash", it.Name)
	} else {
		call.Command, call.TimeoutS, call.Bad = parseBashInput([]byte(it.Arguments))
	}
	return call
}

// reply is r as the loop sees it.
func (r *responsesBody) reply() *Reply {
	reply := &Reply{Usage: r.Usage.usage()}
	if r.Usage.ServerTools != nil {
		reply.Searches = r.Usage.ServerTools.WebSearchRequests
	}
	var text, refusal strings.Builder
	for _, raw := range r.Output {
		var it responsesItem
		if json.Unmarshal(raw, &it) != nil {
			continue
		}
		switch it.Type {
		case "message":
			for _, p := range it.Content {
				text.WriteString(p.Text)
				refusal.WriteString(p.Refusal)
			}
		case "function_call":
			reply.Calls = append(reply.Calls, it.call())
		}
	}
	reply.Text = text.String()
	items := r.Output
	if items == nil {
		items = []json.RawMessage{}
	}
	reply.Message = mustJSON(map[string]any{"role": "assistant", "output": items})
	reason := ""
	if r.Incomplete != nil {
		reason = r.Incomplete.Reason
	}
	switch {
	case len(reply.Calls) > 0:
		reply.Stop = StopTool
	case reason == "max_output_tokens":
		reply.Stop = StopMaxTokens
	case reason == "content_filter" || refusal.Len() > 0:
		reply.Stop = StopRefusal
		reply.Detail = refusal.String()
	default:
		reply.Stop = StopEnd
	}
	return reply
}

// readResponsesReply reads a reply that came whole.
func readResponsesReply(body io.Reader) (*responsesBody, error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, &retryError{err: fmt.Errorf("reading the model's reply: %w", err)}
	}
	r := &responsesBody{}
	if err := json.Unmarshal(raw, r); err != nil {
		return nil, fmt.Errorf("the model's reply was not JSON: %w", err)
	}
	if err := r.failure(); err != nil {
		return r, err
	}
	if r.Status == "" && r.Output == nil {
		return nil, fmt.Errorf("the model's reply was not a response: %.500s", raw)
	}
	return r, nil
}

// readResponsesStream reads a streamed reply. Text and reasoning summaries
// are reported as their deltas arrive; each item is taken whole from its
// response.output_item.done event, and the usage and the status from the
// event that ends the stream (response.completed or response.incomplete).
func readResponsesStream(body io.Reader, ev Events) (*responsesBody, error) {
	var items []json.RawMessage
	thought := false
	rd := bufio.NewReaderSize(body, 1<<16)
	for {
		line, err := rd.ReadString('\n')
		if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				break
			}
			var e struct {
				Type        string          `json:"type"`
				Delta       json.RawMessage `json:"delta"`
				OutputIndex int             `json:"output_index"`
				Item        json.RawMessage `json:"item"`
				Response    *responsesBody  `json:"response"`
				Code        string          `json:"code"`
				Message     string          `json:"message"`
				Error       *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if jerr := json.Unmarshal([]byte(data), &e); jerr != nil {
				return nil, fmt.Errorf("an event of the model's reply was not JSON: %w: %.500s", jerr, data)
			}
			var delta string
			_ = json.Unmarshal(e.Delta, &delta)
			switch e.Type {
			case "response.output_text.delta":
				if delta != "" && ev.Text != nil {
					ev.Text(delta)
				}
			case "response.reasoning_summary_part.added":
				// A summary comes in parts; a blank line keeps them apart.
				if thought && ev.Thought != nil {
					ev.Thought("\n\n")
				}
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				if delta != "" && ev.Thought != nil {
					ev.Thought(delta)
					thought = true
				}
			case "response.output_item.done":
				if e.OutputIndex < 0 || e.OutputIndex > 10000 {
					return nil, fmt.Errorf("the model's reply had an item with index %d", e.OutputIndex)
				}
				for len(items) <= e.OutputIndex {
					items = append(items, nil)
				}
				items[e.OutputIndex] = e.Item
				if ev.blockDone != nil {
					ev.blockDone()
				}
			case "response.completed", "response.incomplete", "response.failed":
				r := e.Response
				if r == nil {
					r = &responsesBody{}
				}
				if e.Type == "response.failed" && r.Status == "" {
					r.Status = "failed"
				}
				if err := r.failure(); err != nil {
					return r, err
				}
				// The last event repeats the items; a server that leaves
				// them out there has still sent each one.
				if len(r.Output) == 0 {
					for _, it := range items {
						if it != nil {
							r.Output = append(r.Output, it)
						}
					}
				}
				return r, nil
			case "error":
				msg := strings.TrimSpace(e.Code + " " + e.Message)
				if e.Error != nil && e.Error.Message != "" {
					msg = e.Error.Message
				}
				return nil, failedReply(fmt.Errorf("the model's reply stopped with an error: %s", msg), msg)
			default:
				// A relay may send an error with no type.
				if e.Type == "" && e.Error != nil {
					return nil, failedReply(fmt.Errorf("the model's reply stopped with an error: %s", e.Error.Message), e.Error.Message)
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, &retryError{err: fmt.Errorf("reading the model's reply: %w", err)}
		}
	}
	return nil, &retryError{err: fmt.Errorf("the model's reply ended early")}
}

// History is messages, stored as the Responses client keeps them, as Parts.
func (c *responsesClient) History(messages []json.RawMessage) []Part {
	var parts []Part
	for _, raw := range messages {
		var m struct {
			Role       string            `json:"role"`
			Content    json.RawMessage   `json:"content"`
			Output     []json.RawMessage `json:"output"`
			ToolCallID string            `json:"tool_call_id"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		switch m.Role {
		case "user":
			var text string
			if json.Unmarshal(m.Content, &text) == nil {
				parts = append(parts, userParts(text, nil)...)
				continue
			}
			var blocks []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				ImageURL string `json:"image_url"`
			}
			_ = json.Unmarshal(m.Content, &blocks)
			var images []Image
			var texts []string
			for _, b := range blocks {
				switch b.Type {
				case "input_text":
					texts = append(texts, b.Text)
				case "input_image":
					if im, ok := dataURL(b.ImageURL); ok {
						images = append(images, im)
					}
				}
			}
			parts = append(parts, userParts(strings.Join(texts, "\n"), images)...)
		case "assistant":
			// A reply the model rewrote as plain text has content, not items.
			if text := partsText(m.Content); text != "" {
				parts = append(parts, Part{Kind: PartText, Text: text})
			}
			for _, rawItem := range m.Output {
				var it responsesItem
				if json.Unmarshal(rawItem, &it) != nil {
					// The placeholder StripThinking leaves has string content.
					var plain struct {
						Content string `json:"content"`
					}
					if json.Unmarshal(rawItem, &plain) == nil && plain.Content != "" {
						parts = append(parts, Part{Kind: PartText, Text: plain.Content})
					}
					continue
				}
				switch it.Type {
				case "reasoning":
					var texts []string
					for _, s := range it.Summary {
						texts = append(texts, s.Text)
					}
					for _, p := range it.Content {
						texts = append(texts, p.Text)
					}
					if text := strings.Join(texts, "\n\n"); text != "" {
						parts = append(parts, Part{Kind: PartThought, Text: text})
					}
				case "function_call":
					parts = append(parts, Part{Kind: PartCall, Call: it.call()})
				default: // a message, with or without its type
					var texts []string
					for _, p := range it.Content {
						texts = append(texts, p.Text+p.Refusal)
					}
					if text := strings.Join(texts, ""); text != "" {
						parts = append(parts, Part{Kind: PartText, Text: text})
					}
				}
			}
		case "tool":
			parts = append(parts, Part{Kind: PartResult, ID: m.ToolCallID, Text: textOf(m.Content)})
		}
	}
	return parts
}

// partsText is a message's content, a string or parts with text, as text.
func partsText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks)
	var texts []string
	for _, b := range blocks {
		if b.Text != "" {
			texts = append(texts, b.Text)
		}
	}
	return strings.Join(texts, "\n")
}
