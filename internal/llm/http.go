package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// httpClient has no overall timeout: a streamed reply can run for many
// minutes. The request context bounds it.
var httpClient = &http.Client{}

// Retries is how many times a failed request is tried again. Tests set it to 0.
var Retries = 6

// RetryBase is the first wait between tries.
var RetryBase = 2 * time.Second

// who names the model for an error sentence.
func (m Model) who() string {
	switch {
	case m.Tier != "" && m.Model != "":
		return "The " + m.Tier + " tier (" + m.Model + ")"
	case m.Model != "":
		return "The model " + m.Model
	}
	return ""
}

// retryable says whether a status is worth another try. A usage limit is not,
// whatever its status: the caller checks the body (see APIError.Class).
func retryable(status int) bool {
	return status == 408 || status == 409 || status == 429 || status >= 500
}

// post sends body and hands the response to read. It retries rate limits,
// server errors and network errors, including ones that happen while read is
// consuming the stream.
func post(ctx context.Context, m Model, url string, body any, ev Events, read func(*http.Response, Events, *Usage) error) (lost Usage, _ error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return lost, err
	}
	if len(m.Extra) > 0 {
		var merged map[string]json.RawMessage
		if err := json.Unmarshal(payload, &merged); err != nil {
			return lost, err
		}
		for k, v := range m.Extra {
			merged[k] = v
		}
		if payload, err = json.Marshal(merged); err != nil {
			return lost, err
		}
	}
	key, err := m.Key()
	if err != nil {
		return lost, err
	}
	wait := RetryBase
	for try := 0; ; try++ {
		g := newGate(ev)
		var attempt Usage
		err := func() error {
			req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(payload))
			if err != nil {
				return err
			}
			req.Header.Set("content-type", "application/json")
			auth := m.Auth
			if auth == "" {
				auth = "bearer"
				if m.API == "" || m.API == "anthropic" {
					auth = "x-api-key"
				}
			}
			if key != "" {
				if auth == "x-api-key" {
					req.Header.Set("x-api-key", key)
				} else {
					req.Header.Set("authorization", "Bearer "+key)
				}
			}
			for k, v := range m.Headers {
				req.Header.Set(k, v)
			}
			resp, err := httpClient.Do(req)
			if err != nil {
				return &retryError{err: err}
			}
			defer resp.Body.Close()
			if resp.StatusCode < 200 || resp.StatusCode > 299 {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				apiErr := NewAPIError(resp.StatusCode, string(b), m.who())
				after, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("retry-after")))
				if after > 0 {
					apiErr.RetryAfter = after
				}
				if invalidHistory(apiErr.Body) {
					// The loop only treats a 400 as the API refusing the conversation.
					apiErr.Status = 400
				}
				if retryable(resp.StatusCode) && apiErr.Class() != ClassUsageLimit && !invalidHistory(apiErr.Body) {
					return &retryError{err: apiErr, after: time.Duration(after) * time.Second}
				}
				if key == "" && !m.hasAuthHeader() && (apiErr.Status == 401 || apiErr.Status == 403) {
					return noKeyError(m, apiErr)
				}
				return apiErr
			}
			if ev.FirstByte != nil {
				resp.Body = &firstByteReader{ReadCloser: resp.Body, first: ev.FirstByte}
			}
			return read(resp, g.events(Events{}), &attempt)
		}()
		shown := 0
		if err == nil {
			g.finish()
		} else {
			shown = g.abort()
		}
		var re *retryError
		if err == nil || !errors.As(err, &re) || ctx.Err() != nil {
			if err == nil {
				return lost, nil // a complete reply stands even if the context ended since
			}
			if ctx.Err() != nil {
				return lost, ctx.Err()
			}
			return lost, err
		}
		lost.Add(attempt)
		if try >= Retries {
			return lost, re.err
		}
		if shown > 0 && ev.Discard != nil {
			ev.Discard(shown)
		}
		if ev.Retry != nil {
			ev.Retry(re.err)
		}
		d := wait
		if re.after > d {
			d = re.after
		}
		if wait < time.Minute {
			wait *= 2
		}
		select {
		case <-ctx.Done():
			return lost, ctx.Err()
		case <-time.After(d):
		}
	}
}

// failedReply is the error of a reply that failed after the API accepted the
// request (an error event in the stream, a failed response). It is retried
// unless the message says the conversation itself is invalid: the same
// request would be refused the same way, so that becomes a 400 APIError,
// which the loop treats like the API's own refusal.
func failedReply(err error, msg string) error {
	if invalidHistory(msg) {
		return &APIError{Status: 400, Body: msg}
	}
	return &retryError{err: err}
}

// invalidHistory says whether an error message is the API refusing the
// conversation's tool-call pairing, which no retry can change.
func invalidHistory(msg string) bool {
	m := strings.ToLower(strings.ReplaceAll(msg, "`", ""))
	return strings.Contains(m, "no tool call found") ||
		strings.Contains(m, "no tool output found") ||
		strings.Contains(m, "tool_use ids were found without tool_result") ||
		strings.Contains(m, "tool_result block must have a corresponding tool_use") ||
		strings.Contains(m, "tool_call_id") && strings.Contains(m, "did not have response")
}

// retryError marks a failure worth trying again.
type retryError struct {
	err   error
	after time.Duration
}

func (e *retryError) Error() string { return e.err.Error() }
func (e *retryError) Unwrap() error { return e.err }

// firstByteReader calls first when the first byte has been read.
type firstByteReader struct {
	io.ReadCloser
	first func()
}

func (r *firstByteReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 && r.first != nil {
		r.first()
		r.first = nil
	}
	return n, err
}
