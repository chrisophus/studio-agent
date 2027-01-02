package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// anthropicUsageLimit is what Anthropic answers for a key over its usage limit.
const anthropicUsageLimit = `{"type":"error","error":{"type":"invalid_request_error","message":"You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC."}}`

func TestProviderAnswersAreClassified(t *testing.T) {
	Retries, RetryBase = 2, time.Millisecond
	cases := []struct {
		name   string
		status int
		body   string
		class  Class
		tries  int
		until  string
	}{
		{"anthropic usage limit", 400, anthropicUsageLimit, ClassUsageLimit, 1, "2027-01-01 at 00:00 UTC"},
		{"quota 429", 429, `{"error":{"type":"rate_limit_error","message":"Your billing limit is reached."}}`, ClassUsageLimit, 1, ""},
		{"insufficient_quota", 429, `{"error":{"message":"You exceeded your current quota, please check your plan.","type":"insufficient_quota","code":"insufficient_quota"}}`, ClassUsageLimit, 1, ""},
		{"rate limit", 429, `{"error":{"type":"rate_limit_error","message":"Rate limit reached for requests"}}`, ClassRateLimit, 3, ""},
		{"overloaded 529", 529, `{"error":{"type":"overloaded_error","message":"Overloaded"}}`, ClassOverloaded, 3, ""},
		{"overloaded 503", 503, `unavailable`, ClassOverloaded, 3, ""},
	}
	for _, api := range []string{"anthropic", "openai"} {
		for _, tc := range cases {
			t.Run(api+" "+tc.name, func(t *testing.T) {
				var n atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n.Add(1)
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()
				c, _ := New(Model{API: api, BaseURL: srv.URL, Model: "m-1", Tier: "strong"})
				_, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{})
				if err == nil {
					t.Fatal("no error")
				}
				if got := ClassOf(err); got != tc.class {
					t.Errorf("class = %q, want %q", got, tc.class)
				}
				if int(n.Load()) != tc.tries {
					t.Errorf("tries = %d, want %d", n.Load(), tc.tries)
				}
				if tc.class != ClassUsageLimit {
					if !strings.HasPrefix(err.Error(), "model API returned") {
						t.Errorf("message = %q", err)
					}
					return
				}
				want := "The strong tier (m-1) has reached its usage limit with the provider"
				if !strings.HasPrefix(err.Error(), want) {
					t.Errorf("message = %q, want it to start with %q", err, want)
				}
				if tc.until != "" && !strings.Contains(strings.SplitN(err.Error(), "\n", 2)[0], "access returns on "+tc.until+".") {
					t.Errorf("the sentence lacks the date: %q", err)
				}
				if tc.until == "" && !strings.Contains(err.Error(), "did not say when") {
					t.Errorf("message = %q", err)
				}
				if !strings.Contains(err.Error(), "model API returned") {
					t.Errorf("the raw answer is gone: %q", err)
				}
			})
		}
	}
}

// OpenRouter's 402 for a spent in-flight budget is told apart from a 402 for
// depleted credits, is not retried, and keeps the Retry-After hint.
func TestInFlightBudgetIsNotDepletedCredits(t *testing.T) {
	Retries, RetryBase = 2, time.Millisecond
	const inFlight = `{"error":{"code":402,"message":"Provider returned error","metadata":{"reason":"in_flight_budget_exhausted","raw":"RAW-PROVIDER-TEXT"}}}`
	const depleted = `{"error":{"code":402,"message":"Insufficient credits. Add more using https://openrouter.ai/settings/credits"}}`
	for _, api := range []string{"anthropic", "openai"} {
		for _, tc := range []struct {
			name, body string
			class      Class
		}{{"in flight", inFlight, ClassInFlightBudget}, {"depleted", depleted, ClassUsageLimit}} {
			t.Run(api+" "+tc.name, func(t *testing.T) {
				var n atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n.Add(1)
					w.Header().Set("Retry-After", "120")
					w.WriteHeader(402)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()
				c, _ := New(Model{API: api, BaseURL: srv.URL, Model: "m-1", Tier: "strong"})
				_, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{})
				if ClassOf(err) != tc.class || n.Load() != 1 {
					t.Fatalf("class = %q, tries = %d, err = %v", ClassOf(err), n.Load(), err)
				}
				var e *APIError
				if !errors.As(err, &e) || e.RetryAfter != 120 {
					t.Errorf("retry hint lost: %+v", e)
				}
				msg := err.Error()
				if tc.class == ClassInFlightBudget {
					if !strings.HasPrefix(msg, "The strong tier (m-1) refused the request") || !strings.Contains(msg, "retry in 120 seconds") ||
						strings.Contains(msg, "RAW-PROVIDER-TEXT") || strings.Contains(msg, "model API returned") || !strings.Contains(msg, "not an empty account balance") {
						t.Errorf("message = %q", msg)
					}
				} else if !strings.Contains(msg, "usage limit") || strings.Contains(msg, "in flight") {
					t.Errorf("message = %q", msg)
				}
			})
		}
	}
}

func TestRateLimitHonoursRetryAfter(t *testing.T) {
	Retries, RetryBase = 1, time.Millisecond
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("retry-after", "1")
		w.WriteHeader(429)
	}))
	defer srv.Close()
	c, _ := New(Model{API: "anthropic", BaseURL: srv.URL, Model: "m"})
	start := time.Now()
	_, err := c.Send(context.Background(), "", []json.RawMessage{c.UserMessage("hi", nil)}, false, Events{})
	if ClassOf(err) != ClassRateLimit || n.Load() != 2 || time.Since(start) < time.Second {
		t.Errorf("err = %v, tries = %d, after %v", err, n.Load(), time.Since(start))
	}
}
