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
  `<home>/agents/<pid>.sock`, and writes `agent.json {pid, socket}` into
  the session directory of every session it holds, main, forks and
  sub-agents alike, including ones opened later. The files and the socket
  are removed at exit. A stale `agent.json` (dead pid, or no socket file) is
  ignored and removed. The socket is never dialed to test it: a connection
  is an attach.
- Under `--sandbox` the socket is kept from the model's commands: whoever
  connects becomes the agent's client, and a read-only mount does not stop
  a connection. The box mounts an empty read-only tmpfs over `<home>/agents`
  (made 0700 if missing), for commands and jobs alike and always, not only
  once the agent has detached, since a job may outlive that. And because
  `agent.json` lies in the session directory, which the box mounts writable,
  a holder file is trusted only when its socket is exactly
  `<home>/agents/<pid>.sock`; any other path is stale and removed.
- Instead of a lock file, an agent refuses to load a session whose
  `agent.json` names another live agent ("held by an agent still running
  (pid N); attach to it"). That closes the hole of a kept agent and a new
  one both writing one session.
- `studio-agent attach <session> [acp flags]` is `acp` reached through the
  kept agent's socket when there is one (it passes bytes between
  stdin/stdout and the socket), and plain `acp` otherwise. The TUI starts
  `attach <id>` for `-resume <id>`, so it needs to know nothing of homes or
  sockets, and still owns a child process it can wait for.
- Keeping is per client. A client that attached and leaves without
  `detach` ends the agent, as quitting does today; one that sends `detach`
  again leaves it running again. The socket stays open from the first
  detach to exit.
- The server's `LoadSession` for a session it holds:
  - replays from memory (the session is the one in memory);
  - no longer refuses while busy: the session is marked waking, so the
    client hears `woken_turn {running: true}` after the replay, a prompt it
    sends steers the turn, and the turn's end sends `running: false`. The
    turn's `PromptResponse` goes to the client that started it, which is
    gone.
  - The sub-agent list is not re-sent: the client asks for it
    (`_studio-agent/subs`) as it does after any load.
- One client at a time. A second attach takes over: the old client gets a
  `_studio-agent/detached` notification ({"reason": "attached
  elsewhere"}), what it sends after that is not read, and its connection is
  closed. The TUI shows it once and does not report the agent as ended.
  A permission question open with the old client is asked again of the
  new one.
- `-list` marks live agents: `session/list` puts `_meta.agent {pid}` on a
  session held by one, and the TUI prints "(running, pid N)".
- Tests: detach mid-turn, dial the socket, load the session: the replay
  and `woken_turn` arrive, and the turn's end streams to the new client;
  then it leaves and the agent exits, with its socket and `agent.json`
  gone. A second attach takes over. A session another live agent holds is
  refused. `attach` reaches a kept agent in a real process, and is `acp`
  when there is none.

### Step 3: TUI and CLI

Built:

- The quit box has `k) keep it running`. It sends `detach`, waits for the
  reply, and quits. The TUI then lets go of the agent when the agent is its
  own child (plain `acp`); an `attach` bridge ends with its connection. On the
  way out it prints the session, the agent's pid, and the `-resume` and `stop`
  lines. `y` and `n` are unchanged.
- `studio-agent stop <session>` sends SIGTERM to the pid in `agent.json` and
  waits up to 30 s for it to exit. This changed from the plan, which had it
  dial the socket and call `_studio-agent/shutdown`. A connection there is an
  attach and would take the agent from a client attached to it, and SIGTERM
  already cancels the turns, stops the jobs and closes the sessions. No
  shutdown method was added.
- The TUI no longer drops the `woken_turn` notice that comes while a session
  loads, before its id is known. Without that fix, a TUI attached mid-turn did
  not count the turn as running.
- README ("Keeping the agent running", the TUI's quitting paragraph, the
  command list), design.md, and a line in `studio-agent about`.
- e2e test (`cmd/studio-agent-tui/keep_test.go`): `/quit` during a turn, then
  `k`. The turn finishes with no client attached, and a second program
  attached through the socket gets the replay and then the turn's reply.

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
