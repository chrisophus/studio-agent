package llm

import (
	"context"
	"encoding/json"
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
