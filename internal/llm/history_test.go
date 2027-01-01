package llm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func raw(ss ...string) []json.RawMessage {
	var out []json.RawMessage
	for _, s := range ss {
		out = append(out, json.RawMessage(s))
	}
	return out
}

// show is parts in a line each, for comparing.
func show(parts []Part) string {
	var lines []string
	for _, p := range parts {
		switch p.Kind {
		case PartCall:
			lines = append(lines, fmt.Sprintf("call %s %q %d %q", p.Call.ID, p.Call.Command, p.Call.TimeoutS, p.Call.Bad))
		case PartResult:
			lines = append(lines, fmt.Sprintf("result %s %v %q", p.ID, p.Error, p.Text))
		default:
			line := fmt.Sprintf("%s %q", p.Kind, p.Text)
			for _, im := range p.Images {
				line += " +" + im.MediaType + ":" + im.Data
			}
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func TestAnthropicHistory(t *testing.T) {
	c := &anthropicClient{}
	got := show(c.History(raw(
		`{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAA"}},{"type":"text","text":"fix it"}]}`,
		`{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"s"},{"type":"thinking","thinking":"","signature":"s"},{"type":"redacted_thinking","data":"x"},{"type":"text","text":"On it."},{"type":"tool_use","id":"a","name":"bash","input":{"command":"ls","timeout_s":5}},{"type":"tool_use","id":"b","name":"edit","input":{}}]}`,
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"x\n[exit code: 0]"},{"type":"tool_result","tool_use_id":"b","content":[{"type":"text","text":"bad"}],"is_error":true},{"type":"text","text":"[harness] note"}]}`,
		`{"role":"user","content":"plain"}`,
		`{"role":"assistant","content":"Done."}`,
	)))
	want := `user "fix it" +image/png:AAA
thought "plan"
text "On it."
call a "ls" 5 ""
call b "" 0 "unknown tool edit"
result a false "x\n[exit code: 0]"
result b true "bad"
note "[harness] note"
user "plain"
text "Done."`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestOpenAIHistory(t *testing.T) {
	c := &openaiClient{}
	got := show(c.History(raw(
		`{"role":"user","content":"hello"}`,
		`{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/jpeg;base64,BBB"}},{"type":"text","text":"see"}]}`,
		`{"role":"assistant","content":"Looking.","reasoning_content":"why","tool_calls":[{"id":"c1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"pwd\"}"}}]}`,
		`{"role":"tool","tool_call_id":"c1","content":"/w\n[exit code: 0]"}`,
		`{"role":"assistant","content":null}`,
		`{"role":"user","content":"[harness] Before this prompt ends"}`,
		`{"role":"assistant","content":[{"type":"text","text":"Done."}],"reasoning_details":[{"type":"reasoning.text","text":"t"},{"type":"reasoning.encrypted","data":"E"},{"type":"reasoning.summary","summary":"s"}]}`,
	)))
	want := `user "hello"
user "see" +image/jpeg:BBB
thought "why"
text "Looking."
call c1 "pwd" 0 ""
result c1 false "/w\n[exit code: 0]"
note "[harness] Before this prompt ends"
thought "t"
thought "s"
text "Done."`
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}
