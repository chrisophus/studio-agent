package share

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

// The app answers a question, and the log then shows another client's
// answer first: the app is told its answer was not the one used.
func TestAdapterSaysWhenItsAnswerWasDropped(t *testing.T) {
	clientInR, clientInW := io.Pipe()
	clientOutR, clientOutW := io.Pipe()
	hubInR, hubInW := io.Pipe()
	hubOutR, hubOutW := io.Pipe()
	t.Cleanup(func() { clientInW.Close(); hubOutW.Close(); clientOutR.Close() })
	go func() { _ = Adapt(context.Background(), clientInR, clientOutW, hubInW, hubOutR, 1, "sock") }()

	sends := make(chan map[string]json.RawMessage, 32)
	go func() {
		hub := bufio.NewScanner(hubInR)
		hub.Buffer(nil, 1<<20)
		for hub.Scan() {
			var m map[string]json.RawMessage
			if json.Unmarshal(hub.Bytes(), &m) == nil && m["send"] != nil {
				var in map[string]json.RawMessage
				_ = json.Unmarshal(m["send"], &in)
				sends <- in
			}
		}
	}()
	nextSend := func() map[string]json.RawMessage {
		t.Helper()
		select {
		case in := <-sends:
			return in
		case <-time.After(10 * time.Second):
			t.Fatal("the hub got nothing")
			return nil
		}
	}
	hubWrite := func(s string) {
		t.Helper()
		if _, err := io.WriteString(hubOutW, s+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	client := bufio.NewScanner(clientOutR)
	client.Buffer(nil, 1<<20)
	lines := make(chan string, 32)
	go func() {
		for client.Scan() {
			lines <- client.Text()
		}
		close(lines)
	}()
	until := func(what, has string) {
		t.Helper()
		timeout := time.After(10 * time.Second)
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("the output ended before %s", what)
				}
				if strings.Contains(l, has) {
					return
				}
			case <-timeout:
				t.Fatalf("no %s", what)
			}
		}
	}

	hubWrite(`{"hello":{"hub":"h"}}`)
	io.WriteString(clientInW, `{"jsonrpc":"2.0","id":1,"method":"session/new","params":{"cwd":"/","mcpServers":[]}}`+"\n")
	req := nextSend()
	hubWrite(`{"seq":0,"sent":true,"msg":{"jsonrpc":"2.0","id":` + string(req["id"]) + `,"method":"session/new"}}`)
	hubWrite(`{"seq":1,"msg":{"jsonrpc":"2.0","id":` + string(req["id"]) + `,"result":{"sessionId":"s1"}}}`)
	until("the answer to session/new", `"sessionId":"s1"`)

	hubWrite(`{"seq":2,"msg":{"jsonrpc":"2.0","id":7,"method":"session/request_permission","params":{"sessionId":"s1","toolCall":{"toolCallId":"c1"}}}}`)
	until("the question", "session/request_permission")
	io.WriteString(clientInW, `{"jsonrpc":"2.0","id":7,"result":{"outcome":{"outcome":"selected","optionId":"reject"}}}`+"\n")
	if got := nextSend(); string(got["id"]) != "7" {
		t.Fatalf("the hub got %v", got)
	}
	// The hub used a page's answer, logged before the app's.
	hubWrite(`{"seq":3,"sent":true,"msg":{"jsonrpc":"2.0","id":7,"result":{"outcome":{"outcome":"selected","optionId":"allow"}}}}`)
	until("the note that the question was answered elsewhere", "_studio-agent/answered")
}

// The client's $/cancel_request names its own request id; the hub has the
// request under the prefixed id, so that is what the cancel must carry.
func TestAdapterPrefixesCancelRequest(t *testing.T) {
	clientInR, clientInW := io.Pipe()
	hubInR, hubInW := io.Pipe()
	hubOutR, hubOutW := io.Pipe()
	t.Cleanup(func() { clientInW.Close(); hubOutW.Close() })
	go func() { _ = Adapt(context.Background(), clientInR, io.Discard, hubInW, hubOutR, 1, "sock") }()

	sends := make(chan map[string]json.RawMessage, 32)
	go func() {
		hub := bufio.NewScanner(hubInR)
		hub.Buffer(nil, 1<<20)
		for hub.Scan() {
			var m map[string]json.RawMessage
			if json.Unmarshal(hub.Bytes(), &m) == nil && m["send"] != nil {
				var in map[string]json.RawMessage
				_ = json.Unmarshal(m["send"], &in)
				sends <- in
			}
		}
	}()
	next := func() map[string]json.RawMessage {
		t.Helper()
		select {
		case in := <-sends:
			return in
		case <-time.After(10 * time.Second):
			t.Fatal("the hub got nothing")
			return nil
		}
	}
	io.WriteString(hubOutW, `{"hello":{"hub":"h"}}`+"\n")
	io.WriteString(clientInW, `{"jsonrpc":"2.0","id":5,"method":"session/prompt","params":{"sessionId":"s1","prompt":[]}}`+"\n")
	req := next()
	io.WriteString(clientInW, `{"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":5}}`+"\n")
	cancel := next()
	var params map[string]json.RawMessage
	if err := json.Unmarshal(cancel["params"], &params); err != nil {
		t.Fatal(err)
	}
	if string(params["requestId"]) != string(req["id"]) {
		t.Fatalf("cancel names %s, the request went out as %s", params["requestId"], req["id"])
	}
}
