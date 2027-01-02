package llm

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// openaiClient speaks the chat completions format, which most LLM proxies
// offer for every model they front.
type openaiClient struct{ m Model }

func (c *openaiClient) Model() Model { return c.m }

func (c *openaiClient) ImagePart() string {
	return `{"type":"image_url","image_url":{"url":"data:image/png;base64,<base64>"}} in a user message's content array`
}

func (c *openaiClient) UserMessage(text string, images []Image) json.RawMessage {
	if len(images) == 0 {
		return mustJSON(map[string]any{"role": "user", "content": text})
	}
	content := []any{}
	for _, im := range images {
		content = append(content, map[string]any{"type": "image_url",
			"image_url": map[string]any{"url": "data:" + im.MediaType + ";base64," + im.Data}})
	}
	content = append(content, map[string]any{"type": "text", "text": text})
	return mustJSON(map[string]any{"role": "user", "content": content})
}

func (c *openaiClient) ToolResults(calls []ToolCall, outputs []string, note string) []json.RawMessage {
	return toolMessages(calls, outputs, note)
}

// toolMessages answers each call with a message of role tool, the note on the
// last one. The Responses client keeps results in the same shape.
func toolMessages(calls []ToolCall, outputs []string, note string) []json.RawMessage {
	var out []json.RawMessage
	for i, call := range calls {
		text := outputs[i]
		if text == "" {
			text = "(no output)"
		}
		if i == len(calls)-1 && note != "" {
			text += "\n\n" + note
		}
		out = append(out, mustJSON(map[string]any{"role": "tool", "tool_call_id": call.ID, "content": text}))
	}
	return out
}

// StripThinking removes the reasoning of the replies in messages[from:]. Text
// in the clear could stay, but reasoning that is signed or encrypted is tied
// to the history before it, and both come in the same field.
func (c *openaiClient) StripThinking(messages []json.RawMessage, from int) []json.RawMessage {
	out := slices.Clone(messages)
	for i := max(from, 0); i < len(out); i++ {
		var msg map[string]json.RawMessage
		if json.Unmarshal(out[i], &msg) != nil || msg[detailsField] == nil {
			continue
		}
		delete(msg, detailsField)
		out[i] = mustJSON(msg)
	}
	return out
}

func (c *openaiClient) Send(ctx context.Context, system string, messages []json.RawMessage, withBash bool, ev Events) (*Reply, error) {
	all := make([]json.RawMessage, 0, len(messages)+1)
	if system != "" {
		all = append(all, mustJSON(map[string]any{"role": "system", "content": system}))
	}
	all = append(all, messages...)
	body := map[string]any{"model": c.m.Model, "messages": all}
	if withBash {
		body["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{
			"name": BashName, "description": BashDesc, "parameters": BashSchema}}}
	}
	if c.m.Effort != "" {
		body["reasoning_effort"] = c.m.Effort
	}
	if n := outputLimit(ctx, c.m.MaxTokens); n > 0 {
		body["max_completion_tokens"] = n
	}
	return c.chat(ctx, body, ev)
}

// Search asks the model to answer query through OpenRouter's web_search
// server tool, which OpenRouter runs itself, at most maxUses times. Only a
// tier set to "search": "openrouter" should call it.
func (c *openaiClient) Search(ctx context.Context, system, query string, maxUses int) (*Reply, error) {
	all := []json.RawMessage{}
	if system != "" {
		all = append(all, mustJSON(map[string]any{"role": "system", "content": system}))
	}
	all = append(all, c.UserMessage(query, nil))
	body := map[string]any{"model": c.m.Model, "messages": all, "tools": []any{openRouterSearchTool(maxUses)}}
	n := outputLimit(ctx, c.m.MaxTokens)
	if n <= 0 {
		n = searchMaxTokens
	}
	body["max_completion_tokens"] = n
	return c.chat(ctx, body, Events{})
}

// openRouterSearchTool is OpenRouter's web_search server tool as a request
// names it, in chat completions and in the Responses format alike.
func openRouterSearchTool(maxUses int) map[string]any {
	tool := map[string]any{"type": "openrouter:web_search"}
	if maxUses > 0 {
		tool["parameters"] = map[string]any{"max_uses": maxUses}
	}
	return tool
}

// searchMaxTokens caps a search reply's output when the tier sets no
// max_tokens: the answer is a short list of results.
const searchMaxTokens = 8000

// chat posts a chat completions request and reads the reply, streamed or
// whole, as the tier's "stream" setting asks.
func (c *openaiClient) chat(ctx context.Context, body map[string]any, ev Events) (*Reply, error) {
	url := strings.TrimRight(c.m.BaseURL, "/")
	if url == "" {
		return nil, fmt.Errorf("model %s has no base_url (or base_url_env)", c.m.Model)
	}
	stream := c.m.Stream != "off"
	if stream {
		body["stream"] = true
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	var reply *Reply
	lost, err := post(ctx, c.m, url+"/chat/completions", body, ev, func(resp *http.Response, gev Events, attempt *Usage) error {
		var r *chatReply
		var err error
		// A server that ignores stream answers with the whole reply.
		whole := strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json")
		if stream && !whole {
			r, err = readOpenAIStream(resp.Body, gev)
		} else {
			r, err = readOpenAIReply(resp.Body)
		}
		if err != nil {
			if r != nil {
				*attempt = r.reply().Usage
			}
			return err
		}
		if c.m.Thinking == "off" {
			r.Details = nil
		}
		reply = r.reply()
		if (!stream || whole) && ev.Thought != nil && r.Thought != "" {
			ev.Thought(r.Thought)
		}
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

// chatToolCall is a tool call as chat completions stores it.
type chatToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// chatReasoning is the reasoning text beside a reply's content. DeepSeek's own
// API calls it reasoning_content, OpenRouter reasoning; a server that sends
// both sends the same text twice. OpenRouter also sends reasoning_details, the
// form it takes back with the next request.
type chatReasoning struct {
	ReasoningContent string            `json:"reasoning_content"`
	Reasoning        string            `json:"reasoning"`
	Details          []json.RawMessage `json:"reasoning_details"`
}

func (r chatReasoning) text() string { return cmp.Or(r.ReasoningContent, r.Reasoning) }

// detailsField is where OpenRouter gives a reply's reasoning and reads it back.
// Without it a model starts each request of a turn knowing what it ran and
// what came out, but not why it ran it.
const detailsField = "reasoning_details"

// detailJoiner rebuilds reasoning_details from a stream, where a block of text
// comes in many pieces. A block must go back as the model wrote it, so the
// joined text is the only change; anything else is kept as it came.
type detailJoiner struct{ blocks []*detailBlock }

type detailBlock struct {
	whole  json.RawMessage            // a block that does not come in pieces
	key    string                     // the field its text is in
	text   strings.Builder            // that text so far
	fields map[string]json.RawMessage // the other fields
}

func (j *detailJoiner) add(piece json.RawMessage) {
	var f map[string]json.RawMessage
	if json.Unmarshal(piece, &f) != nil || f == nil {
		return
	}
	var key, text string
	switch string(f["type"]) {
	case `"reasoning.text"`:
		key = "text"
	case `"reasoning.summary"`:
		key = "summary"
	default:
		j.blocks = append(j.blocks, &detailBlock{whole: piece})
		return
	}
	_ = json.Unmarshal(f[key], &text)
	delete(f, key)
	if n := len(j.blocks); n > 0 {
		b := j.blocks[n-1]
		// A signature ends its block.
		signed := isSet(b.fields["signature"]) && text != ""
		if b.key == key && !signed && string(b.fields["index"]) == string(f["index"]) {
			b.text.WriteString(text)
			for k, v := range f {
				if isSet(v) {
					b.fields[k] = v
				}
			}
			return
		}
	}
	b := &detailBlock{key: key, fields: f}
	b.text.WriteString(text)
	j.blocks = append(j.blocks, b)
}

func isSet(v json.RawMessage) bool { return v != nil && string(v) != "null" }

func (j *detailJoiner) details() []json.RawMessage {
	var out []json.RawMessage
	for _, b := range j.blocks {
		if b.key == "" {
			out = append(out, b.whole)
			continue
		}
		b.fields[b.key] = mustJSON(b.text.String())
		out = append(out, mustJSON(b.fields))
	}
	return out
}

// chatUsage is chat completions' token counts. ServerTools is OpenRouter's
// report of the server tools it ran for the request.
type chatUsage struct {
	Prompt     int64 `json:"prompt_tokens"`
	Completion int64 `json:"completion_tokens"`
	Details    struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	ServerTools *struct {
		WebSearchRequests int `json:"web_search_requests"`
	} `json:"server_tool_use_details"`
}

// chatReply is the assistant's reply, whether it came whole or streamed.
type chatReply struct {
	Text         string
	Thought      string            // a whole reply's reasoning; a streamed one's is reported as it arrives
	Details      []json.RawMessage // the reasoning to send back, in order
	Refusal      string
	ToolCalls    []chatToolCall
	FinishReason string
	Usage        chatUsage
}

// reply is r as the loop sees it.
func (r *chatReply) reply() *Reply {
	reply := &Reply{Text: r.Text}
	reply.Usage = Usage{In: r.Usage.Prompt - r.Usage.Details.Cached, Out: r.Usage.Completion, CacheRead: r.Usage.Details.Cached}
	if r.Usage.ServerTools != nil {
		reply.Searches = r.Usage.ServerTools.WebSearchRequests
	}
	msg := map[string]any{"role": "assistant", "content": r.Text}
	if len(r.ToolCalls) > 0 {
		msg["tool_calls"] = r.ToolCalls
		for _, tc := range r.ToolCalls {
			call := ToolCall{ID: tc.ID}
			if tc.Function.Name != BashName {
				call.Bad = fmt.Sprintf("there is no tool named %q; the only tool is bash", tc.Function.Name)
			} else {
				call.Command, call.TimeoutS, call.Bad = parseBashInput([]byte(tc.Function.Arguments))
			}
			reply.Calls = append(reply.Calls, call)
		}
	}
	if len(r.Details) > 0 {
		msg[detailsField] = r.Details
	}
	reply.Message = mustJSON(msg)
	switch {
	case len(reply.Calls) > 0:
		reply.Stop = StopTool
	case r.FinishReason == "length":
		reply.Stop = StopMaxTokens
	case r.FinishReason == "content_filter" || r.Refusal != "":
		reply.Stop = StopRefusal
		reply.Detail = r.Refusal
	default:
		reply.Stop = StopEnd
	}
	return reply
}

// readOpenAIReply reads a reply that came whole.
func readOpenAIReply(body io.Reader) (*chatReply, error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, &retryError{err: fmt.Errorf("reading the model's reply: %w", err)}
	}
	var r struct {
		Choices []struct {
			Message struct {
				chatReasoning
				Content   json.RawMessage `json:"content"`
				Refusal   string          `json:"refusal"`
				ToolCalls []chatToolCall  `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage chatUsage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("the model's reply was not JSON: %w", err)
	}
	if len(r.Choices) == 0 {
		return nil, fmt.Errorf("the model's reply had no choices: %.500s", raw)
	}
	ch := r.Choices[0]
	out := &chatReply{Thought: ch.Message.text(), Details: ch.Message.Details, Refusal: ch.Message.Refusal, ToolCalls: ch.Message.ToolCalls, FinishReason: ch.FinishReason, Usage: r.Usage}
	_ = json.Unmarshal(ch.Message.Content, &out.Text)
	return out, nil
}

// readOpenAIStream rebuilds a streamed reply from its chunks: text deltas,
// and tool calls that arrive in pieces, matched by index. Text and reasoning
// are reported as they arrive. With stream_options.include_usage the usage
// comes in a last chunk with no choices.
func readOpenAIStream(body io.Reader, ev Events) (*chatReply, error) {
	out := &chatReply{}
	var text, refusal strings.Builder
	var calls []*chatToolCall
	var details detailJoiner
	done := false
	rd := bufio.NewReaderSize(body, 1<<16)
	for {
		line, err := rd.ReadString('\n')
		if data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			data = strings.TrimSpace(data)
			if data == "[DONE]" {
				done = true
				break
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						chatReasoning
						Content   string `json:"content"`
						Refusal   string `json:"refusal"`
						ToolCalls []struct {
							Index    int    `json:"index"`
							ID       string `json:"id"`
							Type     string `json:"type"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
				Usage *chatUsage `json:"usage"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if jerr := json.Unmarshal([]byte(data), &chunk); jerr != nil {
				return out, fmt.Errorf("a chunk of the model's reply was not JSON: %w: %.500s", jerr, data)
			}
			if chunk.Error != nil {
				return out, failedReply(fmt.Errorf("the model's reply stopped with an error: %s", chunk.Error.Message), chunk.Error.Message)
			}
			if chunk.Usage != nil {
				out.Usage = *chunk.Usage
			}
			for _, ch := range chunk.Choices {
				d := ch.Delta
				if t := d.text(); t != "" && ev.Thought != nil {
					ev.Thought(t)
				}
				for _, piece := range d.Details {
					details.add(piece)
				}
				if d.Content != "" {
					text.WriteString(d.Content)
					if ev.Text != nil {
						ev.Text(d.Content)
					}
				}
				refusal.WriteString(d.Refusal)
				if len(d.ToolCalls) > 0 && ev.blockDone != nil {
					ev.blockDone() // the text before a tool call is complete
				}
				for _, tc := range d.ToolCalls {
					if tc.Index < 0 || tc.Index > 1000 {
						return out, fmt.Errorf("the model's reply had a tool call with index %d", tc.Index)
					}
					for len(calls) <= tc.Index {
						calls = append(calls, nil)
					}
					call := calls[tc.Index]
					if call == nil {
						call = &chatToolCall{Type: "function"}
						calls[tc.Index] = call
					}
					if tc.ID != "" {
						call.ID = tc.ID
					}
					if tc.Type != "" {
						call.Type = tc.Type
					}
					call.Function.Name += tc.Function.Name
					call.Function.Arguments += tc.Function.Arguments
				}
				if ch.FinishReason != nil && *ch.FinishReason != "" {
					out.FinishReason = *ch.FinishReason
					if ev.blockDone != nil {
						ev.blockDone()
					}
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, &retryError{err: fmt.Errorf("reading the model's reply: %w", err)}
		}
	}
	// Some servers end the stream without [DONE]; a finish reason says the
	// reply is complete all the same.
	if !done && out.FinishReason == "" {
		return out, &retryError{err: fmt.Errorf("the model's reply ended early")}
	}
	out.Text, out.Refusal, out.Details = text.String(), refusal.String(), details.details()
	for _, call := range calls {
		if call != nil {
			out.ToolCalls = append(out.ToolCalls, *call)
		}
	}
	return out, nil
}
