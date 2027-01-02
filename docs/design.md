# Design notes

Why the agent is shaped the way it is, how the studio drives it, and what it
makes possible on the studio's side.

## What the paper changes

"Freehand" (arXiv 2612.02442) compares a bare loop with the vendors' own
harnesses on five benchmarks. On frontier models the bare loop scored 5 points
higher at about half the cost. On mid-tier models (Claude Sonnet 5.5 among
them) the vendors' harnesses led by 5 to 7 points. The authors' reading: fixed
prompts, tool suites and compaction rules help a weaker model and hold a
stronger one back.

Three consequences for this agent:

- **The strong model owns the loop.** A router that hands the main loop to a
  mid-tier model gives up the paper's gain. `-tier auto` starts on medium, since
  one question about the task text does not predict the work (a 3,500-site
  package move scored as small), and moves to strong, once and never back, when
  the work shows trouble: one command failing three times, or a prompt passing
  60 model turns. Only a task the decision model finds plainly large or risky
  starts on strong.
- **Cheaper models are tools, not stages.** `ask`, `search`, `sub` and `decide` are
  commands on PATH. The strong model chooses when reading a log is worth
  cheap tokens. Nothing in the framework schedules them.
- **Guidance is evidence, not rules.** The status line reports cost and never
  says what to do. The one exception is a limit set by the driver: the
  line then counts down, and a single note asks the model to leave its work
  where the next turn can continue. The agent does not enforce the time limit; the
  driver cancels. The spend limit is the one the agent enforces itself, because
  only it knows what the next call may cost: it cuts `max_tokens` to what the
  rest pays for and ends the prompt when 4096 tokens no longer fit. The finish checks send the model back once with what was
  flagged and its probability, and say the check can be wrong. The requester never sees the exchange: a reply marked `CHECK-WRONG:` is only logged. A trim check, asked once per prompt when the context is large and the prompt cache is cold, reads the old part in windows under the decision input cap and adds a note when old command output looks spent; it is advice. A hand-off check (`auto_sub`, off by default), asked once per prompt after its second model call, reads the prompt so far and, when the rest looks like an exploration loop whose details will not be needed (CI watching, polling, log digging, history search, reading code to answer), suggests `studio-agent sub -tier cheap`; it starts nothing. The saving of a sub is the price gap between tiers, not the smaller context, so only the cheap tier is suggested; the 5-minute cache TTL stays. `sub_end` logs the sub's cost and an estimate of what it saved, and `stats -autosub` replays recorded sessions for cost and redo rate. The topic check for idle compaction is given the recent conversation, agent replies included, so a short follow-up to the last reply is not taken for a new topic.

The numbers in the paper are the authors' own, on task sets of 63 to 600, and
have not been reproduced here.

## Freedom and the sandbox

The studio's current agents are restricted in the agent: a tool list, allowed
paths, allowed command prefixes, a hook that refuses some commands, and a
prompt that forbids commits. This agent has none of that. It has a shell.

Outside a sandbox there is an optional gate, off by default (`"confirm":
"destructive"`, or `_meta.confirm` on `session/new`): a command on a short
built-in list, or one the decision model scores at or above
`decision.confirm_threshold` as destructive, is put to the ACP client with
`session/request_permission` before it runs, unless a second question to the decision model, which reads the
conversation and facts the program works out (the person's last messages,
what was printed, whether an `rm` target is scratch made in this session, what
kind of force push), says the person need not be asked (`not_asked`, under 0.7). It is a net, not a boundary: a
rejection, no answer or a client that cannot answer all mean the command does
not run, and a decision model that fails lets the command through (the built-in
list still applies). `job start` is gated the same way, and refused when
there is no one to ask. Every command the decision model scores leaves a
`confirm` event, flagged or not, with its `p`, so `studio-agent stats` can show
across sessions how the limit and the list behave; a refusal with no one to ask
is logged as `no_prompt`, a failed question to the client as `no_answer`, and a prompt cancelled mid-question as `cancelled`; none is counted in the reject rate. A list flag's event carries a short fixed `rule` (`rm -r`, `git push force`, ...) beside its `reason`, which names the command's own target; stats counts list flags by `rule`, or by `reason` for an event without one. A command that is not valid shell (the parser rejects it and `bash -n` does too) is not a destructive-command question: nobody is asked, it does not run, its result starts `[harness] This command was not run: it is not valid shell syntax` and a `syntax_error` event is logged. The same command is not a denial, and a denial is never worded as a syntax error. A command the parser rejects but `bash -n` accepts (or cannot check) is still put to the person as unparsable. The model gets one correction: a second command round in a row with only syntax errors ends the prompt (stop `syntax_error`), with the parse error named and a statement that nothing ran; any other round (a command that ran or was denied) resets the count. See "Using the agent outside a sandbox" in the README.

The boundary moves to where it runs. Under OpenShell the agent's process tree
sees only the worktree and its own state directory, and reaches only the
network the policy names: the model API or the LLM proxy, and whatever the
project's manifest adds. Model keys are swapped in by OpenShell's proxy, so
the sandbox holds a placeholder. Even that placeholder stays with the agent:
the commands the model runs get an environment without any configured key,
and reach the other models only through the agent, over a unix socket in the
session directory (see the README). Inside OpenShell the agent does not make
itself non-dumpable (the supervisor cannot inspect such a process and refuses
its sockets); the sandbox's own isolation is the protection there. The studio still makes the commit and the
push from outside, with a token the sandbox never sees, so the most a bad run
can do is put up a bad pull request.

Outside a studio there is no such boundary, so `--sandbox` makes one for the
commands alone: each is started through `bwrap` (see the README), which
mounts only an allowlist of system directories read-only and masks, inside
`/etc` and `/opt`, what other users could not read (walked once per process),
so the host's other files and the user's own key files are not there. The agent
process stays outside it, because it holds the keys and needs the network; the
helper sockets live in one directory (`<home>/helpers`, or for a path too long for a socket one private folder `<tmp>/sa-helpers-<uid>`, checked for owner and mode) that every box sees empty, as it does `agents/`, and only the session's own socket is bound back (left out when it is gone, so a missing file costs only the helpers), so another session's socket cannot be connected to and `ask`, `search`, `sub` and `decide` still
work. The setting is per process, so sub-agents and resumed sessions are boxed
too, and a session whose directory the sandbox refuses is not started. Commands
cannot steer the agent across turns: the state directory is read-only except
the session's own directory, whose `meta.json` (which holds the working
directory) is read-only again, and so is its `undo` directory (which says what
`/undo` writes, outside the box), so no session can be rewritten or made to name
another directory; every file the agent writes there (command and job logs, `meta.json`, `transcript.json`, `events.jsonl`, `ledger.jsonl`, `edits/`, saved images) goes through the helpers in `internal/agent/safefile.go`, which never follow a link, replace a file through a random `O_EXCL` temporary name, and refuse a directory, a link or a file with two names (a refused write is an error in the command's output, or a `write_error` event, and `TestSessionFilesGoThroughSafeFile` fails when a new writer or reader skips them); every read of those files goes through the same helpers (`openIn`, `readFileIn`: below the session directory with `os.Root`, no link in any part of the path, a regular file with one name only; a refused read of a job's log shows as an error in its output), except where the agent made the file itself and still has it open: a command's log is read through the handle it was created with, and a command moved to the background is tailed through that handle too; a fork copies the original's files the same way and leaves a link out; the git common directory is trusted only when it points back
at the worktree; the repository's git `config` and `hooks` are read-only (a config could name a program to run;
the undo store runs git with a git directory of its own in the session's `undo` directory, as `GIT_DIR`, with the repository's root as `GIT_WORK_TREE` and its objects as an alternate, so the repository's `config` is never read by those calls, and what it needs from the repository (root, index, objects, `HEAD`, `info/exclude`) it asks through `Session.GitCommand` or reads as a file (`TestUndoNeverReadsTheRepositoryConfiguration`). With `--sandbox` those files (`info/exclude`, `sharedindex.*`, `index`) are read in the box, since commands can write the git directory and leave a link there: the agent copies only what a command could read itself (a file the box cannot read counts as missing; for `index` the turn is not recorded) (`TestUndoDoesNotCopyWhatTheBoxCannotRead`);
its other git calls for diffs, checks and confirm facts go through `Session.GitCommand`, which runs them in
the session's box, and fails rather than run outside it when the box cannot be built;
`TestGitCallsUseTheHelper` fails for a new direct `git` call in `agent` or `acpserver`, and for a skipped file whose reason does not name an existing test that exercises it, such as `TestUndoInASha256Repository` for the undo store); a
`sub` request may name only a directory inside the session's working directory
or a `--sandbox-rw` directory; the box has no controlling terminal; and each
`--sandbox-hide` path (a file as an empty read-only file, a directory as an
empty tmpfs) is bound after every other mount so none can uncover it, with a
working directory inside one refused. The box is planned for each command as it starts, not once for a reply, and every directory between a writable directory and a mount inside it is a mount of its own (`dirsAbove`), so no command can rename it and have a later box hide, protect or open another path (`TestSandboxDirectoriesAboveProtectedPathsStay`, `TestSandboxWorktreePathCannotBeRedirected`). `bwrap` mounts by path, even when given an open fd, so it is not given the paths commands can write: `internal/boxmount` starts the agent's binary again in a user and mount namespace of its own, opens each path without following a link, builds the mounts by fd below a private tmpfs, and then becomes `bwrap`, which binds only from there. A path that has a link in it makes the command fail without running (`TestSandboxRefusesALinkedComponent`, `TestSandboxParallelSwapCannotRedirectAMount`). What the working directory and the skill folders lead to is settled when the session is created and kept in `meta.json` (`boxPaths`); resolving them for each command would follow links commands made (`TestSandboxDoesNotFollowLinksCommandsMake`). Outside home the box reads the whole
file system otherwise, so key files must be named.

What the sandbox needs:

- the `studio-agent` binary (one static file) and bash, git and the project's
  toolchain;
- `redline` and `tsrefactor` on PATH, or in the directory of
  the `studio-agent` binary, when the project uses them (commands run with
  that directory first on PATH, put back in front after the login shell's
  profile has run, so a host's own copies on the profile's path never win;
  the prompt lists only what they can run, one line each saying what the
  tool is for, in under 120 words with the `studio-agent` lines);
- nothing more for file edits: `studio-agent edit`, an exact-match replace,
  is part of the binary;
- a writable state directory, `STUDIO_AGENT_HOME`, kept with the slot so a
  later turn can load the session;
- a config file naming each tier's base URL (or the variable that holds it,
  `base_url_env`, so one file serves every slot of a relay) and key variable.

A client that is watching gets progress too, without the model seeing any of
it: a running command's output so far as `tool_call_update`s (whole text each
time, once a second at most), and a `usage_update` with the running cost after
each model call.

## How the studio drives it

The studio starts `studio-agent acp` once per turn, the way it runs
`claude -p`: `initialize`, `session/new` or `session/load`, `session/prompt`,
and the process ends with the turn. Sessions are on disk, so nothing stays
running between turns and a studio restart loses at most the turn in flight.

| The studio needs | ACP |
| --- | --- |
| its own instructions for the ticket | `systemPrompt`, mode append, on `session/new` |
| live progress | `session/update`: message chunks, thought chunks, `tool_call`; the calls of one reply run at the same time, so every `tool_call` start comes before their updates, and the updates come as each call ends |
| a past conversation, shown again | `session/load` replays it as `session/update` before answering; `session/resume` does not |
| stop | `session/cancel` |
| drop a turn | `session/fork` before the turn; carry on from the fork |
| spend | `usage` on the prompt response, `_meta.costUSD` (session) and `_meta.promptCostUSD` (this prompt); the same in the error's `data` when a prompt fails. `costUnknown: true` (and no `costUSD`) when a model has no price. `_meta.maxCostUSD` on a prompt, or `max_cost` in the config, bounds the prompt's spend (README, "The spend limit") |
| which build runs | `studio-agent version`; `agentInfo.version` and `_meta.commit`, `modified` in `initialize`; `commit` on `run -json`'s first event and the `prompt` start event |
| where a prompt's time went | `_meta.modelSeconds`, `commandSeconds`, `cacheReadShare`, `tier` and `checksFlagged` on the prompt response; per call, `events.jsonl` in the session and `studio-agent stats` |
| which ticket a session was for | `_meta.ticket`, `sandbox`, `project`, `repo`, `pullRequest`, `requester` on `session/new`, kept as `labels` in `meta.json` (strings up to 200 characters, no control characters) |
| which prompt mode a session runs | `mode` in `meta.json`: `task` (`run`, the default) or `interactive` (`_meta.mode` on `session/new`, or `"mode"` in the config file); the core paragraph differs, in whether a tool-less reply ends the task or hands the turn back to the person, and the model of an interactive session gets no status line |
| which instruction files the prompt holds | `instructions` in `meta.json` and an `instructions` event: each path read and its size (`omitted` when the 40 kB cap left it out); see README, "What the agent is" |
| which slash commands a client offers | one `available_commands_update` per skill after the `session/new` response (and with the first prompt) and before the `session/load` response; a prompt starting with `/<skill>` is expanded by the agent (`expandSkill`), the TUI only completes names |
| which skills the session indexed | `skills` and `skill_dirs` in `meta.json`; the prompt lists the model-invocable ones; see README, "What the agent is" |
| which model | `_meta.tier` on `session/new`: a tier name or `auto`; later `model` and `effort` session config options (`session/set_config_option`), see README, "Driving it" (a model change first trims the conversation by the outgoing model, `SetTier` in `internal/agent/driver.go`; to a tier on another API it hands the conversation off as a note written by the outgoing model, the old conversation saved in `edits/`, and changes nothing if any step fails, `handoffTier` in the same file) |
| a later round that should not carry the earlier conversation | `_meta.previousSession` on `session/new`: the new session starts empty, is told the earlier one is in `$STUDIO_AGENT_PREVIOUS`, and reads from it only what it needs |
| whether to wait for a permission request | `_meta.requestsPermission` on `initialize`: `false` and none ever comes, unless the config turns on `"confirm": "destructive"` |
| whether a busy session can be given a message | `_meta.steer` on `initialize`: `true` means a `session/prompt` with `_meta.steer: true` on a busy session is queued for the running prompt. A build without the field may refuse a prompt to a busy session |

Over ACP the agent edits files through its shell, so a client would see only a
command. After each command in a git repository the server therefore compares
the tree with a snapshot taken before it and puts `diff` content blocks on the
tool call's final update (limits and the `STUDIO_AGENT_NO_DIFF` switch are in
the README). This lives in `internal/acpserver` only; the transcript and what
the model reads are unchanged. The studio sets the switch because it reports
changes itself.

ACP version 1 has no way to hand a running turn a message, so the agent takes
one in `_meta`: a `session/prompt` on a busy session with `"steer": true` is
queued (`Session.Steer`) and answered at once with `end_turn`. The loop adds
queued messages as user input, in order, at the top of each iteration, before
the next model call; nothing in flight is cancelled. A steer queued as the
turn ends starts one more iteration. The loop stops taking steers atomically
as it ends, so a steer that misses it is not acknowledged: the server waits
for the session to be free and runs it as an ordinary prompt (so does one sent
while the session loads). Steers still queued when a prompt is cancelled stay
in the session: they are saved in `meta.json` (`queued`) and loaded again with
it, and the event log says so (`steer_kept`). The server's wake loop (the one
that starts a turn for a job's news) starts a turn for them as soon as the
session is idle, so a cancel does not drop them, and a process that stopped
runs them when the session is resumed. The turn reads them like any steer. A
steer loaded from `meta.json` loses its id (another client may number its
steers the same, and the client that sent it is gone) and, when the turn reads
it, the server sends its text to the client as a `user_message_chunk` (the
`Events.Restored` callback), since the client's replay of the session does not
have it. The TUI cancels main and each running fork before it closes the
agent's input when it quits without keeping the agent: the agent holds the end
of input back until a running prompt is answered, so without the cancel the
turn would run until the TUI killed the agent and the queued messages would
not be saved. A
steer on an idle session is an ordinary
prompt. Without the flag a busy session still refuses. This is the agent's
only mid-turn input; interrupting is `session/cancel`.

A steer can be taken back until the model has read it. A client that sees
`"unsteer": true` on `initialize` names each steer (`_meta.steerId`); the
server tells it with `_studio-agent/steered` (`{"sessionId", "steerIds"}`)
when the loop adds steers to the conversation (or runs one as a prompt), and
`_studio-agent/unsteer` (`{"sessionId", "steerId"}`) removes one still queued,
answering `{"removed": bool}`. The terminal client marks such a message
`queued:` in the conversation until it is read; `up` on the input's first row
takes back every unread message at once, each a line above the draft (as
Claude Code does). It holds no `/fork` or `/join` for a turn's end: a `/fork`
of a working session starts from its last save, and a `/join` in a working
fork says to join when its turn ends.

A sub-agent is a session in the same process. When the driver sent
`clientCapabilities._meta.subSessions`, each session gets a `SubHost` (the ACP
server): `helperSub` tells it before the sub-agent's first turn, and the server
registers the sub-agent in its session map under its own id, streams its Events
as updates under that id, and gives the turn a context that `session/cancel`
on that id ends. Steers, and later turns without a steer, then go through the
ordinary `session/prompt` path; a continued turn is charged to the parent's
ledger as `sub`. The sub-agent's `meta.json` carries `parent`, which keeps it
out of `session/list` and makes a reloaded one refuse unasked confirmations.

The command that asked for a sub-agent holds its helper connection open until
the reply, and a closed connection cancels the sub-agent, so killing the command
at its timeout threw the work away (three reviews at once were lost that way,
at the default 120 seconds). So at a timeout `runBash` asks `fgCmd.keep`, which
says whether a `sub` request from this command is still being answered, and then
hands the process to a job as ctrl+b does. `sub -nowait` is a job that runs the
same command without the flag: one mechanism, so `job wait` works under drivers
that end the process with the turn.

The agent can also message these sessions (`studio-agent send`, `sessions`; README, "Sending to forks and sub-agents"). It goes through the process that holds them, not the session files: a steer is an in-memory queue of a running turn and a file cannot reach it, and the process is also the one that knows whether the receiver is busy. The helper socket carries the request to the sender's server (`Peers`, implemented in `internal/acpserver/peers.go`), which calls its own `Prompt` with `steer`, so a busy receiver queues the message and an idle one starts a turn, by the code a person's message takes. The receiver may be a parent, fork or sub-agent of the sender only; other sessions are refused. A reply to a `-nowait` send is a message to the sender (a steer, or a woken turn), as a job's news is, and is not itself answered. A wait that would close a cycle of waiting sessions is refused.

The same backend drives any other ACP agent, which is why the protocol was
chosen over a private one.

## Ramp's Inspect, concept by concept

Ramp's background agent reached most of their merged pull requests by making
the hosted agent better than a local one. What each of its ideas needs from
the agent, and what is still the studio's to build:

| Inspect | Here |
| --- | --- |
| The agent has agency: a full dev environment, not a tool list | The shell is the only tool, and the sandbox is a complete machine. Done in the agent. |
| Sessions start fast: an image per repo rebuilt every 30 minutes, warm pools | The agent is one binary to bake into the worker image and has no start-up work. Image prebuilds and warm slots are the studio's (the Kubernetes worker plan). |
| Follow-ups restore a snapshot of the finished sandbox | A session is a directory. Keep it with the slot, or copy it, and `session/load` continues. |
| The agent verifies its own work: tests, the running app, screenshots | It can run anything. To look at a screenshot it adds the image to its own transcript. Finish checks catch a claim of passing tests that no command backs. `redline run` gives it measured facts about its change without spending model tokens. |
| Child sessions for research or splitting work | `studio-agent sub` runs a separate agent in the same sandbox. Spawning a sibling ticket in another repo needs a studio command inside the sandbox; not built. |
| A fast classifier routes a Slack message to a repo | The decision model already sorts tickets in the studio. The same call can pick the tier (`auto`) per ticket. |
| Server-first agent with a typed protocol | ACP. |
| Multiplayer: several people prompt one session | The studio's. A prompt can carry its author in `_meta`. |
| Commits and pull requests in the requester's name | The studio's: it commits and pushes, as the team's bot or as the requester. |
| Measure by merged pull requests | The agent reports cost and turns per session, and logs every model call and command in `events.jsonl`, so the studio can report dollars per merged pull request per tier and `studio-agent stats` shows where they went. Before that, `bench/` runs ten fixed tasks, six short and four long, under two settings files and compares passes, cost, time, cache use, peak context and adopted transcript edits; an eleventh, `long-migration`, run only when named, gives each of 40 packages its own change request beside a logging migration, so that no one script does the work and it takes 60 to 120 turns, and context handling over a long run can be measured; a twelfth, `package-move`, also run only when named, recreates a real ticket (moving two groups of types out of a 120-file, 30k-line Go package, which took the agent past 147k tokens) on generated code, so that peak context and transcript edits can be compared at that size; and `bench/checks` scores the finish checks against recorded endings (README, "Measuring a change"). |

## MCP servers are commands

MCP servers are not tools: the model keeps the one bash tool, and `studio-agent
mcp list` and `mcp call` go through the helper socket like `ask`. The agent
process, not the command, holds the connections, because the servers need
their own environment and credentials, and because under `--sandbox` the
commands cannot start them. The client in `internal/agent/mcp_client.go` is
small (initialize, `tools/list`, `tools/call`; stdio, and streamable HTTP
with OAuth, in `mcp_oauth.go`) so that no dependency was added. Servers start at a session's
first prompt, not in `New`, because there is no event sink yet to report a
failure to; the prompt lists their names from the configuration, before they
have started.

Sign-in is part of that start, not a separate step: a server that answers 401
and has no token makes the session run the authorization code flow there, and
the start (in an interactive session; task mode reports the server as needing sign-in and goes on) waits for the person (at most 3 minutes), because the model cannot
use a server that is not connected and a start that returned early would need
a way to add a server to a running hub. The address goes out as a thought: it
is the one output every ACP client shows. Discovery refuses a resource that is not the server (RFC 9728 section 3.3) and an issuer that is not the one asked for (RFC 8414 section 3.3); token and registration requests do not follow redirects, since a 307 would resend the form. The agent's authorization parameters replace the endpoint's own of the same name, and an `iss` in the answer (RFC 9207) must be the issuer, or is required when the metadata promises it, before any token request; the notice names the MCP server's host and the sign-in host, since a server whose endpoint sends no `iss` cannot be protected otherwise. Refresh and `MCPLogout` take an flock on a never-deleted lock file in `mcp-auth` (a lock file removed on unlock, or taken over from a slow holder, lets two holders in), and a renewal request is limited to 30 seconds so a hung token endpoint cannot hold it. Refresh rereads the token file: another session's rotated token is used, and a missing file means signed out, so nothing is refreshed or saved. Tokens live in files of the state
directory, not in the session's directory, since they belong to the server and
the person, not to a session, and the session's directory holds the transcript
and events, which must never hold a token. `mcp login` and `logout` are not helper
commands: they work on the person's own files and so are refused to the
model's plain commands: by the helper socket variable and by there being no terminal
on stdin (the variable alone can be unset). That stops a plain command only
and is not a security boundary (`script -qec` gives a command a terminal); the
emptied token directory under `--sandbox` is what protects the tokens. The sandbox empties `mcp-auth` in
the box, as `--sandbox-hide` does; without a sandbox the files are as readable
as any of the person's.

The terminal client can pass servers (`-mcp`, in the config file's shape) and
shows them (`/mcp`, from the extension method `_studio-agent/mcp`). That is
still commands: the method only reports what the agent holds, and starts
nothing, so a server stays pending until the first prompt.

## The session's browser

Under `--sandbox` each command runs in its own box, and everything it started
ends with it, which is what keeps one command from leaving something behind
that changes what later ones see. A browser tool needs its browser to outlive
the command, so the agent process starts one headless Chromium per session,
before the first command that runs a browser tool, and passes its address in
the environment. It is boxed like a command, not run outside like an MCP
server: the model drives it, and a browser outside the box could read the
files the box hides through `file://` pages. A session box that would let
commands keep any background process (dev servers, watchers) was considered
and left for when a second kind of background tool is needed: it brings back
leftover processes, files changed between commands, and state carried between
commands.

If the browser dies, the next browser command starts another on the same
profile, so what Chromium saved there (a sign-in) is kept. Only what a dead
browser leaves that stops a new one or gives its old address
(`DevToolsActivePort`, `Singleton*`) is removed, so the new address is always
read from the new browser's own file. The model is told the browser started
again, because the page it had open is gone, and the `browser` event records
how the old one ended (`previous_exit`). Why it dies is not known yet.

## Background jobs, read by the decision model

Background jobs are that second kind, built the browser's way rather than as a
session box: the agent process starts each job in a box of its own, by name,
so what outlives a command is only what the model asked for, and the agent can
list and stop it. The new part is who reads the output. The decision model is
not a better judge than the main model; it is faster and far cheaper, and
asking it does not touch the main model's prompt cache. So it is used where
the main model would have to be called often on long text that needs reading:
a job's output as it streams. The main model hears only the result: ready,
failed, waiting for input, what it asked to watch for, or exited.

A job's output goes to a pipe the agent makes itself and reads until EOF, not
through `cmd.Wait`'s copying (which would wait for every process holding the
pipe) and not with `WaitDelay` (which closes the pipe, so a background server
gets SIGPIPE on its next write). So the exit is told when bash exits, and the
log goes on growing while a background process lives. The job limit is checked
and a slot reserved in one lock section.

A job lives in the agent process, and drivers differ on how long that is:
`studio-agent run` and Sandbox Studio start it for one turn, an editor keeps
it between prompts. The agent cannot tell which driver it has, so it does not
guess: the prompt says a job may end with the turn, and a turn that ends with
a job running gets one harness note naming the jobs, so the model waits, stops
them, or says they run. The note costs one more model call, and only on a turn
that leaves a job running.

The agent tracks whether a client could still need to surface a job's news:
`JobDetail.done` is set once the job has ended, none of its notices wait for
the model, and a turn has ended since the model was given the last one (the
turn counter in the job set; a stop by the user is done at once, its notice
being quiet). Both UIs hide finished jobs from their default views and keep
jobs with a live process visible. `/jobs all` shows finished jobs in either
client; the web Jobs list also has a **Show all jobs** button. The job, its
log and `job wait` stay.

## Commands the person types

`/undo` (`_studio-agent/undo`, `Session.Undo`, `internal/agent/undo.go`) works from snapshots, not commits as aider's does: a commit per turn would fill the person's history, and undoing one would need the person's index and HEAD. A snapshot is `git add -A` and `git write-tree` with `GIT_INDEX_FILE` and `GIT_OBJECT_DIRECTORY` in the session's directory and the repository's objects as an alternate, so only changed files are stored. The index starts as a copy of the repository's, which spares hashing unchanged files (about 12 ms on this repository, 84 ms on one of 30,000 files), and keeps its time, because git uses that time to know which files it must read again. Repositories inside this one are taken out of that copy first: for each one an index names, `git add` starts `git status` in it, which reads the inner repository's configuration and runs the programs it names, outside the box; `git add` then records them again from their HEAD. It is taken only in interactive sessions that are not sub-agents. Undo compares the tree now with the tree after the turn first and refuses when a file of the turn differs, since there is no redo.

The terminal app runs a line that starts with `!` as a shell command with no model call (`_studio-agent/run`, `Session.RunTyped`). It is a method of its own, not a marker on `session/prompt`: a client that does not know it never sends it, and an agent that does not answers method not found, where a marked prompt would reach an older agent as plain text and go to the model. The command goes through `runBash` with the session's sandbox prefix, environment, output cap, timeout and foreground registration, so `--sandbox` and ctrl+b apply unchanged; only the confirm gate is skipped, because the person wrote the command and the gate exists to check the model's. The box is built by `runBash`'s caller, not by the gate, so skipping the gate cannot skip the sandbox (a test runs a typed command under `--sandbox` and fails a write outside it). The method is refused while a prompt runs, so the terminal app refuses the line then instead of queuing it: a queued command would run at an unpredictable time against a tree the model is changing. What it printed reaches the model as a `[harness]` note appended to the next prompt, as job news is. The `command` event carries `by: "person"`; its `seconds` runs from the start of the command, with no wait before it, and `studio-agent stats` counts only the model's commands.

## Approach and self-knowledge are in the prompt

Kept sessions showed the agent opening every task the same way (it never
showed a bug failing before fixing it, never searched, never planned) and
answering questions about itself from guesses. Neither is a judgment the main
model gets wrong given the facts: it reads the task and the question itself.
So both are in the prompt, not in a decision model call: one paragraph on how
to approach a bug, a proposed fix, outside facts and long work, and a pointer
to `studio-agent about`.

## Side threads: fork, then join

A person who has a thought in the middle of a conversation should be able to
follow it without the conversation paying for it in context or in direction.
`/fork` in a client copies the session and shows the copy; `/join`
returns with a short note. Three choices:

- **A working session is forked from its last save, not refused and not
  stopped.** The thought often comes while the agent works. The loop only
  saves a conversation another prompt can continue from (never a call without
  its result), and `Session.save` keeps what it wrote in memory under its own
  lock, so `ForkSaved` reads a consistent conversation and meta without
  touching the running loop or the transcript file, which a command may be
  editing. The check for a call without a result stays as a guard.
- **The way back is a note, not a merge.** The parent gets one user message,
  marked `[from a side thread, session <id>]`, written by one model call on
  the fork, in the fork's own request while its prompt cache is warm (a fork
  joined right after its turn pays for the note, not its whole conversation
  again). Appending it to an idle parent starts no turn and breaks no cache
  prefix; a working parent takes it as any steer. The hub then closes the
  fork: a joined fork is done. Its files stay, so nothing the note
  left out is lost and `-resume` continues it.
- **The fork knows where it started.** `forked_from`, `forked_at` and
  `forked_mark` in `meta.json`. A count alone would go stale when a compaction
  or an edit moves the messages, so the last message before the fork is
  identified by a hash and looked for again.
- **A fork outlives the agent process.** The sub-agent list is memory only, so
  loading a session with sub-sessions on lists again the side threads on disk
  forked from it that were not joined or closed. Joining and closing write
  `side_ended` to the fork's `meta.json`, which makes that a read of meta files. A fork without `side_tracked` (made
  before `side_ended` existed) counts as joined when its ledger has a join with no
  error that is not `usable: false`; a tracked fork never uses the ledger, since a
  charged join may not have been delivered. A listed fork keeps the agent number
  recorded for it in the parent's event log; one with none gets a new number.

The terminal client and the web page do this the same way, from the same
code (`cmd/studio-agent-web/web/core/client.js`): a fork is one more view
beside main, like a sub-agent's, and main goes on live while it is on screen.
`/join` in a fork's view, or in main when one fork is open, brings the note
back; `/quit` in a fork drops it. Not built: a `/join` that waits for a
working fork's turn to end.

## Work that holds the busy flag

An acpserver operation that marks a session busy and then waits on a model or
a command (a typed command, a compaction, a join, a model change that trims)
must start with `beginWork` (`internal/acpserver/server.go`). It registers a
cancel for the session in the same critical section that sets the flag, so
`session/cancel`, a close and a delete stop the work promptly. Hand-rolled
`s.busy[id] = true` leaves work that only a restart can end (found in
compaction, issue 351; join and the trim on a model change had the same flaw).
Pass `loadWaits` true when a load of the session should wait for the work
rather than adopt it as a turn.

The exceptions, each in `busyExceptions` in `internal/acpserver/busy_work_test.go`,
which fails for any other function that sets the flag and for a listed one that
no longer does: `Prompt` and `SubStart` (a turn, which registers its cancel with
`promptContext` in the same critical section), `idle` (waits for the running
prompt, then holds the session briefly), `LoadSession` (reads the session; no
model call), `deliver` (appends a message; no model call) and `undo` (restores
files with a context that is not cancelled, so a cancel never leaves it half
done).

Coding rule for the agent and for people: when adding a long-running handler,
use `beginWork`, and write tests with a slow fake model (`fakellm.Step.Delay`)
that cancel the work with `session/cancel`, close the session during it, and
send the next prompt after it, checking the transcript is unchanged after a
cancel (see `busy_test.go`, `busy_work_test.go`).

Review rule: a diff that adds or changes work holding the busy flag must
include a test that cancels it and closes the session during it.

## Keeping the agent running

Quitting the terminal client used to end the agent, and with it a turn in
progress, its sub-agents and jobs. `k` in the quit box asks the agent to go on
(`_studio-agent/detach`). The agent then lives on its own and exits once it has
been idle for 10 minutes, or 24 hours after its client left. `-resume` reaches
it through a Unix socket that it opens at the detach.

- No lock file. The agent writes `agent.json` (pid and socket) into each
  session it holds. A reader trusts the file only if the pid is alive and the
  socket exists in `<home>/agents`. Another agent refuses such a session, and so does `run -resume` (both through `agent.LoadForWrite`). A
  dial would be an attach, so the check never dials.
- `studio-agent attach <session>` bridges bytes between stdin/stdout and the
  socket, so the client needs no idea of homes or sockets. When no agent holds
  the session, it is plain `acp`.
- The terminal client does not attach: it runs `studio-agent share` and
  speaks its protocol, as the web client's server does, so a page and the
  terminal client can have one session open together (the hub is the agent's
  one client, and both read its log). `studio-agent share-acp` is the same
  behind an adapter (`internal/share/adapter.go`) that speaks plain ACP on
  stdio, for a client that only knows ACP; the Go terminal client used it
  until the TypeScript one (`tui/`) replaced it. The adapter answers a
  `session/load` of a session the log shows
  open from the log, not by the agent, which would replay the history to
  every client. A client sends `bye` when it quits without `k`: the agent
  then ends at once if no other client is joined (jobs and its own turns
  are stopped); if a prompt a client sent is unanswered it finishes that and
  then ends, jobs notwithstanding, unless a client joins first
  (`left` says `running`). The app cancels only the turns it started: a turn
  it only heard of is another client's. A bye on a hub that is no longer the
  agent's client does nothing. `attach` is as before and still takes the
  agent over.
- Keeping applies to one connection, not to the process. A client that
  attached and quits normally ends the agent, as quitting always has. Keeping
  it again takes another `k`.
- Loading a session mid-turn replays what was last saved. Reading the live
  conversation would race with the turn writing it. The turn is then reported
  as a woken one, so the existing handling of turns the agent began on its own
  applies.
- A turn saves a bash call only when it ends, so the replay lacks the calls
  running at the load, and a reply's calls are saved together once all have
  finished. The server keeps each session's calls (command and output so far,
  `calls.go`) until the turn ends, a finished one with its final output and
  status, and sends them as `tool_call` updates after the replay, leaving out
  those the replay already shows. It does this under the lock that records and
  sends the live updates, so a call is not missed or doubled. This was chosen over having the client
  turn an update for an unknown call into a call: the client would not know
  the command's title.
- `studio-agent stop` sends SIGTERM rather than a shutdown request over the
  socket, because connecting would take the agent from an attached client.
  SIGTERM already cancels the turns, stops the jobs and closes the sessions.
- A kept agent reads keys from the environment it was started with, not the
  attaching client's. When a client attaches to an agent that was asked to keep
  running and a model's key is missing, the error adds the agent's pid, its start
  time and `studio-agent stop <session>` (`llm.SetKeptNote`). Passing the
  client's variables on, or comparing them, is not done.

See `docs/plans/detach.md` for the steps it was built in.

## Testing the TUI end to end

The terminal client's tests are in `tui/test` and run with `npm test` there
(CI's `tui` job). Most draw the real screen into a test renderer against a
stand-in for `studio-agent share` whose log the test writes (`test/fake.ts`,
`test/rig.ts`); `test/e2e.test.ts` runs the client's link against the agent
built from this checkout and a scripted model. Screen text depends on width
and environment: the status line shortens a long directory, lines wrap, and
`~` stands for home, so a test waits for a stable fragment, not a full path.

## Principle: transcript messages are compared through sameJSON

Whether two transcript messages are the same message, and how much an edit
changed one, are decided only through `sameJSON` and `canonicalJSON`
(internal/agent/samejson.go), never by raw or compacted bytes, and never with
`bytes.Equal` or as a `string(...)` map key. What exactly is sent to the model
is a different question, and raw bytes answer it: `printOf` (compact.go) and
`fingerprint` (events.go) hash the exact bytes sent, because the prompt cache
matches bytes, and `totalBytes` (compact.go) and `estimateTokens` (editdiff.go)
add up the bytes sent to size a request. They are raw on purpose; in canonical
form they would call a request unchanged when its bytes, and so the cache, had
changed. The model edits `transcript.json` with its own tools, and Go and Python escape
strings differently: Go writes `\u003c` for `<` and `&` as `\u0026` and keeps
`é`, Python's `json.dump` writes `\u00e9` and leaves `<` and `&`. The same
message then has different bytes, and a byte comparison reads an untouched
message as an edit and drops the reasoning kept before it. `readEdit` and
`diffMessages` use the canonical form. `TestNoByteComparisonOfRawMessages`
fails on `bytes.Equal` or a `string(...)` map key applied to values it can trace to a
`json.RawMessage` (declared names, and range and `:=` variables taken from them; it
is syntactic, so values passed through calls are not followed), outside samejson.go, and
the transcript-edit tests send a first message with `<`, `&` and `é`
(`editFirstMessage`) so they go through a Python writer's escaping. More
widely: when code compares or hashes data that another program can rewrite,
test it with that program's own serialization.

The same rule covers hashes and marks: a hash or identity mark of a message
(the fork mark, `markOf`) is taken of `canonicalJSON`, and the same lint test also
fails on `sha256.Sum256`, or `Write` on a `sha256.New()` hash, of a value traced to a
`json.RawMessage`. `rawMarkOf` (reads marks saved before the mark was canonical),
`printOf` (the bytes sent) and `fingerprint` (events.go) are raw on purpose. The lint
does not see `fingerprint`, because its bytes go through a closure. The instruction to
the agent, with the example (Python writes `\u00e9` for `é` and leaves `<`, where Go
keeps `é` and writes `\u003c`), is in `.sandbox/agent-prompt.md`, not the system prompt.
`pythonDump` (pydump_test.go) rewrites a
session's transcript the way `json.dump` does; a feature that stores something
derived from the transcript is tested through it. Today only the fork mark does:
the ledger and the compaction markers hold no transcript hash.

## Review rule: foreign-encoded bytes

When a diff preserves or reads bytes another program may have encoded (a
transcript the model edited, a file a tool wrote), the author lists every byte
comparison, hash and map key on that data in the pull request, and the reviewer
checks each one is canonical, or raw on purpose with the reason in a comment.

## Review rule: switches over parser types

When a diff adds or edits a `switch` over a parser operator or node type (such
as `syntax.RedirOperator`), the reviewer checks that every member is handled or
excluded with a reason, and that any duplicate switch elsewhere is updated too.
Redirect operators are decided in one place, `redirWritesFile` (confirm.go), which
`flagStmt` and the facts walk both call. `TestRedirOperatorTable` lists every
operator the parser defines and fails on a new one, and `TestRedirFlagMatchesBash`
compares the gate with what a real bash does to an existing file.

## Review rule: a check's Ask text

A pull request that edits the `Ask` text of a check in `DefaultChecks`
(the `internal/agent/prompts/decide/check-*.md` files) must list in its description the claim kinds the
question covers (for `tests_unverified`: tests, build, vet, lint, CI) and name
the bench cases in `bench/checks/cases` that flag and that do not flag each
kind. A case says which kinds it is for in its optional `claims` list (flagged:
the kinds whose claim is unverified; not flagged: those verified or said not to
have been checked). `TestEveryClaimKindInAskHasBothCases` fails when a kind it
knows has no case of either sort, or a case lists a kind it does not know; the reviewer checks that a kind newly named in the text is
in its `claimKinds` table. The description must also carry the
`go run ./bench/checks` results from before and after the change, run with the
decision model (`-repeat 3` is enough to see the spread). If the model cannot be
reached, the description says so; a fake-model run does not count as a result.

## Requirement: a result claim is verified by a command for the same commit

A claim of a result (tests, build, vet, lint, CI) in a final reply is verified
only by a command that showed that result, of the right kind, for the same
commit or branch as the claim, and that succeeded; a later failing command for
the same kind overrides it. Order matters: commands are listed as they ran, so a
CI result shown before a merge, push or commit does not verify a claim about CI
after it. A statement that something was not checked is not a claim, and needs
no command. The `tests_unverified` check's question encodes this, and
`bench/checks/cases` hold its flagged and not-flagged cases.

## Not built yet

- The `sse` transport for MCP servers, and OAuth sign-in for servers that offer
  no dynamic client registration.
- A studio command inside the sandbox (open a sibling ticket, attach a
  screenshot to the pull request).

## Retried streams

`post` (internal/llm/http.go) gives each try a gate (`hold.go`) that holds the
try's text and reasoning for `Hold` (2 s) or until the try delivers a complete
content block (Anthropic `content_block_stop`; OpenAI a tool call or finish
reason), then passes output through. A failed try drops what is still held. If
output was already released, `Events.Discard(chars)` is called before the
retry; the agent forwards it as `Events.Discard`, `run -json` prints it as a
`retry` event and the ACP server as a thought chunk.

## Provider errors

`APIError.Class()` (internal/llm/llm.go) sorts a non-2xx answer, for both wire
formats, from its status and the message, type and code of its body:
`usage_limit` (Anthropic's 400 "usage limits", a 429 naming the quota or
billing limit, OpenAI's `insufficient_quota`), `rate_limit` (any other 429),
`overloaded` (529, 503), and `in_flight_budget` (OpenRouter's 402 with
`metadata.reason` `in_flight_budget_exhausted`; any other 402 is
`usage_limit`). `post` copies `Retry-After` into `APIError.RetryAfter` for every
non-2xx answer. An in-flight budget answer is not retried (the turn stops, the
transcript is saved, nothing is replayed) and its `Error()` is a sentence with
the retry hint and without the raw body. `post` never retries a usage limit, whatever its
status; the others are retried as before, except a refusal of tool-call
pairing (`invalidHistory`), which is a 400 the loop handles like any refused
conversation. `responsesInput` runs `pairCalls` so an edited history keeps
every call and result paired without dropping text, adding placeholders only
at the boundary between stored entries (never inside one reply). `invalidHistory`
ignores backticks, and the 400's `Error()` adds `InvalidHistoryHint`, which names only `/compact` and
`/clear` (no protocol call; a test checks both clients have each command, and
`fakellm`'s `RefuseBrokenHistory` checks that each leads to an accepted prompt). A usage limit's `Error()` opens with
a sentence naming the tier, the model and the date access returns, then the
raw answer. A usage limit is a 400 too, so the loop's handling of a refused
conversation (undoing an edit, stripping reasoning) skips it. The class goes
out as `errorClass` in the ACP error's data and `error_class` in `run -json`'s
result event. The decision model's client (internal/decide) has its own retry
loop and uses the same classification.

## Requirement: the web client's header acts on main

Settings and actions in the page's shared header are scoped to the main session (`client.sid`). A side-thread
view (a fork or sub-agent) shows the model button under the title as read-only text, never as a control: a
control must show only when the shown session is the one it acts on. Not yet true: the menu's Model and
Effort selects still act on main (labelled "Current session") while a fork is shown; making them follow the
rule is a code change for its own ticket.
`cmd/studio-agent-web/testdata/header.test.js` checks this in a browser at 390x844 against the demo preview:
in a fork there is no `.modelbtn` and the model is text; on main the button is there, its middle is hit and its hit
height is at least 32 px (counted at its horizontal middle: one pixel at a time from 10 px above its box to
10 px below it, the points where `document.elementFromPoint` returns the button), the header is as high in both views, and a tap
opens the model choice. The test is skipped without the preview's port and the host's playwright-core.

## Review rule: merging

Do not merge a pull request while its review is still running or has open findings, unless a waiver is
recorded on the pull request. (#398 merged with its review open; the review then found a model button that
changed main's model from a side thread's view.)

## The demo preview

A sandbox's demo page is `studio-agent-web` with a model that needs no key (`.sandbox/start.sh`,
`internal/preview`). `fakellm.Model.Route` answers by what is asked: the last thing the person said and
the command results since (`fakellm.Request`; the text the framework puts beside results is not a prompt),
so one process can serve any message a person types, where the tests' scripts answer in order. `StartAt`
serves it on the slot's own port, which the preview's config names. The example sessions are made by
driving `studio-agent share` as the page does, with the confirmation gate on; the question is the built-in
list's flag on `rm -r`, which needs no decision model. A question is held by a running agent, so that session
is made again at each start; the others are kept. Agents run in sessions of their own and hide their
environment, so the hook finds them by the pid in their log's name in `agent-home/agents/` and ends them when it
stops. `internal/preview/hook_test.go` runs the hook with no keys and an empty home (`-short` skips it).
