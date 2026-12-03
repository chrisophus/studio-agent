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
