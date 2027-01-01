package llm

import (
	"encoding/json"
	"strings"
)

// PartKind says what a Part of a stored conversation is.
type PartKind string

const (
	// PartUser is a user message: the prompt and any images.
	PartUser PartKind = "user"
	// PartNote is text the framework added to the conversation, such as a
	// finish-check note or a turn footer sent as its own message.
	PartNote PartKind = "note"
	// PartText is the model's answer text.
	PartText PartKind = "text"
	// PartThought is the model's reasoning, where it has readable text.
	PartThought PartKind = "thought"
	// PartCall is a bash call the model made.
	PartCall PartKind = "call"
	// PartResult is a call's output.
	PartResult PartKind = "result"
)

// Part is one piece of a stored conversation, in no wire format, so a client
// can be shown the conversation again.
type Part struct {
	Kind   PartKind
	Text   string  // the text, or a result's output
	Images []Image // a user message's images
	Call   ToolCall
	// ID is the call a result answers.
	ID string
	// Error marks a result the API was told is an error.
	Error bool
}

// noteMark starts the text the framework adds as a user message.
const noteMark = "[harness]"

func userParts(text string, images []Image) []Part {
	if strings.HasPrefix(text, noteMark) && len(images) == 0 {
		return []Part{{Kind: PartNote, Text: text}}
	}
	return []Part{{Kind: PartUser, Text: text, Images: images}}
}

// History is messages, stored in the Anthropic Messages format, as Parts.
func (c *anthropicClient) History(messages []json.RawMessage) []Part {
	var parts []Part
	for _, raw := range messages {
		var m struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			if m.Role == "user" {
				parts = append(parts, userParts(text, nil)...)
			} else if text != "" {
				parts = append(parts, Part{Kind: PartText, Text: text})
			}
			continue
		}
		var blocks []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
			ToolUse  string          `json:"tool_use_id"`
			Content  json.RawMessage `json:"content"`
			IsError  bool            `json:"is_error"`
			Source   struct {
				Type      string `json:"type"`
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
			} `json:"source"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		var images []Image
		for _, b := range blocks {
			switch b.Type {
			case "text":
				if m.Role == "user" {
					parts = append(parts, userParts(b.Text, images)...)
					images = nil
				} else if b.Text != "" {
					parts = append(parts, Part{Kind: PartText, Text: b.Text})
				}
			case "image":
				if b.Source.Type == "base64" {
					images = append(images, Image{MediaType: b.Source.MediaType, Data: b.Source.Data})
				}
			case "thinking":
				if b.Thinking != "" {
					parts = append(parts, Part{Kind: PartThought, Text: b.Thinking})
				}
			case "tool_use":
				call := ToolCall{ID: b.ID}
				if b.Name != BashName {
					call.Bad = "unknown tool " + b.Name
				} else {
					call.Command, call.TimeoutS, call.Bad = parseBashInput(b.Input)
				}
				parts = append(parts, Part{Kind: PartCall, Call: call})
			case "tool_result":
				parts = append(parts, Part{Kind: PartResult, ID: b.ToolUse, Text: textOf(b.Content), Error: b.IsError})
			}
		}
		if len(images) > 0 {
			parts = append(parts, Part{Kind: PartUser, Images: images})
		}
	}
	return parts
}

// resultText is a tool result's content, which is a string or text blocks.
func textOf(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &blocks)
	var texts []string
	for _, b := range blocks {
		if b.Type == "text" {
			texts = append(texts, b.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// History is messages, stored in the chat completions format, as Parts.
func (c *openaiClient) History(messages []json.RawMessage) []Part {
	var parts []Part
	for _, raw := range messages {
		var m struct {
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			Reasoning string          `json:"reasoning_content"`
			Details   []struct {
				Text    string `json:"text"`
				Summary string `json:"summary"`
			} `json:"reasoning_details"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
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
				ImageURL struct {
					URL string `json:"url"`
				} `json:"image_url"`
			}
			_ = json.Unmarshal(m.Content, &blocks)
			var images []Image
			var texts []string
			for _, b := range blocks {
				switch b.Type {
				case "text":
					texts = append(texts, b.Text)
				case "image_url":
					if im, ok := dataURL(b.ImageURL.URL); ok {
						images = append(images, im)
					}
				}
			}
			parts = append(parts, userParts(strings.Join(texts, "\n"), images)...)
		case "assistant":
			if m.Reasoning != "" {
				parts = append(parts, Part{Kind: PartThought, Text: m.Reasoning})
			}
			for _, d := range m.Details {
				if text := d.Text + d.Summary; text != "" {
					parts = append(parts, Part{Kind: PartThought, Text: text})
				}
			}
			if text := textOf(m.Content); text != "" {
				parts = append(parts, Part{Kind: PartText, Text: text})
			}
			for _, tc := range m.ToolCalls {
				call := ToolCall{ID: tc.ID}
				if tc.Function.Name != BashName {
					call.Bad = "unknown tool " + tc.Function.Name
				} else {
					call.Command, call.TimeoutS, call.Bad = parseBashInput([]byte(tc.Function.Arguments))
				}
				parts = append(parts, Part{Kind: PartCall, Call: call})
			}
		case "tool":
			parts = append(parts, Part{Kind: PartResult, ID: m.ToolCallID, Text: textOf(m.Content)})
		}
	}
	return parts
}

// dataURL decodes a base64 data URL into an Image.
func dataURL(u string) (Image, bool) {
	rest, ok := strings.CutPrefix(u, "data:")
	if !ok {
		return Image{}, false
	}
	media, data, ok := strings.Cut(rest, ";base64,")
	if !ok {
		return Image{}, false
	}
	return Image{MediaType: media, Data: data}, true
}
