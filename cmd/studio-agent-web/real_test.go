package main

import (
	"crypto/ecdh"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// agentScript is a stand-in studio-agent binary: it runs body as a shell script.
func agentScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// startShare runs the real command: with the session and the flags, in a
// session of its own, and with nothing lost of what an agent that exits at
// once wrote last.
func TestStartShareRunsTheAgent(t *testing.T) {
	bin := agentScript(t, `group=$(ps -o pgid= -p $$ | tr -d ' ')
own=no; [ "$group" = "$$" ] && own=yes
echo "the agent's complaint" >&2
echo "{\"answer\":\"$*\",\"error\":\"own=$own\"}"
echo '{"closed":true}'
`)
	c, err := startShare(bin, "s1", []string{"--sandbox"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	first, err := c.read()
	if err != nil {
		t.Fatal(err)
	}
	if first.Answer != "share s1 --sandbox" {
		t.Errorf("arguments = %q", first.Answer)
	}
	if first.Error != "own=yes" {
		t.Error("the agent shares the server's process group: an interrupt at the terminal would reach it")
	}
	if last, err := c.read(); err != nil || !last.Closed {
		t.Errorf("the last line = %+v, %v", last, err)
	}
	if _, err := c.read(); err != io.EOF {
		t.Errorf("after the last line: %v, want EOF", err)
	}
	if got := c.stderr(); got != "the agent's complaint" {
		t.Errorf("stderr = %q", got)
	}
}

func TestStartShareWithoutABinary(t *testing.T) {
	if _, err := startShare(filepath.Join(t.TempDir(), "none"), "", nil); err == nil {
		t.Error("a binary that does not exist was started")
	}
}

func TestTailBufKeepsTheEnd(t *testing.T) {
	var b tailBuf
	for range 100 {
		_, _ = b.Write([]byte(strings.Repeat("x", 99) + "\n"))
	}
	_, _ = b.Write([]byte("the end\n"))
	if got := b.String(); len(got) > 4096 || !strings.HasSuffix(got, "the end") {
		t.Errorf("%d bytes, ending %q", len(got), got[max(0, len(got)-20):])
	}
}

func TestDialShareTalksToASocket(t *testing.T) {
	// Not t.TempDir(): a socket's path must stay short.
	dir, err := os.MkdirTemp("", "saw")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		peer, err := ln.Accept()
		if err != nil {
			return
		}
		defer peer.Close()
		var in map[string]string
		if json.NewDecoder(peer).Decode(&in) == nil {
			_, _ = io.WriteString(peer, `{"answer":"`+in["say"]+`"}`+"\n")
		}
	}()
	c, err := dialShare(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if err := c.write(map[string]string{"say": "hello"}); err != nil {
		t.Fatal(err)
	}
	if l, err := c.read(); err != nil || l.Answer != "hello" {
		t.Errorf("answer = %+v, %v", l, err)
	}
	if _, err := dialShare(filepath.Join(dir, "none")); err == nil {
		t.Error("a socket that does not exist was reached")
	}
}

func TestPushEndpoints(t *testing.T) {
	posted := 0
	svc := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posted++
		w.WriteHeader(http.StatusCreated)
	}))
	defer svc.Close()
	browser, err := ecdh.P256().GenerateKey(strings.NewReader(strings.Repeat("seed", 40)))
	if err != nil {
		t.Fatal(err)
	}
	var sub subscription
	sub.Endpoint = svc.URL + "/push/abc"
	sub.Keys.P256dh = b64.EncodeToString(browser.PublicKey().Bytes())
	sub.Keys.Auth = b64.EncodeToString([]byte("0123456789abcdef"))
	raw, err := json.Marshal(sub)
	if err != nil {
		t.Fatal(err)
	}
	good, plain := string(raw), strings.Replace(string(raw), "https://", "http://", 1)

	serve := func(p *pusher) func(what, body string) (int, string) {
		s := newServer(t.TempDir(), nil)
		s.push = p
		srv := httptest.NewServer(s.handler())
		t.Cleanup(srv.Close)
		tok := token(t, srv)
		return func(what, body string) (int, string) {
			t.Helper()
			req, _ := http.NewRequest("POST", srv.URL+"/api/push/"+what+"?token="+tok, strings.NewReader(body))
			req.Header.Set("Origin", srv.URL)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, strings.TrimSpace(string(b))
		}
	}
	p, err := loadPusher(filepath.Join(t.TempDir(), "web-push.json"), "mailto:someone@example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	p.client = svc.Client()
	call := serve(p)
	check := func(what, body string, status int, contains string) {
		t.Helper()
		if code, got := call(what, body); code != status || !strings.Contains(got, contains) {
			t.Errorf("%s %.60s: %d %q, want %d %q", what, body, code, got, status, contains)
		}
	}
	check("test", good, 200, "[]") // a browser it does not know: an empty list, not null
	check("subscribe", good, 204, "")
	check("test", good, 200, "201")
	if posted != 1 {
		t.Errorf("%d notices were posted, want 1", posted)
	}
	check("unsubscribe", good, 204, "")
	check("test", good, 200, "[]")
	check("subscribe", plain, 400, "https")
	check("test", "{}", 400, "not JSON")
	for _, what := range []string{"subscribe", "unsubscribe", "test"} {
		check(what, "{", 400, "not JSON")
		check(what, `{"endpoint":"`+strings.Repeat("x", 1<<16)+`"}`, 400, "not JSON")
	}

	// A server that could not load its keys.
	call = serve(nil)
	check("subscribe", good, 404, "no push")
	check("unsubscribe", good, 204, "")
	check("test", good, 404, "no push")
}
