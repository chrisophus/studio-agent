This repository is studio-agent, the agent you are running as. Read README.md and docs/design.md
before changing how the loop, the transcript or the model clients behave.

- Tests run the real loop against `internal/fakellm`, a scripted stand-in for the model API. Add
  to them for every behaviour you change; they need no key.
- `gofmt` clean, `go vet ./...` clean and `go test -race ./...` passing before you finish. The
  studio runs the repository's git hooks as its checks (`.githooks/pre-commit`, `.githooks/pre-push`);
  run `.githooks/pre-push </dev/null` to check your work the same way.
- No new dependencies without a reason stated in the pull request.
- Update README.md and docs/design.md when behaviour or configuration changes.
- Pull requests here are reviewed by Redline; its findings come back as review comments to answer or fix.
- Review rule: when a pull request leaves a code path on a skip or exemption list (a test's skip map, a lint
  exclusion), the reviewer must ask for a test that exercises that path under the property the list protects.
- When a doc states a refusal or invariant (for example, that another agent refuses a session a live agent
  holds), grep every caller of the underlying function, including CLI entry points (`cmd/`), before you
  change it, and enforce the rule in the shared function rather than in one caller. Outside `internal/agent`,
  open a session to write with `agent.LoadForWrite`; `agent.Load` is for read-only callers named in
  `internal/agent/load_guard_test.go` with a reason.
