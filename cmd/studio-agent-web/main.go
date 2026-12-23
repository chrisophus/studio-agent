// Command studio-agent-web is a browser client for studio-agent. It serves one
// page and passes Agent Client Protocol messages between that page and a
// `studio-agent share`, which lets several pages use one agent; the page is
// the ACP client. It shares no code with the agent but the protocols.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var webFiles embed.FS

// server passes messages between pages and the agents' hubs (relay.go).
type server struct {
	// start runs `studio-agent share [session]`: a connection to the hub
	// of the agent kept running for the session, or to a new agent's.
	start func(session string) (*shareConn, error)
	// dial connects to a hub's agent again, on the socket its hello named.
	dial func(socket string) (*shareConn, error)
	cwd  string
	// hosts are the names, besides IP addresses and localhost, the page may
	// be asked for (see hostAllowed).
	hosts map[string]bool
	// ping is how often an idle stream is written to, so that a dead one is
	// noticed and a proxy keeps a quiet one open.
	ping time.Duration
	// token is made when the server starts and given by /api/info, which
	// only the page's own origin can read. Every other /api/ path needs it
	// as the query parameter `token`: headers cannot tell a request another
	// site's page makes (an <img>, a no-cors fetch) from the page's own.
	token string

	// push notifies the browsers that asked for it; nil when its file
	// cannot be kept.
	push *pusher
	// tell is what is done with a hub's notice: notify, but in tests.
	tell func(notice)

	mu   sync.Mutex
	hubs map[string]*hubRef
	// opening has a lock for each session a page is opening, so that two
	// pages that open one session at once get one agent (see stream).
	opening map[string]*sync.Mutex
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "studio-agent-web:", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:8377", "the address to serve on; `tailscale:8377` serves on this machine's Tailscale address")
	dir := flag.String("C", ".", "the directory new sessions work in unless the page names another")
	bin := flag.String("agent", "", "the studio-agent binary (default: the one beside this program, else on PATH)")
	contact := flag.String("push-contact", "mailto:studio-agent-web@localhost.invalid", "the contact address notifications name to the browser's push service (a mailto: or https: URL)")
	var allow hostList
	flag.Var(&allow, "allow-host", "another host name the page may be opened under (repeatable)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: studio-agent-web [-listen addr] [-C dir] [-agent path] [-allow-host name] [-- studio-agent acp flags, such as --sandbox]")
		flag.PrintDefaults()
	}
	flag.Parse()
	cwd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	path, err := agentBinary(*bin)
	if err != nil {
		return fmt.Errorf("studio-agent was not found: %w (install it, or name it with -agent)", err)
	}
	addr, err := listenAddr(*listen, systemIfaces)
	if err != nil {
		return err
	}
	s := newServer(cwd, allow)
	acpFlags := flag.Args()
	s.start = func(session string) (*shareConn, error) { return startShare(path, session, acpFlags) }
	s.dial = dialShare
	if d, err := os.UserConfigDir(); err == nil {
		// The key the browsers subscribe with, and the browsers.
		if s.push, err = loadPusher(filepath.Join(d, "studio-agent", "web-push.json"), *contact); err != nil {
			fmt.Fprintln(os.Stderr, "studio-agent-web: no notifications:", err)
		}
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Handler: s.handler(), BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(os.Stderr, "studio-agent-web: http://%s (sessions start in %s)\n", ln.Addr(), cwd)
	if host, _, _ := net.SplitHostPort(ln.Addr().String()); !net.ParseIP(host).IsLoopback() {
		fmt.Fprintln(os.Stderr, "studio-agent-web: anyone who can reach this address can run commands as you; there is no password")
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	// The streams end with ctx; give them a moment to hang up. The agents
	// go on: each is kept running by its own rules.
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	s.hangUp()
	return nil
}

func newServer(cwd string, allow []string) *server {
	s := &server{cwd: cwd, hosts: map[string]bool{}, ping: 15 * time.Second, hubs: map[string]*hubRef{}, opening: map[string]*sync.Mutex{}, token: newID()}
	s.tell = s.notify
	if h, err := os.Hostname(); err == nil {
		s.hosts[strings.ToLower(h)] = true
	}
	for _, h := range allow {
		s.hosts[strings.ToLower(h)] = true
	}
	return s
}

type hostList []string

func (h *hostList) String() string     { return strings.Join(*h, ",") }
func (h *hostList) Set(v string) error { *h = append(*h, v); return nil }

// agentBinary finds studio-agent: the one beside this program, else on PATH.
func agentBinary(flagged string) (string, error) {
	if flagged != "" {
		return flagged, nil
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), "studio-agent")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	return exec.LookPath("studio-agent")
}

// tailnet is the range Tailscale gives its machines' IPv4 addresses from.
var tailnet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// iface is a network interface with its addresses.
type iface struct {
	name  string
	addrs []net.Addr
}

// systemIfaces lists this machine's interfaces.
func systemIfaces() ([]iface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []iface
	for _, i := range ifs {
		as, err := i.Addrs()
		if err != nil {
			continue
		}
		out = append(out, iface{i.Name, as})
	}
	return out, nil
}

// tailscaleName says whether an interface is named as Tailscale's are:
// tailscale0 on Linux, utunN on macOS, or ts-prefixed.
func tailscaleName(name string) bool {
	for _, p := range []string{"tailscale", "utun", "ts"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// listenAddr is the address to serve on. A host of "tailscale" stands for
// this machine's Tailscale address: the first address in 100.64.0.0/10 of an
// interface named like Tailscale's. That range is also handed out by some ISPs,
// mobile links and other VPNs, so an address on any other interface is not taken.
func listenAddr(flagged string, ifaces func() ([]iface, error)) (string, error) {
	host, port, err := net.SplitHostPort(flagged)
	if err != nil {
		return "", fmt.Errorf("-listen %q: %w", flagged, err)
	}
	if host != "tailscale" {
		return flagged, nil
	}
	is, err := ifaces()
	if err != nil {
		return "", err
	}
	var others []string
	for _, i := range is {
		for _, a := range i.addrs {
			n, ok := a.(*net.IPNet)
			if !ok || !tailnet.Contains(n.IP) {
				continue
			}
			if tailscaleName(i.name) {
				return net.JoinHostPort(n.IP.String(), port), nil
			}
			others = append(others, i.name+" ("+n.IP.String()+")")
		}
	}
	msg := "-listen tailscale: no Tailscale interface has an address in 100.64.0.0/10; is Tailscale up?"
	if len(others) > 0 {
		msg += " Interfaces with an address in that range that are not Tailscale's by name: " + strings.Join(others, ", ")
	}
	return "", errors.New(msg + ". `-listen <address>:<port>` names one by hand.")
}

// startShare runs `studio-agent share [session]`: the agent kept running
// for the session, or a new one, which then goes on when this connection to
// it ends.
func startShare(path, session string, acpFlags []string) (*shareConn, error) {
	args := []string{"share"}
	if session != "" {
		args = append(args, session)
	}
	cmd := exec.Command(path, append(args, acpFlags...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	tail := &tailBuf{}
	cmd.Stderr = tail
	// The agent outlives this server: in a session of its own, an interrupt
	// typed at the server's terminal does not reach it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	hung := make(chan struct{})
	c := newShareConn(in, out, func() { _ = in.Close(); close(hung) }, func() string {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
		return tail.String()
	})
	// It is not killed, only waited for, and only once its output has been
	// read to the end or given up: Wait closes the pipe, and what was still
	// unread in it (the hub's last line) would be lost.
	go func() {
		select {
		case <-c.eof:
		case <-hung:
		}
		_ = cmd.Wait()
		close(done)
	}()
	return c, nil
}

// dialShare connects to an agent's sharing socket.
func dialShare(socket string) (*shareConn, error) {
	c, err := net.Dial("unix", socket)
	if err != nil {
		return nil, err
	}
	return newShareConn(c, c, func() { _ = c.Close() }, nil), nil
}

// tailBuf keeps the end of what is written to it, up to 4096 bytes.
type tailBuf struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4096 {
		t.b = append([]byte(nil), t.b[len(t.b)-4096:]...)
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.b))
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	static, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(err)
	}
	files := http.FileServer(http.FS(static))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		// The page changes with the program; a phone must not keep an old one.
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("POST /api/send", s.send)
	mux.HandleFunc("POST /api/call", s.call)
	mux.HandleFunc("POST /api/push/subscribe", s.pushSubscribe)
	mux.HandleFunc("POST /api/push/unsubscribe", s.pushUnsubscribe)
	mux.HandleFunc("POST /api/push/test", s.pushTest)
	return s.guard(mux)
}

// guard refuses requests a page on another site could make the browser send.
// The server has no password: what protects it is who can reach its address,
// so a web page the user happens to visit must not be able to use the
// user's browser as its way in.
func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A name an attacker points at this address (DNS rebinding) would
		// make its page same-origin with this server: only known names pass.
		if !s.hostAllowed(r.Host) {
			http.Error(w, "this server is not served under the name "+r.Host+" (see -allow-host)", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "cross-origin requests are refused", http.StatusForbidden)
				return
			}
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// A browser sends neither Origin nor Sec-Fetch-* on a same-origin
			// GET over plain HTTP (a tailnet address), and another site's
			// <img> or no-cors fetch arrives the same way: only the token
			// tells them apart.
			if r.URL.Path != "/api/info" &&
				subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("token")), []byte(s.token)) != 1 {
				http.Error(w, "missing or wrong page token (reload the page)", http.StatusForbidden)
				return
			}
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				http.Error(w, "cross-site requests are refused", http.StatusForbidden)
				return
			}
			// A browser names the origin of every POST a page makes.
			if r.Method == http.MethodPost && r.Header.Get("Origin") == "" && r.Header.Get("Sec-Fetch-Site") == "" {
				http.Error(w, "a POST must name its origin", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hostAllowed says whether the page may be asked for under this Host header:
// an IP address, localhost, this machine's name, a Tailscale name (*.ts.net)
// or one given with -allow-host.
func (s *server) hostAllowed(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if net.ParseIP(host) != nil || host == "localhost" || strings.HasSuffix(host, ".ts.net") {
		return true
	}
	return s.hosts[host]
}

func (s *server) info(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	info := map[string]string{"cwd": s.cwd, "token": s.token}
	if s.push != nil {
		info["pushKey"] = s.push.publicKey()
	}
	_ = json.NewEncoder(w).Encode(info)
}

// validSession says whether id can name a session's directory.
func validSession(id string) bool {
	return id != "" && id == filepath.Base(id) && !strings.HasPrefix(id, ".") && !strings.HasPrefix(id, "-") && !strings.ContainsAny(id, "/\\ \t\r\n")
}

func (s *server) pushSubscribe(w http.ResponseWriter, r *http.Request) {
	var sub subscription
	if s.push == nil {
		http.Error(w, "this server keeps no push subscriptions", http.StatusNotFound)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&sub); err != nil {
		http.Error(w, "the subscription is not JSON", http.StatusBadRequest)
		return
	}
	if err := s.push.subscribe(sub); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) pushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var sub subscription
	if s.push == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&sub); err != nil {
		http.Error(w, "the subscription is not JSON", http.StatusBadRequest)
		return
	}
	if err := s.push.unsubscribe(sub.Endpoint); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pushTest sends a notice to the browser that asks, and answers with what
// its push service said.
func (s *server) pushTest(w http.ResponseWriter, r *http.Request) {
	var sub subscription
	if s.push == nil {
		http.Error(w, "this server keeps no push subscriptions", http.StatusNotFound)
		return
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&sub); err != nil || sub.Endpoint == "" {
		http.Error(w, "the subscription is not JSON", http.StatusBadRequest)
		return
	}
	payload, _ := json.Marshal(notice{Title: "studio-agent", Body: "Notifications work.", URL: "/", Tag: "test"})
	w.Header().Set("Content-Type", "application/json")
	answers := s.push.send(payload, sub.Endpoint)
	if answers == nil {
		answers = []sent{} // a browser the server does not know: an empty list, not null
	}
	_ = json.NewEncoder(w).Encode(answers)
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
