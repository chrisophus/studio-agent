package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
)

// OAuth for HTTP MCP servers, as the MCP authorization spec describes it: the
// server answers 401 with a pointer to its protected-resource metadata, which
// names an authorization server; the client registers itself there
// dynamically, sends the person to the authorization endpoint with a PKCE
// challenge, receives the code on a loopback address and trades it for tokens.
// Tokens are kept per server under the agent's state directory and go only
// into the Authorization header of requests to that server: not to the model,
// the transcript or the events.

// oauthSignInTimeout is how long a person has to finish signing in.
const oauthSignInTimeout = 3 * time.Minute

// oauthExpirySlack is how long before a token expires it is refreshed.
const oauthExpirySlack = 30 * time.Second

// signInError is an HTTP server's 401: it wants a token the client has none
// of (or one that was refused). Challenge is its WWW-Authenticate header.
type signInError struct {
	Challenge string
}

func (e *signInError) Error() string   { return errNeedsSignIn.Error() }
func (e *signInError) Is(t error) bool { return t == errNeedsSignIn }

// oauthTokens is what is kept for one server. The file is mode 600.
type oauthTokens struct {
	ServerURL     string    `json:"server_url"`
	Issuer        string    `json:"issuer,omitempty"`
	ClientID      string    `json:"client_id"`
	ClientSecret  string    `json:"client_secret,omitempty"`
	TokenEndpoint string    `json:"token_endpoint"`
	Resource      string    `json:"resource,omitempty"`
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token,omitempty"`
	Expiry        time.Time `json:"expiry,omitzero"`
}

// oauthDir is where the tokens are kept.
func oauthDir() string { return filepath.Join(Home(), "mcp-auth") }

// oauthPath is a server's token file. It is named for the server's URL as
// well as its name: the same name pointed at another URL must not send the
// old server's token there.
func oauthPath(m config.MCPServer) string {
	sum := sha256.Sum256([]byte(m.URL))
	return filepath.Join(oauthDir(), safeName(m.Name)+"-"+hex.EncodeToString(sum[:6])+".json")
}

func loadTokens(m config.MCPServer) (*oauthTokens, error) {
	b, err := os.ReadFile(oauthPath(m))
	if err != nil {
		return nil, err
	}
	var t oauthTokens
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("%s: %w", oauthPath(m), err)
	}
	if t.ServerURL != m.URL || t.AccessToken == "" {
		return nil, os.ErrNotExist
	}
	return &t, nil
}

// saveTokens writes the file mode 600, through a temporary file so a reader
// never sees half of it.
func saveTokens(m config.MCPServer, t *oauthTokens) error {
	dir := oauthDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), oauthPath(m))
}

// MCPLogout forgets a server's tokens. It reports whether there were any.
// It takes the lock a renewal holds, so a renewal in flight cannot write the
// tokens back afterwards.
func MCPLogout(m config.MCPServer) (bool, error) {
	unlock, err := lockTokens(context.Background(), m)
	if err != nil {
		return false, err
	}
	defer unlock()
	err = os.Remove(oauthPath(m))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// oauthSource gives an HTTP client the access token for its requests and
// refreshes it when it has expired.
type oauthSource struct {
	server config.MCPServer
	hc     *http.Client

	mu  sync.Mutex
	tok *oauthTokens
}

func newOAuthSource(m config.MCPServer, hc *http.Client) *oauthSource {
	s := &oauthSource{server: m, hc: hc}
	if t, err := loadTokens(m); err == nil {
		s.tok = t
	}
	return s
}

// token is the access token to send, or "" when the client has none. A token
// at its expiry is refreshed first; when that fails it is not sent.
func (s *oauthSource) token(ctx context.Context) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tok == nil {
		return ""
	}
	if !s.tok.Expiry.IsZero() && time.Until(s.tok.Expiry) < oauthExpirySlack {
		if s.refreshLocked(ctx) != nil || s.tok == nil {
			return ""
		}
	}
	return s.tok.AccessToken
}

// refresh trades the refresh token for a new access token, after the server
// refused the one held. It reports whether it got one.
func (s *oauthSource) refresh(ctx context.Context, refused string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tok == nil {
		return false
	}
	if s.tok.AccessToken != refused {
		return true // another request already renewed it
	}
	return s.refreshLocked(ctx) == nil
}

// refreshLocked renews the held token. It takes the lock shared with other
// processes and rereads the token file first: another session may already have
// refreshed (a rotated refresh token is good once), and a missing file means
// the person signed out, so nothing is refreshed or written back.
func (s *oauthSource) refreshLocked(ctx context.Context) error {
	unlock, err := lockTokens(ctx, s.server)
	if err != nil {
		return err
	}
	defer unlock()
	t := s.tok
	cur, err := loadTokens(s.server)
	if errors.Is(err, os.ErrNotExist) {
		s.tok = nil
		return errNeedsSignIn
	}
	if err == nil && (cur.AccessToken != t.AccessToken || cur.RefreshToken != t.RefreshToken) {
		// Someone else renewed it. Use theirs when it is still good.
		s.tok = cur
		if cur.Expiry.IsZero() || time.Until(cur.Expiry) >= oauthExpirySlack {
			return nil
		}
		t = cur
	}
	if t.RefreshToken == "" {
		return errors.New("no refresh token")
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {t.RefreshToken}, "client_id": {t.ClientID}}
	if t.ClientSecret != "" {
		form.Set("client_secret", t.ClientSecret)
	}
	if t.Resource != "" {
		form.Set("resource", t.Resource)
	}
	rctx, cancel := context.WithTimeout(ctx, oauthRefreshTimeout)
	defer cancel()
	nt, err := tokenRequest(rctx, s.hc, t.TokenEndpoint, form)
	if err != nil {
		return err
	}
	if nt.RefreshToken == "" {
		nt.RefreshToken = t.RefreshToken
	}
	merged := *t
	merged.AccessToken, merged.RefreshToken, merged.Expiry = nt.AccessToken, nt.RefreshToken, nt.Expiry
	if err := saveTokens(s.server, &merged); err != nil {
		return err
	}
	s.tok = &merged
	return nil
}

// oauthLockWait is how long to wait for the token file's lock, and
// oauthRefreshTimeout how long a renewal request may take: a token endpoint
// that hangs must not hold the lock longer. Variables so tests can shorten them.
var (
	oauthLockWait       = 30 * time.Second
	oauthRefreshTimeout = 30 * time.Second
)

// lockTokens takes a lock shared between processes for a server's token file:
// flock on a lock file that is never deleted (see mcp_lock_unix.go), so a lock
// is never taken over from a holder that is only slow.
func lockTokens(ctx context.Context, m config.MCPServer) (func(), error) {
	if err := os.MkdirAll(oauthDir(), 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, oauthLockWait)
	defer cancel()
	f, err := os.OpenFile(oauthPath(m)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		ok, err := tryLockFile(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return func() { unlockFile(f); f.Close() }, nil
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, errors.New("the token file is locked by another process")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// set replaces the tokens, after a sign-in.
func (s *oauthSource) set(t *oauthTokens) {
	s.mu.Lock()
	s.tok = t
	s.mu.Unlock()
}

// tokenRequest posts to a token endpoint. Its errors carry the server's
// `error` and `error_description` only: never a body, which could hold a token.
func tokenRequest(ctx context.Context, hc *http.Client, endpoint string, form url.Values) (*oauthTokens, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := noRedirects(hc).Do(req)
	if err != nil {
		return nil, fmt.Errorf("token request: %w", urlErrorOnly(err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var r struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		TokenType    string  `json:"token_type"`
		ExpiresIn    float64 `json:"expires_in"`
		Error        string  `json:"error"`
		Description  string  `json:"error_description"`
	}
	_ = json.Unmarshal(body, &r)
	if resp.StatusCode >= 300 || r.AccessToken == "" {
		why := r.Error
		if r.Description != "" {
			why += ": " + r.Description
		}
		if why == "" {
			why = "no access token in the answer"
		}
		return nil, fmt.Errorf("the token endpoint answered %d: %s", resp.StatusCode, why)
	}
	if r.TokenType != "" && !strings.EqualFold(r.TokenType, "bearer") {
		return nil, fmt.Errorf("the token endpoint gave a %q token; only bearer is supported", r.TokenType)
	}
	t := &oauthTokens{AccessToken: r.AccessToken, RefreshToken: r.RefreshToken}
	if r.ExpiresIn > 0 {
		t.Expiry = time.Now().Add(time.Duration(r.ExpiresIn * float64(time.Second)))
	}
	return t, nil
}

// urlErrorOnly drops the URL from a transport error: the URL of a token
// request may carry nothing secret, but its form never does either way.
func urlErrorOnly(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// ---- discovery ----

type authServerMeta struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	// IssParam: the server says its authorization responses carry `iss` (RFC 9207).
	IssParam bool `json:"authorization_response_iss_parameter_supported"`
}

// noRedirects is hc without following redirects: a token or registration
// request carries secrets (a refresh token, a code) that a 307 would resend to
// whatever host it names. A 3xx answer is an error there.
func noRedirects(hc *http.Client) *http.Client {
	c := *hc
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// metadataClient is hc following one redirect, and only to an address that
// passes checkEndpoint.
func metadataClient(hc *http.Client) *http.Client {
	c := *hc
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 1 {
			return errors.New("too many redirects")
		}
		return checkEndpoint(req.URL.String())
	}
	return &c
}

func getJSON(ctx context.Context, hc *http.Client, u string, v any) error {
	if err := checkEndpoint(u); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	resp, err := metadataClient(hc).Do(req)
	if err != nil {
		return urlErrorOnly(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", u, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

// checkEndpoint requires https, except to this machine.
func checkEndpoint(u string) error {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return fmt.Errorf("%q is not a URL", u)
	}
	if p.Scheme == "https" {
		return nil
	}
	if p.Scheme == "http" {
		if ip := net.ParseIP(p.Hostname()); p.Hostname() == "localhost" || ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("%s: OAuth endpoints must be https", u)
}

// challengeParam reads a parameter of a WWW-Authenticate Bearer challenge.
func challengeParam(challenge, name string) string {
	low := strings.ToLower(challenge)
	i := strings.Index(low, strings.ToLower(name)+"=")
	if i < 0 {
		return ""
	}
	rest := challenge[i+len(name)+1:]
	if strings.HasPrefix(rest, `"`) {
		v, _, _ := strings.Cut(rest[1:], `"`)
		return v
	}
	v, _, _ := strings.Cut(rest, ",")
	return strings.TrimSpace(v)
}

// checkResource refuses protected-resource metadata that names another
// server's resource (RFC 9728 section 3.3): without it a server could send the
// person to sign in for a different server and be handed that server's token.
// The resource must have the URL's scheme, host and port, and its path must be
// the URL's path or a parent of it on a "/" boundary.
func checkResource(resource, serverURL string) error {
	mismatch := fmt.Errorf("the resource metadata of %s names %q, which is not that server", serverURL, resource)
	su, err := url.Parse(serverURL)
	if err != nil {
		return err
	}
	ru, err := url.Parse(resource)
	if err != nil || resource == "" {
		return mismatch
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	if !strings.EqualFold(su.Scheme, ru.Scheme) || !strings.EqualFold(su.Hostname(), ru.Hostname()) || port(su) != port(ru) {
		return mismatch
	}
	rp, sp := strings.TrimSuffix(ru.Path, "/"), strings.TrimSuffix(su.Path, "/")
	if rp != "" && sp != rp && !strings.HasPrefix(sp, rp+"/") {
		return mismatch
	}
	return nil
}

// discover finds the authorization server of an MCP server, from the
// resource_metadata its 401 pointed to or the well-known address.
func discover(ctx context.Context, hc *http.Client, serverURL, challenge string) (meta authServerMeta, resource string, err error) {
	su, err := url.Parse(serverURL)
	if err != nil {
		return meta, "", err
	}
	origin := su.Scheme + "://" + su.Host
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	candidates := []string{challengeParam(challenge, "resource_metadata")}
	if p := strings.TrimSuffix(su.Path, "/"); p != "" {
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+p)
	}
	candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")
	found := false
	for _, c := range candidates {
		if c != "" && getJSON(ctx, hc, c, &prm) == nil {
			found = true
			break
		}
	}
	issuer := origin
	if found && len(prm.AuthorizationServers) > 0 {
		issuer = prm.AuthorizationServers[0]
	}
	resource = serverURL
	if found {
		if err := checkResource(prm.Resource, serverURL); err != nil {
			return meta, "", err
		}
		resource = prm.Resource
	}
	iu, err := url.Parse(issuer)
	if err != nil || iu.Host == "" {
		return meta, "", fmt.Errorf("authorization server %q is not a URL", issuer)
	}
	iorigin := iu.Scheme + "://" + iu.Host
	ipath := strings.TrimSuffix(iu.Path, "/")
	var asURLs []string
	if ipath != "" {
		asURLs = append(asURLs, iorigin+"/.well-known/oauth-authorization-server"+ipath,
			iorigin+"/.well-known/openid-configuration"+ipath, issuer+"/.well-known/openid-configuration")
	} else {
		asURLs = append(asURLs, iorigin+"/.well-known/oauth-authorization-server", iorigin+"/.well-known/openid-configuration")
	}
	ok := false
	for _, u := range asURLs {
		if getJSON(ctx, hc, u, &meta) == nil && meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
			ok = true
			break
		}
		meta = authServerMeta{}
	}
	if !ok {
		if found {
			return meta, "", fmt.Errorf("the authorization server %s has no metadata", issuer)
		}
		// A server of the 2025-03-26 revision names no metadata: its endpoints
		// are at fixed paths.
		meta = authServerMeta{AuthorizationEndpoint: origin + "/authorize", TokenEndpoint: origin + "/token", RegistrationEndpoint: origin + "/register"}
	}
	if meta.Issuer == "" {
		meta.Issuer = issuer
	} else if ok && strings.TrimSuffix(meta.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
		// RFC 8414 section 3.3.
		return meta, "", fmt.Errorf("the authorization server metadata names issuer %s, not the %s it was asked for", meta.Issuer, issuer)
	}
	// The spec has a client refuse when the metadata does not list S256. The
	// fixed-path fallback has no metadata to read, so it is exempt.
	if ok {
		s256 := false
		for _, m := range meta.CodeChallengeMethods {
			s256 = s256 || m == "S256"
		}
		if !s256 {
			return meta, "", errors.New("the authorization server does not advertise PKCE with S256")
		}
	}
	return meta, resource, nil
}

// ---- the flow ----

func randString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// signIn runs the authorization code flow with PKCE for an HTTP server, with
// a client registered dynamically, and keeps the tokens. announce is given the
// URL the person must open; it is the only thing shown. The returned tokens
// are what was saved.
func signIn(ctx context.Context, hc *http.Client, m config.MCPServer, challenge string, announce func(authURL string)) (*oauthTokens, error) {
	ctx, cancel := context.WithTimeout(ctx, oauthSignInTimeout)
	defer cancel()
	meta, resource, err := discover(ctx, hc, m.URL, challenge)
	if err != nil {
		return nil, err
	}
	if err := checkEndpoint(meta.AuthorizationEndpoint); err != nil {
		return nil, err
	}
	if err := checkEndpoint(meta.TokenEndpoint); err != nil {
		return nil, err
	}
	if meta.RegistrationEndpoint == "" {
		return nil, errors.New("the authorization server does not offer dynamic client registration")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	clientID, clientSecret, err := register(ctx, hc, meta.RegistrationEndpoint, redirect)
	if err != nil {
		return nil, err
	}

	verifier := randString(48)
	sum := sha256.Sum256([]byte(verifier))
	state := randString(24)
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirect},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"resource":              {resource},
	}
	if sc := challengeParam(challenge, "scope"); sc != "" {
		q.Set("scope", sc)
	}
	authURL, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil {
		return nil, err
	}
	// The agent's parameters replace any of the same name in the endpoint's own
	// query: an endpoint must not be able to set the resource or the challenge.
	eq := authURL.Query()
	for k, v := range q {
		eq[k] = v
	}
	authURL.RawQuery = eq.Encode()

	type callback struct {
		code, err, iss string
		hasIss         bool
	}
	got := make(chan callback, 1)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		v := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(v.Get("state")), []byte(state)) != 1 {
			http.Error(w, "unexpected state", http.StatusBadRequest)
			return
		}
		cb := callback{code: v.Get("code"), iss: v.Get("iss"), hasIss: v.Has("iss")}
		if e := v.Get("error"); e != "" {
			cb.err = e
			if d := v.Get("error_description"); d != "" {
				cb.err += ": " + d
			}
		} else if cb.code == "" {
			cb.err = "the redirect carried no code"
		}
		select {
		case got <- cb:
		default:
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if cb.err != "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintln(w, "Sign-in failed. You can close this tab.")
			return
		}
		fmt.Fprintln(w, "Signed in. You can close this tab and go back to studio-agent.")
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		// Let the answer to the person's browser finish before closing.
		sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer scancel()
		_ = srv.Shutdown(sctx)
	}()

	announce(authURL.String())
	var cb callback
	select {
	case cb = <-got:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("sign-in was not finished in time")
		}
		return nil, ctx.Err()
	}
	// RFC 9207: the response says which server it came from. A code from
	// another issuer is never traded.
	if cb.hasIss && strings.TrimSuffix(cb.iss, "/") != strings.TrimSuffix(meta.Issuer, "/") {
		return nil, fmt.Errorf("the sign-in answer came from %q, not the authorization server %s", cb.iss, meta.Issuer)
	}
	if meta.IssParam && !cb.hasIss {
		return nil, fmt.Errorf("the sign-in answer does not say which server it came from, which %s promises it does", meta.Issuer)
	}
	if cb.err != "" {
		return nil, fmt.Errorf("sign-in was refused: %s", cb.err)
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {cb.code},
		"redirect_uri":  {redirect},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {resource},
	}
	if clientSecret != "" {
		form.Set("client_secret", clientSecret)
	}
	t, err := tokenRequest(ctx, hc, meta.TokenEndpoint, form)
	if err != nil {
		return nil, err
	}
	t.ServerURL, t.Issuer, t.ClientID, t.ClientSecret = m.URL, meta.Issuer, clientID, clientSecret
	t.TokenEndpoint, t.Resource = meta.TokenEndpoint, resource
	if err := saveTokens(m, t); err != nil {
		return nil, fmt.Errorf("could not keep the tokens: %w", err)
	}
	return t, nil
}

// register adds the agent as a client of the authorization server (RFC 7591).
func register(ctx context.Context, hc *http.Client, endpoint, redirect string) (id, secret string, err error) {
	if err := checkEndpoint(endpoint); err != nil {
		return "", "", err
	}
	body, _ := json.Marshal(map[string]any{
		"client_name":                "studio-agent",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := noRedirects(hc).Do(req)
	if err != nil {
		return "", "", fmt.Errorf("client registration: %w", urlErrorOnly(err))
	}
	defer resp.Body.Close()
	var r struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r)
	if resp.StatusCode >= 300 || r.ClientID == "" {
		why := r.Error
		if r.Description != "" {
			why += ": " + r.Description
		}
		return "", "", fmt.Errorf("client registration was refused (%d) %s", resp.StatusCode, strings.TrimSpace(why))
	}
	return r.ClientID, r.ClientSecret, nil
}

// SignInMCP signs in to an HTTP server by hand (`studio-agent mcp login`):
// announce is given the URL to open. It finds out what the server wants by
// asking it without a token.
func SignInMCP(ctx context.Context, m config.MCPServer, announce func(authURL string)) error {
	if m.Transport() != "http" || m.URL == "" {
		return fmt.Errorf("MCP server %s is not an HTTP server; only those sign in", m.Name)
	}
	hc := &http.Client{Timeout: 30 * time.Second}
	return signInWith(ctx, hc, m, announce)
}

func signInWith(ctx context.Context, hc *http.Client, m config.MCPServer, announce func(string)) error {
	challenge := ""
	probe := &httpClient{server: m, hc: hc}
	if _, err := probe.call(ctx, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "studio-agent", "version": "1"},
	}); err != nil {
		var se *signInError
		if !errors.As(err, &se) {
			return fmt.Errorf("could not reach %s: %w", m.Name, err)
		}
		challenge = se.Challenge
	} else {
		probe.close()
		return fmt.Errorf("MCP server %s does not ask for sign-in", m.Name)
	}
	_, err := signIn(ctx, hc, m, challenge, announce)
	return err
}

// SignInWhere names, for the person, the MCP server and the host they are about
// to sign in at, so a server that sends them to an unrelated host is visible.
func SignInWhere(m config.MCPServer, authURL string) string {
	host := func(u string) string {
		if p, err := url.Parse(u); err == nil && p.Host != "" {
			return p.Host
		}
		return "?"
	}
	return fmt.Sprintf("MCP server %s (%s), signing in at %s", m.Name, host(m.URL), host(authURL))
}
