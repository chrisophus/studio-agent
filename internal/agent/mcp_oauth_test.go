package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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
		writeJSON(w, map[string]any{"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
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
			f.issue(w, "access-1", "refresh-1")
		case "refresh_token":
			if r.Form.Get("refresh_token") != "refresh-1" || r.Form.Get("client_id") != "client-1" {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]any{"error": "invalid_grant"})
				return
			}
			f.refreshes++
			f.issue(w, "access-r"+string(rune('0'+f.refreshes)), "")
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
