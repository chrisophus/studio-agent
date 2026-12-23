// Package decide asks a decision model yes/no questions. A decision model
// answers with a probability instead of text, which makes it fast and cheap
// enough to ask often. Two APIs are spoken, as their providers and LLM
// proxies serve them:
//
//	decisions   OpenAI's Decisions API, POST /v1/decisions
//	systemone   TypeSafe's System One API, POST /v1/systemone
package decide

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/chrisophus/studio-agent/internal/config"
	"github.com/chrisophus/studio-agent/internal/llm"
)

// Question is one yes/no question. Name comes back with the answer.
type Question struct {
	Name string
	Ask  string
}

// Ask puts qs to the decision model about text. It returns each answered
// question's probability of yes and the input tokens charged.
// A text over the endpoint's input cap (see MaxInputTokens) is cut in the
// middle first, so a call is never refused for its size; callers that know
// which part matters size their text with Fit.
func Ask(ctx context.Context, d config.Decision, text string, qs []Question) (map[string]float64, int64, error) {
	text = capText(text, qs)
	api, url, err := d.Endpoint()
	if err != nil {
		return nil, 0, err
	}
	var body []byte
	if api == "systemone" {
		questions := map[string]any{}
		for _, q := range qs {
			questions[q.Name] = map[string]string{"type": "noul", "instructions": q.Ask}
		}
		body, _ = json.Marshal(map[string]any{"model": d.Model, "state": text, "questions": questions})
	} else {
		questions := []map[string]string{}
		for _, q := range qs {
			questions = append(questions, map[string]string{"type": "predicate", "name": q.Name, "instructions": q.Ask})
		}
		body, _ = json.Marshal(map[string]any{"model": d.Model, "input": text, "questions": questions})
	}
	key := ""
	if d.KeyEnv != "" {
		if key = os.Getenv(d.KeyEnv); key == "" && d.KeyEnv == config.AnthropicKeyEnv {
			// As the tiers do: someone signed in with a token has no key.
			key = os.Getenv(config.AnthropicTokenEnv)
		}
		if key == "" {
			return nil, 0, fmt.Errorf("%s is not set (the decision model's key)", d.KeyEnv)
		}
	}
	client := &http.Client{Timeout: 60 * time.Second}
	var last error
	for try := 0; try < 4; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case <-time.After(time.Second << (try - 1)):
			}
		}
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("content-type", "application/json")
		if key != "" {
			req.Header.Set("authorization", "Bearer "+key)
		}
		resp, err := client.Do(req)
		if err != nil {
			last = err
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode == 200 {
			return parse(api, data)
		}
		last = fmt.Errorf("%s answered %s: %.300s", url, resp.Status, data)
		if apiErr := llm.NewAPIError(resp.StatusCode, string(data), "The decision model ("+d.Model+")"); apiErr.Class() == llm.ClassUsageLimit {
			// Not worth another try.
			return nil, 0, apiErr
		}
		if resp.StatusCode != 429 && resp.StatusCode < 500 {
			break
		}
	}
	return nil, 0, last
}

type answer struct {
	Type        string   `json:"type"`
	Name        string   `json:"name"`
	Probability *float64 `json:"probability"`
	Noul        *float64 `json:"noul"`
}

func parse(api string, data []byte) (map[string]float64, int64, error) {
	var usage struct {
		Usage struct {
			InputTokens int64 `json:"input_tokens"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(data, &usage)
	out := map[string]float64{}
	if api == "systemone" {
		var r struct {
			Answers map[string]answer `json:"answers"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, 0, err
		}
		for name, a := range r.Answers {
			if a.Noul != nil {
				out[name] = *a.Noul
			}
		}
	} else {
		var r struct {
			Answers []answer `json:"answers"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, 0, err
		}
		for _, a := range r.Answers {
			if a.Probability != nil {
				out[a.Name] = *a.Probability
			}
		}
	}
	return out, usage.Usage.InputTokens, nil
}
