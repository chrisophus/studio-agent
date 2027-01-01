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

type anthropicClient struct{ m Model }

func (c *anthropicClient) Model() Model { return c.m }

func (c *anthropicClient) ImagePart() string {
	return `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"<base64>"}} in a user message's content array`
}

func (c *anthropicClient) UserMessage(text string, images []Image) json.RawMessage {
	content := []any{}
	for _, im := range images {
		content = append(content, map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": im.MediaType, "data": im.Data}})
	}
	content = append(content, map[string]any{"type": "text", "text": text})
	return mustJSON(map[string]any{"role": "user", "content": content})
}

func (c *anthropicClient) ToolResults(calls []ToolCall, outputs []string, note string) []json.RawMessage {
	content := []any{}
	for i, call := range calls {
		out := outputs[i]
		if out == "" {
			out = "(no output)"
		}
		block := map[string]any{"type": "tool_result", "tool_use_id": call.ID, "content": out}
		if call.Bad != "" {
			block["is_error"] = true
		}
		content = append(content, block)
	}
	if note != "" {
		content = append(content, map[string]any{"type": "text", "text": note})
	}
	return []json.RawMessage{mustJSON(map[string]any{"role": "user", "content": content})}
}

func (c *anthropicClient) StripThinking(messages []json.RawMessage, from int) []json.RawMessage {
	out := append([]json.RawMessage(nil), messages...)
	for i := max(from, 0); i < len(out); i++ {
		var msg struct {
			Role    string            `json:"role"`
			Content []json.RawMessage `json:"content"`
		}
		if json.Unmarshal(out[i], &msg) != nil || msg.Role != "assistant" {
			continue // string content or not an assistant message: nothing to strip
		}
		kept := []json.RawMessage{}
		for _, b := range msg.Content {
			var t struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(b, &t)
			if t.Type != "thinking" && t.Type != "redacted_thinking" {
				kept = append(kept, b)
			}
		}
		if len(kept) == len(msg.Content) {
			continue
		}
		if len(kept) == 0 {
			kept = append(kept, mustJSON(map[string]any{"type": "text", "text": "(reasoning removed)"}))
		}
		out[i] = mustJSON(map[string]any{"role": "assistant", "content": kept})
	}
	return out
}

// withCacheMark returns messages with a cache breakpoint on the last block of
// the last message, so each request reads the previous one's prefix from the
// cache. The mark is added to a copy: the stored conversation never carries it.
func withCacheMark(messages []json.RawMessage, mark json.RawMessage) []json.RawMessage {
	return withCacheMarkAt(messages, len(messages)-1, mark)
}

// withCacheMarkAt is withCacheMark for the message at index i.
func withCacheMarkAt(messages []json.RawMessage, idx int, mark json.RawMessage) []json.RawMessage {
	if idx < 0 || idx >= len(messages) {
		return messages
	}
	last := messages[idx]
	var msg map[string]json.RawMessage
	if json.Unmarshal(last, &msg) != nil {
		return messages
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(msg["content"], &blocks) != nil {
		var s string
		if json.Unmarshal(msg["content"], &s) != nil || s == "" {
			return messages
		}
		blocks = []map[string]json.RawMessage{{"type": json.RawMessage(`"text"`), "text": msg["content"]}}
	}
	// Reasoning blocks cannot carry a mark; use the last block that can.
	for i := len(blocks) - 1; i >= 0; i-- {
		t := string(blocks[i]["type"])
		if t == `"thinking"` || t == `"redacted_thinking"` {
			continue
		}
		blocks[i]["cache_control"] = mark
		msg["content"] = mustJSON(blocks)
		out := append([]json.RawMessage(nil), messages...)
		out[idx] = mustJSON(msg)
		return out
	}
	return messages
}

// anthropicEndpoint is the address requests are posted to. A base URL is given
// as the API's own (https://api.anthropic.com) or with /v1; either way
// /v1/messages is what gets called. A base URL that already ends in /messages
// is the endpoint itself and is used as given: an LLM relay that serves the
// endpoint at its own path (http://relay/anthropic/messages) has no /v1.
func anthropicEndpoint(base string) string {
	url := strings.TrimRight(base, "/")
	switch {
	case url == "":
		return "https://api.anthropic.com/v1/messages"
	case strings.HasSuffix(url, "/messages"):
		return url
	case strings.HasSuffix(url, "/v1"):
		return url + "/messages"
	}
	return url + "/v1/messages"
}

func (c *anthropicClient) Send(ctx context.Context, system string, messages []json.RawMessage, withBash bool, ev Events) (*Reply, error) {
	var tools []any
	if withBash {
		tools = []any{map[string]any{"name": BashName, "description": BashDesc, "input_schema": BashSchema}}
	}
	return c.send(ctx, system, messages, tools, ev)
}

// Search asks the model to answer query with Anthropic's web search server
// tool, which the API runs itself, at most maxUses times.
func (c *anthropicClient) Search(ctx context.Context, system, query string, maxUses int) (*Reply, error) {
	tools := []any{map[string]any{"type": WebSearchTool, "name": "web_search", "max_uses": maxUses}}
	return c.send(ctx, system, []json.RawMessage{c.UserMessage(query, nil)}, tools, Events{})
}

func (c *anthropicClient) send(ctx context.Context, system string, messages []json.RawMessage, tools []any, ev Events) (*Reply, error) {
	maxTokens := c.m.OutputLimit()
	if n := outputLimit(ctx, maxTokens); n < maxTokens {
		maxTokens = n
	}
	mark := json.RawMessage(`{"type":"ephemeral"}`)
	if c.m.CacheTTL == "1h" {
		mark = json.RawMessage(`{"type":"ephemeral","ttl":"1h"}`)
	}
	cm, _ := ctx.Value(cacheKey{}).(cacheMode)
	marked := messages
	switch {
	case cm.off:
	case cm.prefix > 0:
		marked = withCacheMarkAt(messages, cm.prefix-1, mark)
	default:
		marked = withCacheMark(messages, mark)
	}
	body := map[string]any{
		"model":      c.m.Model,
		"max_tokens": maxTokens,
		"stream":     true,
		"messages":   marked,
	}
	if system != "" {
		block := map[string]any{"type": "text", "text": system}
		if !cm.off {
			block["cache_control"] = mark
		}
		body["system"] = []any{block}
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if c.m.Thinking != "off" {
		// Current models return no reasoning text unless a summary is asked
		// for: without it a client sees nothing while the model thinks.
		thinking := map[string]any{"type": "adaptive"}
		if c.m.ThinkingDisplay != "off" {
			thinking["display"] = "summarized"
		}
		body["thinking"] = thinking
	}
	if c.m.Effort != "" {
		body["output_config"] = map[string]any{"effort": c.m.Effort}
	}
	m := c.m
	if m.Headers == nil {
		m.Headers = map[string]string{}
	} else {
		h := map[string]string{}
		for k, v := range m.Headers {
			h[k] = v
		}
		m.Headers = h
	}
	if _, ok := m.Headers["anthropic-version"]; !ok {
		m.Headers["anthropic-version"] = "2023-06-01"
	}
	var reply *Reply
	lost, err := post(ctx, m, anthropicEndpoint(c.m.BaseURL), body, ev, func(resp *http.Response, ev Events, attempt *Usage) error {
		r, err := readAnthropicStream(resp.Body, ev)
		if err != nil {
			if r != nil {
				*attempt = r.Usage
			}
			return err
		}
		reply = r
		return nil
	})
	if reply != nil {
		reply.Usage.Add(lost)
	}
	return reply, err
}

// readAnthropicStream rebuilds the assistant message from the event stream,
// keeping every block exactly as the API sent it.
func readAnthropicStream(body io.Reader, ev Events) (*Reply, error) {
	var (
		blocks   []map[string]any
		partial  = map[int]*strings.Builder{}
		reply    = &Reply{}
		stop     string
		finished bool
	)
	usage := func(raw json.RawMessage) {
		var u struct {
			In    *int64 `json:"input_tokens"`
			Out   *int64 `json:"output_tokens"`
			Read  *int64 `json:"cache_read_input_tokens"`
			Write *int64 `json:"cache_creation_input_tokens"`
			Tools *struct {
				Searches int `json:"web_search_requests"`
			} `json:"server_tool_use"`
		}
		if json.Unmarshal(raw, &u) != nil {
			return
		}
		if u.In != nil {
			reply.Usage.In = *u.In
		}
		if u.Out != nil {
			reply.Usage.Out = *u.Out
		}
		if u.Read != nil {
			reply.Usage.CacheRead = *u.Read
		}
		if u.Write != nil {
			reply.Usage.CacheWrite = *u.Write
		}
		if u.Tools != nil {
			reply.Searches = u.Tools.Searches
		}
	}
	rd := bufio.NewReaderSize(body, 1<<16)
	for {
		line, err := rd.ReadString('\n')
		if data, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "data:"); ok {
			var e struct {
				Type    string `json:"type"`
				Index   int    `json:"index"`
				Message struct {
					Usage json.RawMessage `json:"usage"`
				} `json:"message"`
				ContentBlock map[string]any `json:"content_block"`
				Delta        struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					Signature   string `json:"signature"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Usage json.RawMessage `json:"usage"`
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
				StopDetails json.RawMessage `json:"stop_details"`
			}
			if jerr := json.Unmarshal([]byte(strings.TrimSpace(data)), &e); jerr == nil {
				switch e.Type {
				case "message_start":
					usage(e.Message.Usage)
				case "content_block_start":
					for len(blocks) <= e.Index {
						blocks = append(blocks, nil)
					}
					blocks[e.Index] = e.ContentBlock
				case "content_block_delta":
					if e.Index >= len(blocks) || blocks[e.Index] == nil {
						break
					}
					b := blocks[e.Index]
					switch e.Delta.Type {
					case "text_delta":
						s, _ := b["text"].(string)
						b["text"] = s + e.Delta.Text
						if ev.Text != nil {
							ev.Text(e.Delta.Text)
						}
					case "thinking_delta":
						s, _ := b["thinking"].(string)
						b["thinking"] = s + e.Delta.Thinking
						if ev.Thought != nil {
							ev.Thought(e.Delta.Thinking)
						}
					case "signature_delta":
						s, _ := b["signature"].(string)
						b["signature"] = s + e.Delta.Signature
					case "input_json_delta":
						if partial[e.Index] == nil {
							partial[e.Index] = &strings.Builder{}
						}
						partial[e.Index].WriteString(e.Delta.PartialJSON)
					}
				case "content_block_stop":
					if ev.blockDone != nil {
						ev.blockDone()
					}
				case "message_delta":
					if e.Delta.StopReason != "" {
						stop = e.Delta.StopReason
					}
					usage(e.Usage)
					if len(e.StopDetails) > 0 && string(e.StopDetails) != "null" {
						reply.Detail = string(e.StopDetails)
					}
				case "message_stop":
					finished = true
				case "error":
					apiErr := &APIError{Status: 529, Body: e.Error.Type + ": " + e.Error.Message}
					if e.Error.Type == "invalid_request_error" || invalidHistory(e.Error.Message) {
						apiErr.Status = 400
						return reply, apiErr
					}
					return reply, &retryError{err: apiErr}
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return reply, &retryError{err: fmt.Errorf("reading the model's reply: %w", err)}
		}
	}
	if !finished {
		return reply, &retryError{err: fmt.Errorf("the model's reply ended early")}
	}
	content := []any{}
	for i, b := range blocks {
		if b == nil {
			continue
		}
		switch b["type"] {
		case "text":
			s, _ := b["text"].(string)
			reply.Text += s
			if s == "" {
				continue // the API refuses empty text blocks when replayed
			}
		case "server_tool_use":
			// The API ran this call itself; keep its input as sent.
			if p := partial[i]; p != nil && json.Valid([]byte(p.String())) {
				b["input"] = json.RawMessage(p.String())
			}
		case "tool_use":
			raw := "{}"
			if p := partial[i]; p != nil && strings.TrimSpace(p.String()) != "" {
				raw = p.String()
			}
			id, _ := b["id"].(string)
			name, _ := b["name"].(string)
			call := ToolCall{ID: id}
			if !json.Valid([]byte(raw)) {
				call.Bad = "the tool arguments were cut off or not valid JSON; send the call again"
				raw = "{}"
			} else if name != BashName {
				call.Bad = fmt.Sprintf("there is no tool named %q; the only tool is bash", name)
			} else {
				call.Command, call.TimeoutS, call.Bad = parseBashInput([]byte(raw))
			}
			b["input"] = json.RawMessage(raw)
			reply.Calls = append(reply.Calls, call)
		}
		content = append(content, b)
	}
	if len(content) == 0 {
		content = append(content, map[string]any{"type": "text", "text": "(no reply)"})
	}
	reply.Message = mustJSON(map[string]any{"role": "assistant", "content": content})
	switch stop {
	case "tool_use":
		reply.Stop = StopTool
	case "max_tokens":
		reply.Stop = StopMaxTokens
	case "refusal":
		reply.Stop = StopRefusal
		// What came before a refusal is a partial answer, which the API says
		// to discard. It can hold a complete command, so none of it is run,
		// kept in the conversation or handed on.
		reply.Message, reply.Calls, reply.Text = nil, nil, ""
	case "model_context_window_exceeded":
		reply.Stop = StopContext
	default:
		reply.Stop = StopEnd
	}
	if len(reply.Calls) > 0 && reply.Stop == StopEnd {
		reply.Stop = StopTool
	}
	return reply, nil
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
