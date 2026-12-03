package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

func (c *openaiClient) StripThinking(messages []json.RawMessage, _ int) []json.RawMessage {
	return messages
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
	if c.m.MaxTokens > 0 {
		body["max_completion_tokens"] = c.m.MaxTokens
	}
	url := strings.TrimRight(c.m.BaseURL, "/")
	if url == "" {
		return nil, fmt.Errorf("model %s has no base_url", c.m.Model)
	}
	var reply *Reply
	err := post(ctx, c.m, url+"/chat/completions", body, func(resp *http.Response) error {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return &retryError{err: fmt.Errorf("reading the model's reply: %w", err)}
		}
		var r struct {
			Choices []struct {
				Message struct {
					Content   json.RawMessage `json:"content"`
					Refusal   string          `json:"refusal"`
					ToolCalls []struct {
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
				Details    struct {
					Cached int64 `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("the model's reply was not JSON: %w", err)
		}
		if len(r.Choices) == 0 {
			return fmt.Errorf("the model's reply had no choices: %.500s", raw)
		}
		ch := r.Choices[0]
		reply = &Reply{}
		reply.Usage = Usage{In: r.Usage.Prompt - r.Usage.Details.Cached, Out: r.Usage.Completion, CacheRead: r.Usage.Details.Cached}
		_ = json.Unmarshal(ch.Message.Content, &reply.Text)
		msg := map[string]any{"role": "assistant", "content": reply.Text}
		if len(ch.Message.ToolCalls) > 0 {
			msg["tool_calls"] = ch.Message.ToolCalls
			for _, tc := range ch.Message.ToolCalls {
				call := ToolCall{ID: tc.ID}
				if tc.Function.Name != BashName {
					call.Bad = fmt.Sprintf("there is no tool named %q; the only tool is bash", tc.Function.Name)
				} else {
					call.Command, call.TimeoutS, call.Bad = parseBashInput([]byte(tc.Function.Arguments))
				}
				reply.Calls = append(reply.Calls, call)
			}
		}
		reply.Message = mustJSON(msg)
		switch {
		case len(reply.Calls) > 0:
			reply.Stop = StopTool
		case ch.FinishReason == "length":
			reply.Stop = StopMaxTokens
		case ch.FinishReason == "content_filter" || ch.Message.Refusal != "":
			reply.Stop = StopRefusal
			reply.Detail = ch.Message.Refusal
		default:
			reply.Stop = StopEnd
		}
		if ev.Text != nil && reply.Text != "" {
			ev.Text(reply.Text)
		}
		return nil
	})
	return reply, err
}
