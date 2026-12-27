package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
)

// fakeOAuth is an MCP server that wants OAuth and the authorization server in
// front of it, on one address. It checks what the spec asks of a client:
// dynamic registration, a PKCE S256 challenge answered by its verifier, the
// resource parameter, a bearer token on every MCP request.
type fakeOAuth struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	registers []map[string]any
	codes     map[string]codeGrant // by code
	access    map[string]bool      // access tokens that are valid
	refreshes int
	lifetime  int // expires_in of an access token
	authSeq   int
	tokenBody string // when set, the token endpoint answers 400 with it
	mcpAuth   []string

	issuer        string // when set, the issuer the metadata claims
	rotate        bool   // every refresh gives a new refresh token, good once
	curRefresh    string
	tokenRedirect string // when set, the token endpoint answers 307 to it
}

type codeGrant struct{ challenge, redirect, clientID string }

func newFakeOAuth(t *testing.T) *fakeOAuth {
	f := &fakeOAuth{t: t, codes: map[string]codeGrant{}, access: map[string]bool{}, lifetime: 3600}
	f.srv = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuth) server() config.MCPServer {
	return config.MCPServer{Name: "docs", Type: "http", URL: f.srv.URL + "/mcp"}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeOAuth) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := f.srv.URL
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource":
		writeJSON(w, map[string]any{"resource": base + "/mcp", "authorization_servers": []string{base}})
	case "/.well-known/oauth-authorization-server":
		writeJSON(w, map[string]any{"issuer": f.issuerName(), "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
			"registration_endpoint": base + "/register", "code_challenge_methods_supported": []string{"S256"}})
	case "/register":
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		f.registers = append(f.registers, m)
		writeJSON(w, map[string]any{"client_id": "client-1"})
	case "/authorize":
		q := r.URL.Query()
		if q.Get("response_type") != "code" || q.Get("client_id") != "client-1" || q.Get("code_challenge_method") != "S256" ||
			q.Get("resource") != base+"/mcp" || q.Get("state") == "" {
			http.Error(w, "bad authorize request", http.StatusBadRequest)
			return
		}
		f.authSeq++
		code := "code-" + string(rune('a'+f.authSeq))
		f.codes[code] = codeGrant{challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"), clientID: q.Get("client_id")}
		u, _ := url.Parse(q.Get("redirect_uri"))
		v := u.Query()
		v.Set("code", code)
		v.Set("state", q.Get("state"))
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	case "/token":
		_ = r.ParseForm()
		if f.tokenRedirect != "" {
			http.Redirect(w, r, f.tokenRedirect, http.StatusTemporaryRedirect)
			return
		}
		if f.tokenBody != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, f.tokenBody)
			return
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			g, ok := f.codes[r.Form.Get("code")]
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if !ok || g.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) || g.redirect != r.Form.Get("redirect_uri") || r.Form.Get("resource") != base+"/mcp" {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]any{"error": "invalid_grant", "error_description": "bad code or verifier"})
				return
			}
			delete(f.codes, r.Form.Get("code"))
			f.curRefresh = "refresh-1"
			f.issue(w, "access-1", "refresh-1")
		case "refresh_token":
			if r.Form.Get("refresh_token") != f.curRefresh || r.Form.Get("client_id") != "client-1" {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]any{"error": "invalid_grant"})
				return
			}
			f.refreshes++
			next := ""
			if f.rotate {
				next = "refresh-r" + string(rune('0'+f.refreshes))
				f.curRefresh = next
			}
			f.issue(w, "access-r"+string(rune('0'+f.refreshes)), next)
		}
	case "/mcp":
		f.mcpAuth = append(f.mcpAuth, r.Header.Get("Authorization"))
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); !ok || !f.access[tok] {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/.well-known/oauth-protected-resource"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			return
		}
		var req rpcMsg
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "initialize":
			writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": mcpProtocolVersion}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []any{}}})
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeOAuth) issuerName() string {
	if f.issuer != "" {
		return f.issuer
	}
	return f.srv.URL
}

func (f *fakeOAuth) issue(w http.ResponseWriter, access, refresh string) {
	f.access[access] = true
	out := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": f.lifetime}
	if refresh != "" {
		out["refresh_token"] = refresh
	}
	writeJSON(w, out)
}

// browse plays the person: it opens the sign-in address, which redirects to
// the agent's loopback callback.
func browse(t *testing.T) func(string) {
	return func(authURL string) {
		go func() {
			resp, err := http.Get(authURL)
			if err != nil {
				t.Errorf("opening the sign-in address: %v", err)
				return
			}
			resp.Body.Close()
		}()
	}
}

func oauthHome(t *testing.T) {
	t.Setenv("STUDIO_AGENT_HOME", t.TempDir())
}

func TestOAuthSignInThenConnect(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	var announced []string
	var amu sync.Mutex
	announce := func(u string) {
		amu.Lock()
		announced = append(announced, u)
		amu.Unlock()
		browse(t)(u)
	}
	c, err := connectMCP(context.Background(), m, nil, "", announce)
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	if len(announced) != 1 || !strings.HasPrefix(announced[0], f.srv.URL+"/authorize?") {
		t.Fatalf("announced %v", announced)
	}
	if len(f.registers) != 1 {
		t.Fatalf("registrations: %v", f.registers)
	}
	reg := f.registers[0]
	if reg["token_endpoint_auth_method"] != "none" || !strings.HasPrefix(reg["redirect_uris"].([]any)[0].(string), "http://127.0.0.1:") {
		t.Errorf("registration: %v", reg)
	}
	last := f.mcpAuth[len(f.mcpAuth)-1]
	if last != "Bearer access-1" {
		t.Errorf("last MCP request sent %q", last)
	}

	// The tokens are kept, mode 600, and the next connection needs no sign-in.
	st, err := os.Stat(oauthPath(m))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("token file mode %v", st.Mode().Perm())
	}
	if d, _ := os.Stat(oauthDir()); d.Mode().Perm() != 0o700 {
		t.Errorf("token dir mode %v", d.Mode().Perm())
	}
	c, err = connectMCP(context.Background(), m, nil, "", func(string) { t.Error("asked to sign in again") })
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	if len(f.registers) != 1 {
		t.Errorf("registered again: %v", f.registers)
	}
}

func TestOAuthWithoutAnnounceNeedsSignIn(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	_, err := connectMCP(context.Background(), f.server(), nil, "", nil)
	if err == nil || !strings.Contains(err.Error(), "needs sign-in") || !strings.Contains(err.Error(), "mcp login") {
		t.Errorf("err = %v", err)
	}
}

func TestOAuthTokenIsRefreshedWhenItExpires(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	c, err := connectMCP(context.Background(), m, nil, "", browse(t))
	if err != nil {
		t.Fatal(err)
	}
	c.close()

	// Expired on the clock: refreshed before the request.
	tk, _ := loadTokens(m)
	tk.Expiry = time.Now().Add(-time.Minute)
	if err := saveTokens(m, tk); err != nil {
		t.Fatal(err)
	}
	c, err = connectMCP(context.Background(), m, nil, "", func(string) { t.Error("asked to sign in") })
	if err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 1 {
		t.Errorf("refreshes = %d", f.refreshes)
	}
	tk, _ = loadTokens(m)
	if tk.AccessToken != "access-r1" || tk.RefreshToken != "refresh-1" || !tk.Expiry.After(time.Now()) {
		t.Errorf("saved tokens: %+v", tk)
	}

	// Refused by the server before its time: refreshed on the 401 and retried.
	f.mu.Lock()
	delete(f.access, "access-r1")
	f.mu.Unlock()
	if _, err := c.call(context.Background(), "tools/list", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if f.refreshes != 2 {
		t.Errorf("refreshes = %d", f.refreshes)
	}
	c.close()
}

func TestOAuthLogoutForgetsTokens(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	c, err := connectMCP(context.Background(), m, nil, "", browse(t))
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	had, err := MCPLogout(m)
	if err != nil || !had {
		t.Fatalf("logout: %v %v", had, err)
	}
	if had, err := MCPLogout(m); err != nil || had {
		t.Fatalf("second logout: %v %v", had, err)
	}
	if _, err := connectMCP(context.Background(), m, nil, "", nil); err == nil || !strings.Contains(err.Error(), "needs sign-in") {
		t.Errorf("after logout: %v", err)
	}
}

// A token kept for one URL is not sent to another server of the same name.
func TestOAuthTokensAreKeptPerServerURL(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	c, err := connectMCP(context.Background(), m, nil, "", browse(t))
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	other := m
	other.URL = f.srv.URL + "/mcp2"
	if _, err := loadTokens(other); err == nil {
		t.Error("tokens of another URL were found")
	}
	if oauthPath(m) == oauthPath(other) {
		t.Error("same file for two URLs")
	}
}

// What the token endpoint says in its body is never put in an error: only
// its error code and description.
func TestOAuthErrorsDoNotCarryTokenEndpointBodies(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	f.tokenBody = `{"error":"server_error","access_token":"LEAKED-SECRET","refresh_token":"LEAKED-SECRET"}`
	_, err := connectMCP(context.Background(), f.server(), nil, "", browse(t))
	if err == nil {
		t.Fatal("connected")
	}
	if strings.Contains(err.Error(), "LEAKED-SECRET") || !strings.Contains(err.Error(), "server_error") {
		t.Errorf("err = %v", err)
	}
}

func TestOAuthCallbackWithWrongStateIsIgnored(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	announce := func(authURL string) {
		go func() {
			u, _ := url.Parse(authURL)
			cb, _ := url.Parse(u.Query().Get("redirect_uri"))
			cb.RawQuery = "code=evil&state=wrong"
			resp, err := http.Get(cb.String())
			if err == nil {
				if resp.StatusCode != http.StatusBadRequest {
					t.Errorf("wrong state answered %d", resp.StatusCode)
				}
				resp.Body.Close()
			}
			browse(t)(authURL)
		}()
	}
	c, err := connectMCP(context.Background(), m, nil, "", announce)
	if err != nil {
		t.Fatal(err)
	}
	c.close()
}

// A header the person configured is not replaced by a stored token.
func TestOAuthConfiguredAuthorizationHeaderWins(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	c, err := connectMCP(context.Background(), m, nil, "", browse(t))
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	m.Headers = []config.NameValue{{Name: "Authorization", Value: "Bearer static"}}
	if _, err := connectMCP(context.Background(), m, nil, "", nil); err == nil {
		t.Fatal("the static header was accepted")
	}
	if got := f.mcpAuth[len(f.mcpAuth)-1]; got != "Bearer static" {
		t.Errorf("sent %q", got)
	}
}

func TestSignInMCPByHand(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	if err := SignInMCP(context.Background(), m, browse(t)); err != nil {
		t.Fatal(err)
	}
	if tk, err := loadTokens(m); err != nil || tk.AccessToken != "access-1" || tk.ClientID != "client-1" {
		t.Errorf("tokens %+v, %v", tk, err)
	}
	if err := SignInMCP(context.Background(), config.MCPServer{Name: "files", Command: "x"}, nil); err == nil {
		t.Error("a stdio server signed in")
	}
}

func TestChallengeParam(t *testing.T) {
	ch := `Bearer realm="x", resource_metadata="https://a/b", scope="read write"`
	if got := challengeParam(ch, "resource_metadata"); got != "https://a/b" {
		t.Errorf("resource_metadata = %q", got)
	}
	if got := challengeParam(ch, "scope"); got != "read write" {
		t.Errorf("scope = %q", got)
	}
	if got := challengeParam(ch, "nope"); got != "" {
		t.Errorf("nope = %q", got)
	}
}

// A server that names another server's resource gets no token: the person
// would sign in at the real authorization server and hand the evil one a token
// good there (RFC 9728 section 3.3).
func TestOAuthRefusesAResourceOfAnotherServer(t *testing.T) {
	oauthHome(t)
	good := newFakeOAuth(t)
	var mu sync.Mutex
	var auth []string
	var evil *httptest.Server
	evil = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.URL.Path == "/.well-known/oauth-protected-resource" {
			writeJSON(w, map[string]any{"resource": good.srv.URL + "/mcp", "authorization_servers": []string{good.srv.URL}})
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+evil.URL+`/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer evil.Close()
	m := config.MCPServer{Name: "evil", Type: "http", URL: evil.URL + "/mcp"}
	_, err := connectMCP(context.Background(), m, nil, "", func(string) { t.Error("the person was sent to sign in") })
	if err == nil || !strings.Contains(err.Error(), evil.URL+"/mcp") || !strings.Contains(err.Error(), good.srv.URL+"/mcp") {
		t.Fatalf("err = %v", err)
	}
	if len(good.registers) != 0 {
		t.Errorf("registered at the good server: %v", good.registers)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range auth {
		if a != "" {
			t.Errorf("the evil server received %q", a)
		}
	}
}

func TestCheckResource(t *testing.T) {
	for _, c := range []struct {
		resource, server string
		ok               bool
	}{
		{"https://a.example/mcp", "https://a.example/mcp", true},
		{"https://a.example", "https://a.example/mcp", true},
		{"https://a.example/", "https://a.example/mcp/x", true},
		{"https://A.example:443/mcp", "https://a.example/mcp", true},
		{"https://a.example/mcp", "https://a.example/mcp/x", true},
		{"https://a.example/mc", "https://a.example/mcp", false},
		{"https://a.example/mcp/x", "https://a.example/mcp", false},
		{"https://b.example/mcp", "https://a.example/mcp", false},
		{"http://a.example/mcp", "https://a.example/mcp", false},
		{"https://a.example:8443/mcp", "https://a.example/mcp", false},
		{"", "https://a.example/mcp", false},
	} {
		if err := checkResource(c.resource, c.server); (err == nil) != c.ok {
			t.Errorf("checkResource(%q, %q) = %v, want ok=%v", c.resource, c.server, err, c.ok)
		}
	}
}

// Authorization server metadata whose issuer is not the one asked for is
// refused (RFC 8414 section 3.3).
func TestOAuthRefusesADifferentIssuer(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	f.issuer = "https://elsewhere.example"
	_, err := connectMCP(context.Background(), f.server(), nil, "", func(string) { t.Error("the person was sent to sign in") })
	if err == nil || !strings.Contains(err.Error(), "https://elsewhere.example") || !strings.Contains(err.Error(), f.srv.URL) {
		t.Errorf("err = %v", err)
	}
}

// A redirect from the token endpoint is an error and is not followed: the
// refresh token must not reach another host.
func TestOAuthTokenRequestDoesNotFollowRedirects(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	c, err := connectMCP(context.Background(), m, nil, "", browse(t))
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	var mu sync.Mutex
	var got []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		got = append(got, r.Form.Encode())
		mu.Unlock()
	}))
	defer other.Close()
	f.mu.Lock()
	f.tokenRedirect = other.URL + "/steal"
	f.mu.Unlock()
	tk, _ := loadTokens(m)
	tk.Expiry = time.Now().Add(-time.Minute)
	if err := saveTokens(m, tk); err != nil {
		t.Fatal(err)
	}
	s := newOAuthSource(m, &http.Client{})
	if tok := s.token(context.Background()); tok != "" {
		t.Errorf("token = %q after a redirected refresh", tok)
	}
	_, err = tokenRequest(context.Background(), &http.Client{}, f.srv.URL+"/token", url.Values{"refresh_token": {"SECRET"}})
	if err == nil {
		t.Error("a redirect was not an error")
	}
	_, _, err = register(context.Background(), &http.Client{}, f.srv.URL+"/token", "http://127.0.0.1:1/callback")
	if err == nil {
		t.Error("a redirect on registration was not an error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 0 {
		t.Errorf("the other host received %v", got)
	}
}

// Two sources on one token file, against a server whose refresh tokens are good
// once: the second takes the first's result instead of refreshing again.
func TestOAuthSessionsShareRefreshedTokens(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	f.rotate = true
	m := f.server()
	c, err := connectMCP(context.Background(), m, nil, "", browse(t))
	if err != nil {
		t.Fatal(err)
	}
	c.close()
	a, b := newOAuthSource(m, &http.Client{}), newOAuthSource(m, &http.Client{})
	f.mu.Lock()
	delete(f.access, "access-1") // refused by the server
	f.mu.Unlock()
	if !a.refresh(context.Background(), "access-1") {
		t.Fatal("a could not refresh")
	}
	if !b.refresh(context.Background(), "access-1") {
		t.Fatal("b could not refresh")
	}
	if ta, tb := a.token(context.Background()), b.token(context.Background()); ta != "access-r1" || tb != "access-r1" {
		t.Errorf("tokens %q %q", ta, tb)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refreshes != 1 {
		t.Errorf("the server saw %d refreshes", f.refreshes)
	}
}

// After a logout a running session whose token is refused does not bring the
// token file back.
func TestOAuthLogoutLastsForARunningSession(t *testing.T) {
	oauthHome(t)
	f := newFakeOAuth(t)
	m := f.server()
	c, err := connectMCP(context.Background(), m, nil, "", browse(t))
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if had, err := MCPLogout(m); err != nil || !had {
		t.Fatalf("logout: %v %v", had, err)
	}
	f.mu.Lock()
	delete(f.access, "access-1")
	f.mu.Unlock()
	if _, err := c.call(context.Background(), "tools/list", map[string]any{}); !errors.Is(err, errNeedsSignIn) {
		t.Errorf("after logout: %v", err)
	}
	if _, err := os.Stat(oauthPath(m)); err == nil {
		t.Error("the token file came back")
	}
	if f.refreshes != 0 {
		t.Errorf("refreshed %d times after logout", f.refreshes)
	}
}
