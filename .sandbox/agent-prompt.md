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
- When a doc states a refusal or invariant (for example, that another agent refuses a session a live agent
  holds), grep every caller of the underlying function, including CLI entry points (`cmd/`), before you
  change it, and enforce the rule in the shared function rather than in one caller. Outside `internal/agent`,
  open a session to write with `agent.LoadForWrite`; `agent.Load` is for read-only callers named in
  `internal/agent/load_guard_test.go` with a reason.
- When a change preserves or reads foreign-encoded bytes (a transcript another program edited), list in the pull
  request every byte comparison, hash and map key on that data, and say for each whether it is canonical
  (`canonicalJSON`) or raw on purpose.
- JSON content that is compared, hashed or marked for identity must go through `canonicalJSON`
  (internal/agent/samejson.go) first: Python writes `\u00e9` for `é` and keeps `<`, where Go keeps `é` and
  writes `\u003c` for `<`. Raw bytes are right on purpose for what is sent to the model (`printOf`, `fingerprint`).
  Test code that reads a rewritten transcript through `pythonDump` (internal/agent/pydump_test.go).
- Review rule: do not merge a pull request while its review is still running or has open findings, unless a
  waiver is recorded on the pull request.
- Web client (`cmd/studio-agent-web/web`): a control that acts on a session shows only when the shown session
  (`client.shown`) is the one it acts on; header controls act on main (`client.sid`). Exercise every header control in
  both the main and a side-thread view (`/fork`, then the fork's chip). Measure a tap area by counting
  its hit height at 390x844: at the control's horizontal middle, step down one pixel at a time from 10 px above
  its box to 10 px below it and count the points where `document.elementFromPoint` returns the control (or a
  child); the count is at least 32 (a clipped box fails it). Also compare the
  header's height with its value before the change. The pull request states what was measured.
  `cmd/studio-agent-web/testdata/header.test.js` is the model for such a test.
- When you add a studio-agent subcommand or helper kind, run it outside a session (no `STUDIO_AGENT_SOCKET`)
  and add or update a test that asserts the message it gives there. A session-only kind goes in
  `agent.SessionOnlyKinds`; `TestEveryHelperKindIsKnown` (cmd/studio-agent/helper_kinds_test.go) fails for a
  kind `main.go` sends that is in neither that list nor its sessionless list.
