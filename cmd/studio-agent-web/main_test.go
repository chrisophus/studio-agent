package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/share"
)

// fakeAgent is a stand-in agent. It answers each line it is sent with what
// reply makes of it (the same line, if there is none), and writes what say
// is given.
type fakeAgent struct {
	session string
	reply   func(line string) []string
	// say writes a line as the agent; end makes the agent exit: its output ends.
	say func(line string)
	end func()
	// got is each line the agent was sent.
	got chan string
}

// pipes starts the agent and gives its input and output.
func (f *fakeAgent) pipes() (io.WriteCloser, io.Reader) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	var mu sync.Mutex
	f.got = make(chan string, 64)
	f.say = func(line string) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = io.WriteString(outW, line+"\n")
	}
	go func() {
		sc := bufio.NewScanner(inR)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			select {
			case f.got <- sc.Text():
			default:
			}
			out := []string{sc.Text()}
			if f.reply != nil {
				out = f.reply(sc.Text())
			}
			for _, l := range out {
				f.say(l)
			}
		}
		outW.Close()
	}()
	f.end = func() { outW.Close() }
	return inW, outR
}

// host stands in for `studio-agent share`: agents that each have a hub,
// reached by the session they hold or by their socket. It outlives a server,
// as the agents do.
type host struct {
	t       *testing.T
	reply   func(line string) []string
	started chan *fakeAgent
	// viewers hears each change in a hub's count of viewers.
	viewers chan int
	// fail makes the next agent end before it says anything.
	fail bool
	// shared, if set, is what each hub reads for its clients (share.Hub.Share).
	shared func(session string) json.RawMessage

	mu       sync.Mutex
	agents   map[string]*hostAgent // by socket
	sessions map[string]*hostAgent
	conns    int
	starts   int // how often `studio-agent share` was run
}

type hostAgent struct {
	h      *host
	socket string
	mu     sync.Mutex
	hub    *share.Hub
	fake   *fakeAgent
}

func newHost(t *testing.T, reply func(line string) []string) *host {
	return &host{t: t, reply: reply, started: make(chan *fakeAgent, 8), viewers: make(chan int, 64), agents: map[string]*hostAgent{}, sessions: map[string]*hostAgent{}}
}

// newHub gives the agent a hub on a new fake agent. a.mu is held.
func (a *hostAgent) newHub(session string) {
	f := &fakeAgent{session: session, reply: a.h.reply}
	in, out := f.pipes()
	a.hub, a.fake = share.New(a.h.t.TempDir(), in, out, func(n int) {
		select {
		case a.h.viewers <- n:
		default:
		}
	}), f
	if a.h.shared != nil {
		a.hub.Share(5*time.Millisecond, a.h.shared)
	}
	a.h.started <- f
}

// join is the agent's rule for a sharing client (acpserver.joinHub).
func (a *hostAgent) join(hello share.Hello) (*share.Hub, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case hello.Hub != "" && hello.Hub != a.hub.ID():
		return nil, false
	case hello.Watch:
		return a.hub, true
	case hello.Hub != "":
		return a.hub, a.hub.Join(hello.After)
	}
	if !a.hub.Join(-1) {
		a.hub.Close()
		a.newHub(a.fake.session)
		return a.hub, a.hub.Join(-1)
	}
	return a.hub, true
}

// connect is a sharing client's connection to the agent.
func (a *hostAgent) connect() *shareConn {
	toHubR, toHubW := io.Pipe()
	fromHubR, fromHubW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		share.Serve(ctx, toHubR, fromHubW, a.socket, a.join, nil)
		fromHubW.Close()
	}()
	a.h.mu.Lock()
	a.h.conns++
	a.h.mu.Unlock()
	return newShareConn(toHubW, fromHubR, func() { cancel(); toHubW.Close(); fromHubR.Close() }, func() string { return "it broke" })
}

func (h *host) start(session string) (*shareConn, error) {
	h.mu.Lock()
	h.starts++
	a := h.sessions[session]
	fail := h.fail
	h.fail = false
	if a == nil && !fail {
		a = &hostAgent{h: h, socket: fmt.Sprintf("sock-%d", len(h.agents))}
		a.newHub(session)
		h.agents[a.socket] = a
		if session != "" {
			h.sessions[session] = a
		}
	}
	h.mu.Unlock()
	if fail {
		r, w := io.Pipe()
		w.Close()
		return newShareConn(io.Discard, r, func() {}, func() string { return "it broke" }), nil
	}
	return a.connect(), nil
}

func (h *host) dial(socket string) (*shareConn, error) {
	h.mu.Lock()
	a := h.agents[socket]
	h.mu.Unlock()
	if a == nil {
		return nil, errors.New("no such socket")
	}
	return a.connect(), nil
}

// the is the agent holding the session.
func (h *host) the(session string) *hostAgent {
	h.t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.sessions[session]
	if a == nil {
		h.t.Fatalf("no agent holds %s", session)
	}
	return a
}

// rig is the server with fake agents; started gets each one as it starts.
func rig(t *testing.T) (*httptest.Server, chan *fakeAgent) {
	t.Helper()
	_, srv, h := rigWith(t, nil)
	return srv, h.started
}

// rigWith is rig with the agents' reply, and gives the server and the host.
func rigWith(t *testing.T, reply func(line string) []string) (*server, *httptest.Server, *host) {
	t.Helper()
	h := newHost(t, reply)
	s, srv := serverOn(t, h)
	return s, srv, h
}

// serverOn is a server whose agents are the host's.
func serverOn(t *testing.T, h *host) (*server, *httptest.Server) {
	t.Helper()
	s := newServer("/work", nil)
	s.ping = time.Hour
	s.start, s.dial = h.start, h.dial
	s.tell = func(notice) {}
	srv := httptest.NewServer(s.handler())
	t.Cleanup(func() { srv.Close(); s.hangUp() })
	return s, srv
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

// token reads the page token the way the page does.
func token(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	resp, err := http.Get(srv.URL + "/api/info")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var info struct{ Token string }
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil || info.Token == "" {
		t.Fatalf("/api/info gave no token: %v", err)
	}
	return info.Token
}

func open(t *testing.T, srv *httptest.Server, query string) (events, context.CancelFunc, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tok := "?token=" + token(t, srv)
	if query != "" {
		tok += "&" + strings.TrimPrefix(query, "?")
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/stream"+tok, nil)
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
	var hello struct{ Conn string }
	if name != "hello" || json.Unmarshal([]byte(data), &hello) != nil || hello.Conn == "" {
		t.Fatalf("first event = %q %q, want hello with the connection id", name, data)
	}
	return ev, cancel, hello.Conn
}

func post(t *testing.T, srv *httptest.Server, conn, body string, header ...string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/api/send?token="+token(t, srv)+"&conn="+conn, strings.NewReader(body))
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

// A message the page posts reaches the agent as one line; the page reads it
// back from the log as sent, and then what the agent writes. A hub with no
// session is let go when its page leaves, which closes the agent's input.
func TestMessagesPassBothWays(t *testing.T) {
	srv, started := rig(t)
	ev, hangUp, conn := open(t, srv, "")
	f := <-started
	if code := post(t, srv, conn, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"method\": \"initialize\"\n}"); code != http.StatusNoContent {
		t.Fatalf("send: status %d", code)
	}
	const line = `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	if name, data := ev.next(t); name != "sent" || data != line {
		t.Fatalf("got %q %q, want the page's message on one line, as sent", name, data)
	}
	if name, data := ev.next(t); name != "" || data != line {
		t.Fatalf("got %q %q, want the agent's message", name, data)
	}
	if code := post(t, srv, conn, "not json"); code != http.StatusBadRequest {
		t.Errorf("a message that is not JSON: status %d, want 400", code)
	}
	if code := post(t, srv, "nope", "{}"); code != http.StatusGone {
		t.Errorf("an unknown connection: status %d, want 410", code)
	}
	if got := <-f.got; got != line {
		t.Errorf("the agent got %q", got)
	}
	hangUp()
}

// An agent whose connection ends is reported, and one that never started
// with the end of its stderr.
func TestAgentEndIsReported(t *testing.T) {
	_, srv, h := rigWith(t, nil)
	ev, _, _ := open(t, srv, "")
	f := <-h.started
	if f.session != "" {
		t.Fatalf("session = %q, want none", f.session)
	}
	f.end()
	if name, _ := ev.next(t); name != "closed" {
		t.Fatalf("got %q, want closed", name)
	}

	h.mu.Lock()
	h.fail = true
	h.mu.Unlock()
	resp, err := http.Get(srv.URL + "/api/stream?token=" + token(t, srv))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if name, data := (events{bufio.NewReader(resp.Body)}).next(t); name != "closed" || data != `{"error":"it broke"}` {
		t.Fatalf("an agent that did not start: got %q %q, want closed with the stderr", name, data)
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
		req, _ := http.NewRequest("GET", srv.URL+"/api/stream?token="+token(t, srv)+"&session=../x", nil)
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
	zscaler := iface{name: "utun8", addrs: []net.Addr{&net.IPNet{IP: net.ParseIP("100.69.0.1"), Mask: net.CIDRMask(16, 32)}}}
	says := func(ips ...string) func() ([]string, error) {
		return func() ([]string, error) { return ips, nil }
	}
	fails := func(msg string) func() ([]string, error) {
		return func() ([]string, error) { return nil, errors.New(msg) }
	}
	ts := on("utun4", "100.101.102.103")
	for name, is := range map[string][]iface{"first": {ts, zscaler}, "last": {zscaler, ts}} {
		if got, err := listenAddr("tailscale:8377", with(is...), says("100.101.102.103")); err != nil || got != "100.101.102.103:8377" {
			t.Errorf("tailscale interface %s = %q, %v", name, got, err)
		}
	}
	if got, err := listenAddr("tailscale:8377", with(on("lo", "127.0.0.1"), on("eth0", "192.168.1.5"), on("tailscale0", "100.101.102.103")), says("100.101.102.103")); err != nil || got != "100.101.102.103:8377" {
		t.Errorf("tailscale0 = %q, %v", got, err)
	}
	refused := map[string]struct {
		ips  func() ([]string, error)
		want string
	}{
		"no program":  {fails("the tailscale program was not found"), "was not found"},
		"fails":       {fails("`tailscale ip -4` failed: exit status 1: not running"), "not running"},
		"times out":   {fails("`tailscale ip -4` did not answer within 5s"), "did not answer"},
		"no address":  {says(), "printed no address"},
		"not held":    {says("100.99.99.99"), "100.99.99.99"},
		"not an IPv4": {says("fd7a:115c:a1e0::1", "junk"), "no interface"},
	}
	for name, c := range refused {
		_, err := listenAddr("tailscale:8377", with(zscaler, on("eth0", "192.168.1.5")), c.ips)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "-listen <address>:<port>") {
			t.Errorf("%s: err = %v, want a refusal with %q", name, err, c.want)
		}
	}
	if got, err := listenAddr("0.0.0.0:9", with(), fails("unused")); err != nil || got != "0.0.0.0:9" {
		t.Errorf("a plain address = %q, %v", got, err)
	}
	if _, err := listenAddr("tailscale", with(), fails("unused")); err == nil {
		t.Error("an address without a port: want an error")
	}
}

// tailscaleIPs runs the program: a fake script on PATH stands in for it.
func TestTailscaleIPs(t *testing.T) {
	old := tailscaleTimeout
	defer func() { tailscaleTimeout = old }()
	run := func(script string) ([]string, error) {
		dir := t.TempDir()
		if script != "" {
			if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir)
		return tailscaleIPs()
	}
	if got, err := run(`[ "$1 $2" = "ip -4" ] && echo 100.1.2.3`); err != nil || len(got) != 1 || got[0] != "100.1.2.3" {
		t.Errorf("ok = %v, %v", got, err)
	}
	if _, err := run("echo not running >&2; exit 1"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("failing program: err = %v", err)
	}
	tailscaleTimeout = 100 * time.Millisecond
	if _, err := run("while :; do :; done"); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("slow program: err = %v", err)
	}
}

// A wrapper script whose child keeps the output pipe open must not hold the
// call past the timeout.
func TestTailscaleIPsChildHoldsPipe(t *testing.T) {
	old := tailscaleTimeout
	defer func() { tailscaleTimeout = old }()
	tailscaleTimeout = 200 * time.Millisecond
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte("#!/bin/sh\nsleep 6\necho done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	start := time.Now()
	_, err := tailscaleIPs()
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("err = %v, want did not answer", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("returned after %s, want well before the child ends", d)
	}
}

// The page and its files are served.
func TestPageIsServed(t *testing.T) {
	srv, _ := rig(t)
	for _, path := range []string{"/", "/app.js", "/core/client.js", "/style.css"} {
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

// Without the page token, or with a wrong one, the stream and send are refused
// and no agent starts; /api/info is not readable from another origin.
func TestPageTokenIsRequired(t *testing.T) {
	srv, started := rig(t)
	get := func(path string) *http.Response {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	for _, q := range []string{"", "?token=", "?token=wrong", "?token=" + token(t, srv) + "x"} {
		if code := get("/api/stream" + q).StatusCode; code != http.StatusForbidden {
			t.Errorf("stream%s: status %d, want 403", q, code)
		}
		req, _ := http.NewRequest("POST", srv.URL+"/api/send?conn=x&"+strings.TrimPrefix(q, "?"), strings.NewReader("{}"))
		req.Header.Set("Origin", srv.URL)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("send%s: status %d, want 403", q, resp.StatusCode)
		}
	}
	if n := len(started); n != 0 {
		t.Errorf("%d agents started without the token, want 0", n)
	}
	// With the token it works, and a send passes the guard (no such conn: 410).
	_, _, conn := open(t, srv, "")
	<-started
	if code := post(t, srv, conn, "{}"); code != http.StatusNoContent {
		t.Errorf("send with the token: status %d, want 204", code)
	}
	resp := get("/api/info")
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("/api/info sends Access-Control-Allow-Origin")
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("/api/info Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
}

// A server that starts again has a new token: the old one is refused, so the
// page reads /api/info again when it reconnects.
func TestRestartedServerHasNewToken(t *testing.T) {
	a, _ := rig(t)
	b, _ := rig(t)
	old := token(t, a)
	if old == token(t, b) {
		t.Fatal("two servers share a token")
	}
	resp, err := http.Get(b.URL + "/api/stream?token=" + old)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("the old token: status %d, want 403", resp.StatusCode)
	}
}

// The page takes the token from /api/info and puts it on every request, reading it
// again at every connection. (There is no browser in the tests.)
func TestPageUsesToken(t *testing.T) {
	srv, _ := rig(t)
	resp, err := http.Get(srv.URL + "/link.js")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	js := string(b)
	for _, want := range []string{"/api/info", "info.token", "/api/stream?token=", "/api/send?token=", "/api/call?token="} {
		if !strings.Contains(js, want) {
			t.Errorf("link.js lacks %q", want)
		}
	}
}
