package decide

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chrisophus/studio-agent/internal/config"
)

func TestAskPaths(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if path == "/relay/systemone" || path == "/v1/systemone" {
			w.Write([]byte(`{"answers":{"q":{"noul":0.7}}}`))
			return
		}
		w.Write([]byte(`{"answers":[{"name":"q","probability":0.7}]}`))
	}))
	defer srv.Close()
	for _, c := range []struct{ api, url, want string }{
		{"", srv.URL, "/v1/decisions"},
		{"systemone", srv.URL, "/v1/systemone"},
		{"", srv.URL + "/relay/decisions", "/relay/decisions"},
		{"", srv.URL + "/relay/systemone", "/relay/systemone"},
		{"systemone", srv.URL + "/relay/systemone", "/relay/systemone"},
	} {
		path = ""
		p, _, err := Ask(context.Background(), config.Decision{API: c.api, URL: c.url, Model: "m"}, "x", []Question{{Name: "q", Ask: "?"}})
		if err != nil || path != c.want || p["q"] != 0.7 {
			t.Errorf("%+v: path %q p %v err %v", c, path, p, err)
		}
	}
}

// A person who signs in with ANTHROPIC_AUTH_TOKEN has no ANTHROPIC_API_KEY.
// The tiers fall back to the token (sent as a bearer token); the decision
// model, whose key_env names ANTHROPIC_API_KEY, must too, or its calls fail
// with "not set" and every command runs unchecked.
func TestKeyFallsBackToTheAuthToken(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("authorization")
		w.Write([]byte(`{"answers":[{"name":"q","probability":0.7}]}`))
	}))
	defer srv.Close()
	ask := func(keyEnv string) error {
		auth = ""
		_, _, err := Ask(context.Background(), config.Decision{URL: srv.URL, Model: "m", KeyEnv: keyEnv}, "x", []Question{{Name: "q", Ask: "?"}})
		return err
	}

	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "tok")
	if err := ask("ANTHROPIC_API_KEY"); err != nil || auth != "Bearer tok" {
		t.Errorf("with only the token set: err %v, authorization %q, want Bearer tok", err, auth)
	}

	t.Setenv("ANTHROPIC_API_KEY", "key")
	if err := ask("ANTHROPIC_API_KEY"); err != nil || auth != "Bearer key" {
		t.Errorf("with both set the key wins: err %v, authorization %q", err, auth)
	}

	// Another variable is not rewritten to the token.
	t.Setenv("OTHER_KEY", "")
	if err := ask("OTHER_KEY"); err == nil {
		t.Error("an unset OTHER_KEY fell back to the token")
	}

	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	if err := ask("ANTHROPIC_API_KEY"); err == nil {
		t.Error("no key and no token: want an error")
	}
}
