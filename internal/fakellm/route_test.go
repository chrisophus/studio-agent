package fakellm

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func ask(t *testing.T, m *Model, body string) string {
	t.Helper()
	resp, err := http.Post(m.URL()+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	// The text arrives in two deltas: put it back together.
	var text strings.Builder
	for _, l := range strings.Split(string(b), "\n") {
		if d, ok := strings.CutPrefix(l, "data: "); ok {
			var ev struct {
				Delta struct {
					Text string `json:"text"`
				} `json:"delta"`
			}
			_ = json.Unmarshal([]byte(d), &ev)
			text.WriteString(ev.Delta.Text)
		}
	}
	return text.String()
}

// A route sees the last thing the person said and how many command results have come back
// since; the status line the framework puts beside results is not a prompt.
func TestRouteSeesPromptAndResults(t *testing.T) {
	var got []Request
	m := New(t).Route(func(r Request) Step {
		got = append(got, r)
		return Step{Text: "ok"}
	})
	ask(t, m, `{"messages":[{"role":"user","content":[{"type":"text","text":"fix it"}]}]}`)
	ask(t, m, `{"messages":[
	 {"role":"user","content":"fix it"},
	 {"role":"assistant","content":[{"type":"tool_use","id":"a","name":"bash","input":{}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"x"},{"type":"text","text":"[turn 1 | 2k/300k]"}]}]}`)
	if len(got) != 2 {
		t.Fatalf("%d requests routed, want 2", len(got))
	}
	if got[0].Prompt != "fix it" || got[0].Results != 0 || got[0].N != 1 {
		t.Errorf("first: %+v", got[0])
	}
	if got[1].Prompt != "fix it" || got[1].Results != 1 || got[1].N != 2 {
		t.Errorf("second: %+v", got[1])
	}
}

// The script answers first; the route takes over when it has run out.
func TestRouteAfterScript(t *testing.T) {
	m := New(t, Step{Text: "scripted"}).Route(func(Request) Step { return Step{Text: "routed"} })
	if out := ask(t, m, `{"messages":[]}`); !strings.Contains(out, "scripted") {
		t.Errorf("first answer %q", out)
	}
	if out := ask(t, m, `{"messages":[]}`); !strings.Contains(out, "routed") {
		t.Errorf("second answer %q", out)
	}
}

func TestStartAtUsesTheAddress(t *testing.T) {
	m, err := StartAt("127.0.0.1:0", Step{Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if out := ask(t, m, `{"messages":[]}`); !strings.Contains(out, "hi") {
		t.Errorf("answer %q", out)
	}
	if _, err := StartAt(strings.TrimPrefix(m.URL(), "http://")); err == nil {
		t.Error("a second model on the same address started")
	}
}
