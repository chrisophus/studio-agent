package main

import (
	"strings"

	"github.com/chrisophus/studio-agent/internal/fakellm"
)

// The prompts the example sessions are made from, and what the preview's model
// answers to each. Any other prompt gets the default scene, so a message a
// person types in the page is answered too. Every command is fixed and runs in
// the toy project (.sandbox/preview/toy): it reads, or writes a file there.
const (
	promptLong    = "Add a test for the cart total and make it pass."
	promptPending = "Clear out the old export files."
	promptError   = "Run the strict check and fix what it reports."
	// A message that contains one of these (in any case) gets an API error
	// for an answer, to show how the page reports a failed turn: "api error" a
	// refusal, at once; "overloaded" the one Anthropic's API gives when busy,
	// which the agent tries again for about two minutes before it gives up.
	promptAPIError   = "api error"
	promptOverloaded = "overloaded"
)

// tokens makes a reply report a context of about n tokens, so the status line
// of a long chat shows a size.
func tokens(n int) *fakellm.Usage {
	return &fakellm.Usage{In: 400, CacheRead: n - 400, CacheWrite: 300, Out: 350}
}

var longScene = []fakellm.Step{
	{
		Text:     "I'll start by reading how the cart works and what the tests cover.",
		Commands: []string{"ls -la", "cat cart.sh", "cat prices.txt"},
		Usage:    tokens(6200),
	},
	{
		Thinking: "cart.sh sums prices.txt with awk, and test.sh only checks the empty cart. A test for a cart with items is missing; I need the real total first, from the data.",
		Text:     "The cart sums `prices.txt` and `test.sh` only covers the empty cart. Let me see where the total is printed and run what exists.",
		Commands: []string{"grep -n \"total\" cart.sh test.sh", "bash test.sh"},
		Usage:    tokens(9800),
	},
	{
		Text:     "Reading the whole of the test and the readme, and the report the tests print.",
		Commands: []string{"cat -n test.sh README.md", "bash report.sh"},
		Usage:    tokens(14500),
	},
	{
		Text: "The total of the sample cart is 31.40: 12.50 + 8.90 + 10.00. I'll add a test for it after the empty-cart one.",
		Commands: []string{`cat >> test.sh <<'EOT'

# the sample cart: three items
expect "the sample cart totals 31.40" "31.40" "$(bash cart.sh prices.txt)"
EOT`},
		Usage: tokens(21000),
	},
	{
		Text:     "Run it again, and look at what changed.",
		Commands: []string{"bash test.sh", "git diff --stat", "git status --short"},
		Usage:    tokens(23300),
	},
	{
		Thinking: "Everything passes and the diff is one file. Nothing else to do; I should say plainly what I did not check.",
		Text: "The cart total now has a test, and it passes.\n\n" +
			"- `test.sh` gains one case: the sample cart in `prices.txt` must total `31.40`.\n" +
			"- `cart.sh` is unchanged: it was right, the test was missing.\n\n" +
			"```sh\nbash test.sh\n```\n\n" +
			"I did not test a cart with a price that has more than two decimals; `cart.sh` rounds it, and I left that alone.",
		Usage: tokens(25800),
	},
}

var pendingScene = []fakellm.Step{
	{
		Text:     "The old exports are in `old-exports/`, and nothing else in the project reads them. I'll remove the folder.",
		Commands: []string{"rm -r old-exports"},
		Usage:    tokens(3100),
	},
	{
		Text:  "The folder `old-exports/` is gone.",
		Usage: tokens(3500),
	},
}

var errorScene = []fakellm.Step{
	{
		Text:     "I'll run the strict check first, and look for the report it names.",
		Commands: []string{"bash test.sh --strict", "cat missing-report.txt"},
		Usage:    tokens(4800),
	},
	{
		Text:     "Two things failed: the strict check wants a currency column, and the report it points to does not exist. Let me see where the check reads it.",
		Commands: []string{"grep -n \"currency\\|missing-report\" test.sh README.md", "ls reports"},
		Usage:    tokens(7600),
	},
	{
		Text: "I could not fix this: the strict check asks for a currency column that `prices.txt` does not have, and `reports/` does not exist.\n\n" +
			"Which currency should the prices be in? I would add the column and create the report once I know.",
		Usage: tokens(8100),
	},
}

var defaultScene = []fakellm.Step{
	{
		Text:     "This is a scripted reply: the preview's model has no key, and answers every message the same way. I'll list the project to show a command.",
		Commands: []string{"ls"},
	},
	{
		Text: "Done. That is the whole project, and nothing was changed.",
	},
}

var (
	apiError   = fakellm.Step{Status: 400, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"The preview's model was asked to fail: this is how a failed turn looks."}}`}
	overloaded = fakellm.Step{Status: 529, Body: `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`}
)

// reply is the preview's model: the scene of the prompt, at the step the
// command results so far have reached.
func reply(r fakellm.Request) fakellm.Step {
	switch p := strings.TrimSpace(r.Prompt); {
	case strings.Contains(strings.ToLower(p), promptAPIError):
		return apiError
	case strings.Contains(strings.ToLower(p), promptOverloaded):
		return overloaded
	case strings.HasPrefix(p, promptLong):
		return pick(longScene, r.Results)
	case strings.HasPrefix(p, promptPending):
		return pick(pendingScene, r.Results)
	case strings.HasPrefix(p, promptError):
		return pick(errorScene, r.Results)
	}
	return pick(defaultScene, r.Results)
}

// pick is the step of a scene that follows results command results: the one
// whose commands the results answer, else the last, which has none.
func pick(scene []fakellm.Step, results int) fakellm.Step {
	done := 0
	for _, st := range scene {
		if done == results {
			return st
		}
		done += len(st.Commands)
	}
	return scene[len(scene)-1]
}
