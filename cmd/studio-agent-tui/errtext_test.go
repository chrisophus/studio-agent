package main

import (
	"testing"

	acp "github.com/coder/acp-go-sdk"
)

// A spent usage limit shows as its opening sentence alone; other errors keep
// their whole message.
func TestErrTextUsageLimitIsTheSentence(t *testing.T) {
	msg := "The strong tier (m) has reached its usage limit with the provider, so requests are refused; access returns on 2027-01-01.\nmodel API returned 400: {...}"
	got := errText(acp.NewRequestError(-32603, msg, map[string]any{"errorClass": "usage_limit"}))
	if want := "The strong tier (m) has reached its usage limit with the provider, so requests are refused; access returns on 2027-01-01."; got != want {
		t.Errorf("errText = %q", got)
	}
	if got := errText(acp.NewRequestError(-32603, "a\nb", map[string]any{"errorClass": "rate_limit"})); got != "a\nb" {
		t.Errorf("errText = %q", got)
	}
}
