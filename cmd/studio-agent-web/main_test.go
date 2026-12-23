package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeAgent answers each line it is sent with the same line, and says when
// its input was closed.
type fakeAgent struct {
	session string
	closed  chan struct{}
	stderr  string
	// end makes the agent exit: its output ends.
	end func()
}

func (f *fakeAgent) proc() *agentProc {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() {
		_, _ = io.Copy(outW, inR)
		close(f.closed)
		outW.Close()
	}()
	f.end = func() { outW.Close() }
	return &agentProc{in: inW, out: outR, wait: func() string { <-f.closed; return f.stderr }}
}

// rig is the server with fake agents; started gets each one as it starts.
func rig(t *testing.T) (*httptest.Server, chan *fakeAgent) {
	t.Helper()
	s := newServer("/work", nil)
	s.ping = time.Hour
	started := make(chan *fakeAgent, 4)
	s.start = func(session string) (*agentProc, error) {
		f := &fakeAgent{session: session, closed: make(chan struct{}), stderr: "it broke"}
		started <- f
		return f.proc(), nil
	}
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)
	return srv, started
}

// events reads a stream's events as "event data" pairs.
type events struct{ rd *bufio.Reader }

func (e events) next(t *testing.T) (name, data string) {
	t.Helper()
	for {
		line, err := e.rd.ReadString('\n')
		if err != nil {
			t.Fatalf("the stream ended: %v", err)
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			name = line[len("event: "):]
		case strings.HasPrefix(line, "data: "):
			data = line[len("data: "):]
		case line == "" && data != "":
			return name, data
		}
	}
}

func open(t *testing.T, srv *httptest.Server, query string) (events, context.CancelFunc, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/stream"+query, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		t.Fatalf("stream: %s", resp.Status)
	}
	ev := events{bufio.NewReader(resp.Body)}
	name, data := ev.next(t)
	if name != "hello" || !strings.HasPrefix(data, `{"conn":"`) {
		t.Fatalf("first event = %q %q, want hello with the connection id", name, data)
	}
	return ev, cancel, strings.TrimSuffix(strings.TrimPrefix(data, `{"conn":"`), `"}`)
}

func post(t *testing.T, srv *httptest.Server, conn, body string, header ...string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/api/send?conn="+conn, strings.NewReader(body))
	req.Header.Set("Origin", srv.URL)
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
		} else if header[i+1] == "" {
			req.Header.Del(header[i])
		} else {
			req.Header.Set(header[i], header[i+1])
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// A message the page posts reaches the agent as one line, and what the
// agent writes comes back on the stream; when the page goes, the agent's
// input is closed.
func TestMessagesPassBothWays(t *testing.T) {
	srv, started := rig(t)
	ev, hangUp, conn := open(t, srv, "?session=20260101-000000-abc")
	f := <-started
	if f.session != "20260101-000000-abc" {
		t.Fatalf("the agent was started for session %q", f.session)
	}
	if code := post(t, srv, conn, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"method\": \"initialize\"\n}"); code != http.StatusNoContent {
		t.Fatalf("send: status %d", code)
	}
	if name, data := ev.next(t); name != "" || data != `{"jsonrpc":"2.0","id":1,"method":"initialize"}` {
		t.Fatalf("got %q %q, want the message on one line", name, data)
	}
	if code := post(t, srv, conn, "not json"); code != http.StatusBadRequest {
		t.Errorf("a message that is not JSON: status %d, want 400", code)
	}
	if code := post(t, srv, "nope", "{}"); code != http.StatusGone {
		t.Errorf("an unknown connection: status %d, want 410", code)
	}
	hangUp()
	select {
	case <-f.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the agent's input was not closed when the page left")
	}
	// Its id no longer sends.
	deadline := time.Now().Add(5 * time.Second)
	for post(t, srv, conn, "{}") != http.StatusGone {
		if time.Now().After(deadline) {
			t.Fatal("the connection id still works after the page left")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An agent that ends is reported with the end of its stderr.
func TestAgentEndIsReported(t *testing.T) {
	srv, started := rig(t)
	ev, _, _ := open(t, srv, "")
	f := <-started
	if f.session != "" {
		t.Fatalf("session = %q, want none", f.session)
	}
	f.end()
	name, data := ev.next(t)
	if name != "closed" || data != `{"error":"it broke"}` {
		t.Fatalf("got %q %q, want closed with the stderr", name, data)
	}
}

func TestRequestsFromOtherSitesAreRefused(t *testing.T) {
	srv, started := rig(t)
	_, _, conn := open(t, srv, "")
	<-started
	for name, header := range map[string][]string{
		"another origin":       {"Origin", "http://evil.example"},
		"no origin":            {"Origin", ""},
		"cross-site":           {"Sec-Fetch-Site", "cross-site"},
		"a name pointed at us": {"Host", "evil.example:80", "Origin", "http://evil.example:80"},
	} {
		if code := post(t, srv, conn, "{}", header...); code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, code)
		}
	}
	// The page itself is refused under an unknown name too.
	req, _ := http.NewRequest("GET", srv.URL+"/", nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("the page under another name: status %d, want 403", resp.StatusCode)
	}
	stream := func(header ...string) int {
		req, _ := http.NewRequest("GET", srv.URL+"/api/stream?session=../x", nil)
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// A session id with a path is a 400 once the request passes the guard.
	if code := stream("Sec-Fetch-Site", "same-origin"); code != http.StatusBadRequest {
		t.Errorf("a session id with a path: status %d, want 400", code)
	}
	if code := stream("Origin", srv.URL); code != http.StatusBadRequest {
		t.Errorf("a matching Origin: status %d, want 400 (past the guard)", code)
	}
	// A browser sends neither header on a same-origin GET over plain HTTP.
	if code := stream(); code != http.StatusBadRequest {
		t.Errorf("the stream with no Origin and no Sec-Fetch-Site: status %d, want 400 (past the guard)", code)
	}
	if code := stream("Origin", "http://evil.example"); code != http.StatusForbidden {
		t.Errorf("a stream from another origin: status %d, want 403", code)
	}
	if code := stream("Sec-Fetch-Site", "cross-site"); code != http.StatusForbidden {
		t.Errorf("a cross-site stream: status %d, want 403", code)
	}
	// None of the refused ones started an agent (only the first open did).
	if n := len(started); n != 0 {
		t.Errorf("%d agents started by refused or bad requests, want 0", n)
	}
}

func TestHostAllowed(t *testing.T) {
	s := newServer("/work", []string{"Box.Example"})
	for host, want := range map[string]bool{
		"127.0.0.1:8377": true, "100.101.102.103:8377": true, "[::1]:8377": true, "localhost:8377": true,
		"box.tail1234.ts.net": true, "box.example:8377": true, "evil.example": false, "ts.net.evil.example": false,
	} {
		if got := s.hostAllowed(host); got != want {
			t.Errorf("hostAllowed(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestListenAddr(t *testing.T) {
	with := func(is ...iface) func() ([]iface, error) {
		return func() ([]iface, error) { return is, nil }
	}
	on := func(name string, ips ...string) iface {
		i := iface{name: name}
		for _, ip := range ips {
			i.addrs = append(i.addrs, &net.IPNet{IP: net.ParseIP(ip), Mask: net.CIDRMask(32, 32)})
		}
		return i
	}
	if got, err := listenAddr("tailscale:8377", with(on("lo", "127.0.0.1"), on("eth0", "192.168.1.5"), on("tailscale0", "100.101.102.103"))); err != nil || got != "100.101.102.103:8377" {
		t.Errorf("tailscale:8377 = %q, %v", got, err)
	}
	if got, err := listenAddr("tailscale:8377", with(on("utun4", "100.101.102.103"))); err != nil || got != "100.101.102.103:8377" {
		t.Errorf("utun = %q, %v", got, err)
	}
	// An address in the range on another interface is not Tailscale's.
	for _, name := range []string{"eth0", "wwan0"} {
		_, err := listenAddr("tailscale:8377", with(on(name, "100.70.1.2")))
		if err == nil || !strings.Contains(err.Error(), name+" (100.70.1.2)") || !strings.Contains(err.Error(), "-listen <address>:<port>") {
			t.Errorf("%s: err = %v, want a refusal naming the interface", name, err)
		}
	}
	if got, err := listenAddr("tailscale:8377", with(on("wwan0", "100.70.1.2"), on("tailscale0", "100.101.102.103"))); err != nil || got != "100.101.102.103:8377" {
		t.Errorf("wwan0 and tailscale0 = %q, %v", got, err)
	}
	if _, err := listenAddr("tailscale:8377", with(on("lo", "127.0.0.1"), on("eth0", "192.168.1.5"))); err == nil {
		t.Error("no Tailscale address: want an error")
	}
	if got, err := listenAddr("0.0.0.0:9", with()); err != nil || got != "0.0.0.0:9" {
		t.Errorf("a plain address = %q, %v", got, err)
	}
	if _, err := listenAddr("tailscale", func() ([]iface, error) { return nil, errors.New("unused") }); err == nil {
		t.Error("an address without a port: want an error")
	}
}

// The page and its files are served.
func TestPageIsServed(t *testing.T) {
	srv, _ := rig(t)
	for _, path := range []string{"/", "/app.js", "/style.css"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || len(body) == 0 {
			t.Errorf("%s: status %d, %d bytes", path, resp.StatusCode, len(body))
		}
	}
}
