# Plan: keep the agent running after the TUI quits, and reattach

Status: step 1 built (the PR that adds this plan); steps 2 and 3 to come,
one PR each.

## What the user sees

- Quit with work still running (a turn, sub-agents, forks at work, jobs;
  the box from #231) offers a third answer: `k) keep it running`. The TUI
  exits and prints `the agent keeps working; studio-agent-tui -resume <id>
  comes back to it`.
- `-resume <id>` of a session whose agent still runs attaches to that agent
  instead of starting a new one. The conversation is replayed as it is
  today. A turn still running shows as running, and its output streams from
  that point on. The forks and jobs are still there.
- `-list` marks sessions whose agent is running, with `(running, pid N)`.
- `studio-agent stop <session>` ends a kept agent the way quitting would.
- With nothing running, quit asks nothing and the agent ends as it does
  today. "Keep" is only offered, never the default.

## How (facts from the code as of 021121e)

- The TUI starts `studio-agent acp` as a child process, with ACP over
  stdin/stdout (`cmd/studio-agent-tui/main.go:74`). One agent process holds
  main, its forks and its sub-agents (`acpserver.server`), so the whole
  process is what stays.
- `Serve` closes every session when the connection ends
  (`server.go:65`). `promptContext` already runs a prompt on a context
  without the request's cancel, but cancels it on `s.conn.Done()`
  (`server.go:982`). That watch is what detaching turns off.
- The server uses the connection in ten places: `SessionUpdate` (5),
  `NotifyExtension` (2), `RequestPermission` (1), `Done` (2).
- Turns the client did not start already exist: a job waking the agent
  sends `_studio-agent/woken_turn {sessionId, running}`, and the TUI shows
  them (`client.go:89`, `model.go:514`). A turn that keeps running after the
  TUI leaves is reported the same way on reattach.
- Commands and jobs run in their own process groups (`Setpgid`), so they
  outlive the TUI as long as the agent does. No pid adoption is needed.

### Step 1: an agent that outlives its client (server only)

- The TUI starts the agent as before, in its own process group. Once the agent
  is detached it catches SIGHUP, so closing the terminal does not kill it. An
  agent that was not detached ends with its terminal, as it always did: a
  session of its own would leave it waiting for answers no one can give.
- Add `_studio-agent/detach`. On that request the server sets `detached`,
  moves its stderr to `<home>/agents/<pid>.log`, and starts listening (step 2).
  When stdin then ends, `Serve` does not close the sessions or cancel the
  prompts.
- Put `s.conn` behind a holder, `client()`, which is nil while detached:
  - `SessionUpdate` and `NotifyExtension` with no client are dropped. The
    session's own files already record the conversation.
  - `RequestPermission` with no client answers no ("no one is attached to
    ask"), and the model is told so. See decision 1 below.
  - `promptContext` cancels on the holder's "client gone and not detached".
- Lifetime: a detached agent exits once nothing runs (no turn, no sub-agent
  at work, no job) and no client has attached for 10 minutes, or after 24
  hours with no client. Either way it closes its sessions as `Serve` does
  today.
- Test (acpserver, over pipes): start a long turn, detach, close stdin. The
  turn finishes, its reply is in the session's files, and the process exits
  after the grace period (shortened in tests).

### Step 2: attaching again

- When detached, the agent listens on a Unix socket,
  `<state>/agents/<pid>.sock`, and writes `agent.json {pid, socket}` into
  the session directory of every session it holds, main and forks alike.
  The file is removed at exit. A lock file (`flock`) on each session dir
  stops two agents from holding one session. A stale `agent.json` (dead pid,
  or a socket that refuses) is ignored and removed.
- `-resume <id>`: if the session dir has a live `agent.json`, the TUI dials
  the socket instead of starting `acp`, then runs `Initialize` and
  `LoadSession` as usual.
- The server's `LoadSession` for a session it already holds:
  - replays from memory instead of reloading;
  - no longer refuses while busy; for each busy session it sends
    `woken_turn {running: true}`, then `running: false` at the end;
  - re-sends the sub-agent list.
  The holder now points at the new connection. Turns started by the old
  client finish as "woken" turns, so their `PromptResponse` goes nowhere.
- One client at a time. A second attach takes over, and the old client gets
  a `_studio-agent/detached` notification ("attached elsewhere") and shows
  it.
- `-list` reads `agent.json` to mark live agents.
- Test: detach mid-turn, dial the socket, load the session. The replay and
  `woken_turn` arrive, and the turn's end streams to the new client.

### Step 3: TUI and CLI

- The quit box adds `k) keep it running` (sends `detach`, waits for the
  reply, exits, and prints the resume line). `y` and `n` are unchanged.
- `studio-agent stop <session>`: dial the socket and call
  `_studio-agent/shutdown`, which cancels the turns, stops the jobs and
  closes the sessions.
- README "Quitting", design.md, and a note in `studio-agent about`.
- e2e test: quit with `k` during a turn, then `-resume`. The turn's reply
  arrives in the new TUI.

## Decisions

1. A permission question while no one is attached is refused, and the model
   is told no one was there to ask (`agent.ConfirmUnattended`). Refusing
   never hangs a turn.
2. A kept agent waits 10 minutes after its work is done for a reattach,
   which keeps forks and their prompt caches warm, then exits. It also exits
   24 hours after its client left, running or not.
3. Nothing tells you when a kept agent finishes, for now; `-list` (step 2)
   shows which are still running.

## Built in step 1

- `_studio-agent/detach` (`internal/acpserver/detach.go`) replies `{pid}`.
  The client then closes its pipes. The drain of replies at end of input no
  longer waits for a client that has gone, and the server's updates go
  through `client()`, nil once a kept agent's client has left.
- `studio-agent acp` sets `acpserver.OnDetach`: SIGPIPE and SIGHUP are
  caught (a write to the broken stdout returns EPIPE; the commands it starts
  keep the default), and stderr moves to `<home>/agents/<pid>.log`.
- The agent catches SIGHUP once detached; one that was not detached ends
  with its terminal. Nothing in the TUI sends `detach` yet (step 3).
- Checked by hand: an `acp` agent detached, its stdout and stderr closed,
  then a prompt: the agent, reparented to pid 1, ran the turn, wrote its
  reply to the session's transcript, and logged to the file.
