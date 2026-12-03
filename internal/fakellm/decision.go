package fakellm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Decisions is a decision model speaking the "decisions" API
// (POST /v1/decisions) that answers each question by name from a fixed table.
type Decisions struct {
	mu sync.Mutex
	// P is the probability given to each question name; others get 0. Each
	// request reports 1000 input tokens.
	P map[string]float64
	// byInput answers a request whose input matches a key from that key's
	// table instead of P.
	byInput map[string]map[string]float64
	status  int
	tokens  int64
	inputs  []string
	names   [][]string
	srv     *httptest.Server
}

// NewDecisions starts a fake decision model.
func NewDecisions(t *testing.T, p map[string]float64) *Decisions {
	d := StartDecisions(p)
	t.Cleanup(d.Close)
	return d
}

// StartDecisions starts a fake decision model outside a test, for a program
// that needs no key (bench/checks -fake). Close stops it.
func StartDecisions(p map[string]float64) *Decisions {
	d := &Decisions{P: p, tokens: 1000}
	d.srv = httptest.NewServer(http.HandlerFunc(d.serve))
	return d
}

// ByInput scripts the answers per input text: a request whose input is a
// key of byInput is answered from that key's table (names it leaves out get
// 0), any other from P.
func (d *Decisions) ByInput(byInput map[string]map[string]float64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.byInput = byInput
}

// Close stops the fake decision model.
func (d *Decisions) Close() { d.srv.Close() }

func (d *Decisions) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Input     string `json:"input"`
		Questions []struct {
			Name string `json:"name"`
		} `json:"questions"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &req)
	d.mu.Lock()
	defer d.mu.Unlock()
	var names []string
	answers := []map[string]any{}
	p := d.P
	if byInput, ok := d.byInput[req.Input]; ok {
		p = byInput
	}
	for _, q := range req.Questions {
		names = append(names, q.Name)
		answers = append(answers, map[string]any{"type": "predicate", "name": q.Name, "probability": p[q.Name]})
	}
	d.inputs = append(d.inputs, req.Input)
	d.names = append(d.names, names)
	if r.URL.Path != "/v1/decisions" {
		http.Error(w, "not found", 404)
		return
	}
	if d.status != 0 {
		http.Error(w, `{"error":"scripted failure"}`, d.status)
		return
	}
	w.Header().Set("content-type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]any{"input_tokens": d.tokens}})
}

// Fail makes every later request fail with status.
func (d *Decisions) Fail(status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status = status
}

// URL is the fake API's base address.
func (d *Decisions) URL() string { return d.srv.URL }

// Calls returns the text each request asked about and its question names.
func (d *Decisions) Calls() (inputs []string, names [][]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.inputs...), append([][]string(nil), d.names...)
}
