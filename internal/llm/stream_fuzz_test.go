package llm

import (
	"bytes"
	"testing"
)

// The stream readers take whatever a server sends: a bad stream is an error,
// never a crash.
func FuzzStreams(f *testing.F) {
	for _, s := range []string{
		"", "data: [DONE]\n\n", "data: null\n\n", "data: {}\n\n", "data: {\n\n",
		"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		"data: {\"type\":\"content_block_delta\",\"index\":7,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\"}}\n\n",
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\",\"tool_calls\":[{\"index\":3,\"function\":{\"name\":\"bash\",\"arguments\":\"{\"}}]}}]}\n\ndata: [DONE]\n\n",
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":-1}]}}]}\n\n",
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[]}}\n\n",
		"data: {\"type\":\"response.completed\"}\n\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(_ *testing.T, body []byte) {
		_, _ = readAnthropicStream(bytes.NewReader(body), Events{})
		_, _ = readOpenAIStream(bytes.NewReader(body), Events{})
		_, _ = readOpenAIReply(bytes.NewReader(body))
		_, _ = readResponsesStream(bytes.NewReader(body), Events{})
		_, _ = readResponsesReply(bytes.NewReader(body))
	})
}
