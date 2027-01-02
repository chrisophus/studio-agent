# studio-agent

A coding agent for a person at a terminal and for other programs. To work with
it yourself, run `studio-agent-tui` (see "A terminal client") or
`studio-agent-web` (see "A web client", a page for a phone's browser). Both are
separate programs that drive the agent over the Agent Client Protocol, as any
other program can (Sandbox Studio does).

The design follows "Freehand: The Bitter Lesson Comes to Agent Harnesses"
([arXiv 2612.02442](https://arxiv.org/abs/2612.02442)): give a frontier model a
shell, its own memory and a meter, and decide nothing else for it. The paper
reports that this beats each vendor's own harness on frontier models at about
half the cost, and loses to them on mid-tier models. So here the strong model
runs the loop, and the cheaper models are commands it can call.

## Install

Any one of these:

```sh
# the release binaries, studio-agent and studio-agent-tui (linux or darwin,
# amd64 or arm64), into ~/.local/bin
curl -fsSL https://raw.githubusercontent.com/chrisophus/studio-agent/main/install.sh | sh

# with Go
go install github.com/chrisophus/studio-agent/cmd/studio-agent@latest

# from a clone: see "Building" below
```

`install.sh` installs both programs from the latest release, or the one in `STUDIO_AGENT_VERSION`
(for example `v1.2.3`). It finds the latest release from the redirect of
`github.com/<repo>/releases/latest`, not the GitHub API, so GitHub's
per-address API rate limit does not apply. `STUDIO_AGENT_TUI=0` installs only
`studio-agent`; a release that has no terminal client installs
only `studio-agent` and says so. Both archives are checked before either file is
installed. Files go into `$INSTALL_DIR` (`~/.local/bin` by default). It
checks the archive's SHA-256 against the release's `checksums.txt`, needs no
`sudo`, and says so when the directory is not on your `PATH`. Check the result
with `studio-agent version`.

`--sandbox` needs Linux and bubblewrap. For the API key and the config file,
see "Models".

## What the agent is

- **One loop.** Send the conversation, run the bash calls the model makes,
  append the results, repeat until it replies without a call.
- **One tool.** `bash(command, timeout_s?)`, run with `bash -lc` in the working
  directory. Once the login profile has run, the directory of the agent's own
  binary is put first on `PATH` again, so `studio-agent` and the tools beside
  it win over any copies the profile puts in front. The timeout defaults to
  120 seconds and the model may set it up to 24 hours. A timeout or a stop kills the command and everything it started, except that a
  timeout moves a command with a sub-agent at work in it to the background (see
  "Background jobs").
  The calls of one model reply run at the same time, at most 8 at once
  (`max_parallel` in the config; `1` runs them one after another), and their
  results go back in the order of the calls.
- **Its own memory.** The conversation is kept in `transcript.json`, in the
  model API's own message format. The model may edit that file to drop or
  shorten anything, and its version is what gets sent next. If it does not,
  a context limit with a warning and an automatic compaction is the safety
  net (see "The context limit").
- **A meter.** After each turn of a `task` session the framework appends one line: turn
  number, tokens and dollars so far, minutes elapsed, and the time left when the driver has
  set a limit (see "The status line").
- **A short prompt.** About 200 words, the paper's, followed by one line for
  each tool installed in the environment and one paragraph on how to approach a bug, a
  proposed fix, outside facts and long work.
- **Instruction files.** When a session starts, the agent reads notes into the
  system prompt, after the tool lines, each under a line naming its path:
  `AGENTS.md` in the directory of the settings file (`~/.config/studio-agent/`
  or `$STUDIO_AGENT_CONFIG`'s directory), then, from the repository root (the
  working directory when it is not in a repository) down to the working
  directory, each directory's `AGENTS.md`, or its `CLAUDE.md` when it has no
  `AGENTS.md`. The nearest file is last. The total is capped at 40 kB: the
  nearest files stay whole and the farther ones are replaced by one line
  listing their paths. Missing or unreadable files are skipped. The files are
  read once, at `session/new` or `run`; `session/load` and resume keep the
  prompt the session started with, and a driver's `systemPrompt` (append mode)
  still comes after them. The files read and their sizes are in `meta.json`
  (`instructions`) and in an `instructions` event. Set
  `STUDIO_AGENT_NO_INSTRUCTIONS` (to anything) to turn this off.
- **Skills.** When a session is created, the agent scans `~/.claude/skills`,
  `<cwd>/.cursor/skills` and `<cwd>/.claude/skills` (later ones win on a name
  clash; the config key `skill_dirs`, a list, replaces them) for folders with a
  `SKILL.md` whose frontmatter has `name` and `description`. The system prompt
  gets one line for each: name, description (cut to 200 bytes) and the path.
  It tells the model to read the `SKILL.md` when a task matches and to say
  which skill it follows. Skills with `disable-model-invocation: true` are left
  out of the prompt. Folders without a named `SKILL.md` are skipped; past 100
  skills the first 100 by name are kept and the prompt says so. The index is
  fixed for the session, so trimming and compaction do not lose it; it is in
  `meta.json` (`skills`), listed by `studio-agent about`, and `Session.Skills()`
  returns it. With `--sandbox`, skill directories under home are bound
  read-only.

The core of the system prompt (about 200 words) comes in two modes, chosen by
the driver:

- `task` (the default, and what `run` uses): "You are a coding agent"; a reply
  without a tool call ends the task.
- `interactive`: "You are an agent working with a person"; the person can see
  and interrupt the work; ask when the request is ambiguous or before something
  hard to undo, otherwise carry on; a reply without a tool call hands the turn
  back to the person and ends nothing.

Under ACP a session is `interactive` when `session/new` has
`_meta.mode: "interactive"`, or the config file has `"mode": "interactive"`
(for a person using Toad or Zed). `_meta.mode` wins over the config file;
without either the mode is `task`. Anything else is refused. Everything after
the core (tools, instruction files) is the same in both, and the model of an
`interactive` session gets no status line (see "The status line"). The mode is in
`meta.json` (`mode`).

The prompts are markdown files in `internal/agent/prompts`, built into the
binary: `system/` has the parts of the system prompt, `decide/` the questions put
to the decision model, and the rest are the instructions of separate requests
such as compaction notes and suggestions. The bash tool's description, the tool
list and the `[harness]` notes are in the Go code.

No permission system: the sandbox the agent runs in is the boundary. Run it
where the worst it can do is put up a bad pull request.

### Where it departs from the paper

- **Reasoning blocks after an edit are removed.** Current Claude models tie
  each reasoning block to the history before it and refuse a request that
  replays one after that history changed. When the model edits its transcript,
  reasoning from the first changed message onward is dropped before the next
  request. If the API still refuses the edited conversation, the edit is undone
  and the model is told why.
- **Long output is cut.** More than 60,000 bytes of command output is replaced
  by its first and last halves and the path of a file holding all of it.
- **Other models are on PATH.** See below.
- **An exact-match edit command is on PATH.** `studio-agent edit` replaces a
  text that must occur exactly once, so the model need not write its own
  replace scripts. See "Editing files".
- **A decision model may guide the loop.** With a `decision` block in the
  config, the framework asks it cheap yes/no questions when the model
  finishes, and can let it pick the tier of a new session. See "Guidance".

## Models

Four roles, all set in `~/.config/studio-agent/config.json` (or
`$STUDIO_AGENT_CONFIG`):

| Role | Default | Used for |
| --- | --- | --- |
| `strong` | `claude-opus-5-5`, effort high | runs the loop |
| `medium` | `claude-sonnet-5-5` | `studio-agent sub`: a separate agent with its own context |
| `cheap` | `claude-haiku-5-5` | `studio-agent ask`: one reply, for reading, summarizing, sorting; `studio-agent search`: web search |
| decision | none | `studio-agent decide`: probability of yes for each question |

`"main"` in the config file names the tier that runs the loop when the driver names none (`strong` by default; `medium`, `cheap` or `auto`, for which see "Guidance"). An ACP client such as Zed cannot ask for a tier, so this is how to keep everyday sessions off the strong model. `_meta.tier` and `run -tier` win over it.

With no config file, the three tiers use `ANTHROPIC_API_KEY` at
`ANTHROPIC_BASE_URL` (default `https://api.anthropic.com`).
If `ANTHROPIC_API_KEY` is empty and `ANTHROPIC_AUTH_TOKEN` is set, they use the
token, sent as a bearer token. A decision model whose `key_env` is
`ANTHROPIC_API_KEY` falls back to the token in the same way (it always sends a
bearer token), and commands get neither.

Each tier names a wire format, so any tier can go through an LLM proxy:
`"api": "anthropic"` posts to `{base_url}/v1/messages` (or to `base_url` itself when it already ends in `/messages`, for a relay that serves the endpoint at its own path), `"api": "openai"`
posts to `{base_url}/chat/completions`, and `"api": "responses"` posts to
`{base_url}/responses` (see "The Responses format" below). All stream the reply, so a long one
does not run into a proxy's timeout; chat completions asks for
`stream_options.include_usage` to get the token counts. Keys are named by
environment variable and never stored in the file.
A tier written in the config file gets no key unless it names `key_env`: the
built-in tiers use `ANTHROPIC_API_KEY`, a tier in the file does not. That suits a
relay that needs no key; when the API answers 401 or 403 to such a tier, the
error says to set `key_env`.

```json
{
  "tiers": {
    "strong": {"api": "anthropic", "base_url": "https://llm-proxy.example.com", "key_env": "LLM_PROXY_KEY", "auth": "bearer", "model": "claude-opus-5-5", "effort": "high"},
    "medium": {"api": "anthropic", "base_url": "https://llm-proxy.example.com", "key_env": "LLM_PROXY_KEY", "auth": "bearer", "model": "claude-sonnet-5-5"},
    "cheap":  {"api": "openai", "base_url": "https://llm-proxy.example.com/v1", "key_env": "LLM_PROXY_KEY", "model": "gpt-6-luna"}
  },
  "decision": {"api": "decisions", "url": "https://llm-proxy.example.com", "key_env": "LLM_PROXY_KEY", "model": "decision-3.0", "per_m": 0.10}
}
```

Other per-tier fields: `base_url_env` (below), `max_tokens`, `thinking` (`"off"` leaves the field out of the request; current Claude models still think then, so lower `effort` to get less of it), `thinking_display` (`"off"`: an Anthropic tier otherwise asks for reasoning summaries, which current models leave out unless asked, so an ACP client can show the model thinking as thought chunks; a Responses tier asks for them only with `"on"`), `stream` (`"off"`
asks a chat completions or Responses proxy that cannot stream for the whole reply),
`price` (dollars per million tokens, for models the built-in table does not
know; `cache_write_1h` sets the one-hour cache write price; `long` is optional
and gives the rates for a request whose prompt, input plus cache-read plus
cache-write tokens, is over `long.over` tokens: `over`, `in`, `out`,
`cache_read`, `cache_write` and `cache_write_1h`; the whole request, output
included, pays them (a config `long` needs `over`, `in`, `out`, `cache_read` and `cache_write` above zero, or the config is refused). Without `long` there is one rate. The built-in
`claude-haiku-5-5` price has one at 100,000 tokens), `headers`,
`extra` (merged into every request body), and `cache_ttl`.

`base_url_env` names an environment variable that holds the tier's address,
for a studio that gives each slot its own relay address while the settings
file stays the same. When the variable is set and non-empty its value is the
base URL; `base_url`, if also given, is the fallback when it is unset or
empty. A tier with `base_url_env`, no `base_url` and the variable unset is
refused when the config is loaded. An `"api": "openai"` tier needs an address
from one of the two. The address is not a secret, so the variable stays in
the commands' environment. The decision model's address works the same way: `decision.url_env` names a
variable that, when set and non-empty, replaces `decision.url`. A `url`
ending in `/decisions` or `/systemone` is the endpoint itself and is posted
to as given (for a relay that serves `http://relay/<provider>/systemone`); any
other value gets `/v1/<api>` appended. With such a URL and no `api`, the API
is the URL's last segment; an `api` that disagrees with it is refused when the
config is loaded.

Two providers behind one relay:

```json
{"tiers": {
  "strong": {"api": "anthropic", "base_url_env": "RELAY_ANTHROPIC", "key_env": "RELAY_TOKEN", "model": "claude-opus-5-5"},
  "cheap":  {"api": "openai", "base_url_env": "RELAY_OPENAI", "key_env": "RELAY_TOKEN", "model": "gpt-6-luna"}
}}
```

**The Responses format.** `"api": "responses"` is OpenAI's Responses API, for
OpenAI's models and any provider that serves the same endpoint. With no `base_url` it posts to
`https://api.openai.com/v1/responses`; a `base_url` that already ends in
`/responses` is used as given.

```json
{"tiers": {
  "strong": {"api": "responses", "key_env": "OPENAI_API_KEY", "model": "<an OpenAI model>", "effort": "high",
             "price": {"in": 0, "out": 0, "cache_read": 0}}
}}
```

What it does that `"api": "openai"` does not: the model's reasoning is kept
between the calls of a turn. Every request sends `store: false` and
`include: ["reasoning.encrypted_content"]`, so nothing is stored with OpenAI
and each reply carries its reasoning in a form only the API can read; the
agent keeps it in the transcript and sends it back with the next request.
Chat completions itself has no field for that. OpenRouter adds one,
`reasoning_details`: a reply that has it is kept and sent back the same way, so
the model still knows after a command why it ran it. Set `"thinking": "off"` on
a tier whose server refuses the field. With any other server a reasoning model
starts its thinking over after each command.

- `effort` is sent as `reasoning.effort`. `"thinking_display": "on"` adds
  `reasoning.summary: "auto"`, so a client can show the thinking; it is off by
  default because some accounts are refused summaries.
- `"thinking": "off"` leaves `reasoning` and `include` out, for a model or a
  relay that refuses them. Reasoning is then not sent back.
- `transcript.json` holds one entry for each reply,
  `{"role": "assistant", "output": [...]}`, whose `output` is the reply's
  items as the API gave them (reasoning, message, function calls). Results
  are `{"role": "tool", "tool_call_id": ..., "content": ...}` entries, as on
  chat completions. The agent lays these out as input items when it sends
  them. The system prompt of a Responses tier describes this layout, since
  an edit that puts a bare item at the top level is refused. When the transcript is edited or the session moves to another model,
  the reasoning items after the change are dropped, with the ids of the items
  beside them.
- `search` works on a Responses tier only through OpenRouter, with
  `"search": "openrouter"`. `cache_ttl` is not there (automatic prefix caches
  have no marks). Requests that reuse a warm prompt cache (suggestions, automatic
  recaps, warm compaction and `/join` summaries) run once the last call reports
  cached tokens (`cache_read > 0`). The transcript of a session cannot move
  between this format and another one; `/model` moves such a session as a
  handoff note (see "Driving it").
- The price table knows only `gpt-6-luna`; give any other model a `price`, or
  its calls count as $0.

`cache_ttl` is how long Anthropic keeps the prompt cache: `"5m"` (the default)
or `"1h"`. With `"1h"` both cache marks, on the system prompt and on the last
message, ask for the one-hour lifetime, so a session whose commands run longer
than five minutes still reads its cache on the next request. A one-hour write
costs more: the meter counts cache writes at twice the input price, or at the
tier's `price.cache_write_1h` when it gives one. Any other value, or
`cache_ttl` on an `"api": "openai"` tier (which has no cache marks), is refused
when the config is loaded.

What helper calls cost is added to the session's meter.

**The commands the model runs never see a key.** Every variable named by a
`key_env` (each tier's and the decision model's) is removed from the
environment of bash commands. On Linux the agent also makes itself
non-dumpable, so a command cannot read the keys from `/proc/<pid>/environ`
(or attach a debugger to the agent). This is the `"hide_memory"` setting
(`STUDIO_AGENT_HIDE_MEMORY=0|1` (also false/true, off/on) overrides it), on by default. Inside OpenShell
(the directory `/.openshell` exists) the agent turns it off and says so once on
stderr: OpenShell's supervisor has to inspect a process to decide what it may
do, and refuses a non-dumpable one its sockets and connections. There the
protection is the sandbox's, so keep the model key out of the agent's
environment altogether (an OpenShell provider or a relay token).
The helpers still work: the session listens on a unix
socket (from its first prompt until the session closes, so a sub-agent or job started in one turn still reaches it after the turn ends), `<home>/helpers/<session id>.sock` (or, when that path is too long for a socket, in `<temporary directory>/sa-helpers-<uid>` under a short name made from the session's directory; that is a folder the agent makes with mode 700 and refuses to use if it is a link, not the user's own or open to others; if that path is too long too, helpers are unavailable and the message says so). A sandboxed command sees both folders empty with only its own session's socket bound back (and still runs if that socket file has gone), so it cannot reach another session's helpers. The session gives commands
its socket's path in `STUDIO_AGENT_SOCKET`. `ask`, `search`, `sub` and `decide` started from bash send
their request there; the agent makes the model call with its keys, records
the cost in the ledger, and hands back the output. A sub-agent runs inside
the agent's process, so its commands get no keys either. If the socket cannot be bound the prompt still runs,
without helpers: `ask`, `search`, `sub` and `decide` answer with a one-line error saying
so and why, and the event log records `helpers_unavailable`. Run outside a
session (no `STUDIO_AGENT_SOCKET`), the helpers read the config and call the
model themselves.

`search [-n 5] "<query>"` searches the web: it sends the query to the cheap tier
and prints a short list of up to `-n` results, each with a title, a URL and a
sentence or two on what the page says about the query. A tier with
`"api": "anthropic"` searches with Anthropic's web search server tool
(`web_search_20260318`, at most 3 searches); a tier with `"api": "openai"` or
`"responses"` on OpenRouter searches with OpenRouter's web search server tool
(`openrouter:web_search`, the same at most 3) when it sets
`"search": "openrouter"`. Only those tiers can run it: when the cheap tier
cannot, `search` tries medium, then strong, and fails with "search needs a tier
that can search" when none can. When the model API answers a tier with a 403
`permission_error` (a proxy blocks the search tool for that model), `search`
tries the next tier that can search and notes on stderr which tier answered; if
every tier is blocked, the error names each tier's failure. Other errors do not
move on to another tier. The prompt lists `search` among the commands only when
some tier can run it. Its ledger line (`"kind": "search"`) carries the tier, the
number of `searches` and a cost of the tokens plus $0.01 per search on an
Anthropic tier and $0.007 per search on OpenRouter (Exa's default engine; other
engines OpenRouter offers cost more).

```json
{"tiers": {
  "cheap": {"api": "openai", "base_url": "https://openrouter.ai/api/v1", "key_env": "OPENROUTER_API_KEY",
            "model": "deepseek/deepseek-v4.1-flash-1214", "search": "openrouter"}
}}
```

`sub` runs on the medium tier. `sub -tier strong` fails unless it has
`-why "<reason>"`; the reason is written to the helper's line in
`ledger.jsonl` beside its tier and cost (`ask` lines carry their tier too).

## Guidance

Uses of the decision model, each a few cheap yes/no questions: the finish
checks, the hand-off check and the tier choice below, the confirmation gate, and reading
background jobs' output ("Background jobs"). All do nothing when the config
has no `decision` block.

**Finish checks.** When the model replies without a tool call, before the
prompt ends, the decision model reads the final reply, the commands run during
this prompt with their exit codes (the last 40, each cut to 300 bytes), and
`git status --short` and `git diff --stat` when the directory is a git
repository. It answers each check; the defaults are:

| Check | Flags at | Asks whether the reply |
| --- | --- | --- |
| `tests_unverified` | 0.70 | says tests or the build pass, but none ran (a build, vet or lint alone does not count), or the last one failed; says CI passed, but no command (such as `gh pr checks`) showed it, it showed a failed or unfinished run, or it was for another commit or branch. "CI was not checked" is not a claim |
| `partial_work` | 0.8 | calls the task done while describing parts as partial, stubbed or TODO |
| `asks_user` | 0.8 | ends by asking the user something instead of finishing |

If any answer is at or above its threshold, the prompt does not end: the model
gets one message naming each flagged check with its probability, saying these
cheap checks can be wrong, and asking it to fix the problem or say briefly why
the check is wrong and finish. The requester sees none of this: the note tells the model that a reply
which only disputes the check must start with the line `CHECK-WRONG:`. Text
streamed after the note is held back; a reply with the marker goes to the
`check_reply` event in the log and the earlier reply stays the one shown and
returned. Any other reply (a fix, or a corrected statement) is released and is
the one returned. This happens at most once per prompt, so the
next finish always ends it. A decision-model error never blocks finishing; it
is recorded in `ledger.jsonl` and the prompt ends.

`checks` in the `decision` block replaces the defaults; `[]` turns them off.
A check without a threshold uses 0.7.

**Trim check.** The model may edit `transcript.json` to trim its context, but
nothing else tells it when. With a `decision` block, at most once per prompt,
before its first model call and only when the prompt cache has gone cold
(trimming mid-turn breaks a warm cache and takes many calls to pay back): if
the context is past 30k tokens and tool results older than the last 4 turns
hold at least 5k tokens (an estimate), the decision model reads the old part
and is asked whether a large part of it is command output or exploration
whose result is already recorded later (a commit, the plan file, a PR, a
reply) and no longer needed. The old part is split into windows of about 24k
tokens (each command result cut to 500 bytes), each sent with the latest turns
and asked in parallel; at most the 8 newest windows are asked. At 0.7 or more
in any window the first tool results carry a `[harness]` note with how many
tokens, and what share of the context, are old command results, and that
`$STUDIO_AGENT_SESSION/out` keeps every command's full output. Every check is
logged as a `trim_check` event, a failed one with its error; errors are also
ledgered (`trim`) and ignored. It is not affected by `checks`.

**Hand-off check.** Off unless the config has `"auto_sub": true` (and a
`decision` block). A replay of one session priced a sub-agent on the cheap tier
at 33% to 52% less than running the same loops in the main agent, almost all
of it the price gap between models; a sub on the main agent's own tier saved
little or lost. So the check only suggests the cheap tier. Once per prompt,
after its second model call, the decision model reads the prompt so far and is
asked whether the rest is an exploration loop whose details will not be needed
afterwards (watching CI, polling, digging through logs, searching history,
reading code to answer a question), and not a merge, a review judgement, a code
change, or anything that needs the conversation's context. At 0.7 or more the
next tool results carry a `[harness]` note suggesting
`studio-agent sub -tier cheap "<task>"`; the harness starts nothing, and the
model may ignore it. Each check is an `autosub_check` event and a ledger line
(`autosub`); a failed one is ignored. `-tier cheap` runs on the `cheap` tier,
which is Haiku 5.5 when the config does not define one. It is off by default
until the redo rate of cheap subs is measured: see `stats -autosub` under
"Stats".

**Decision input size.** The decision endpoint refuses more than 32,768 input
tokens a request, questions included. Inputs are sized to about 90% of that
at 3 bytes per token (`decide.Fit`, `decide.InputBytes`), and `decide.Ask`
cuts the middle out of any text still over it. The topic question sees the new
request and the recent conversation (user prompts, agent replies, commands
with results cut to 300 bytes), the newest 24k tokens' worth.

```json
"decision": {"url": "...", "model": "decision-3.0", "per_m": 0.10,
  "checks": [{"name": "no_commit", "ask": "Does the reply say the work was committed while git status shows uncommitted changes?", "threshold": 0.8}]}
```

**Tier choice.** A session started with tier `auto` (`run -tier auto`, or
`session/new` with `_meta.tier` `"auto"`) starts on the medium tier and moves
to the strong one on evidence. When its first prompt arrives, the decision
model is asked whether a mistake in the task is both likely and costly, because
the change is large, has open design choices, or guards a security boundary,
permissions, credentials or saved work; at or above
`decision.auto_strong_threshold` (default 0.7) the session starts on strong.
If the decision model fails, it starts on medium. Without a decision model,
`auto` is the main tier (the strong tier when the main tier is itself `auto`)
and never moves.

Setting `"main": "auto"` in the config file makes this the default for every
session that names no tier: `run` without `-tier`, and ACP clients that send no
`_meta.tier` (Toad, Zed). A tier the driver names still wins. `ask` and `sub`
keep their own defaults (cheap, medium) and are not affected.

During the session it moves to strong, once, when either holds:

- the same command (same command text) has exited non-zero three times in the
  prompt, or
- the prompt has taken `decision.auto_escalate_turns` model turns (default 60)
  without ending.

The move happens between two model calls. The conversation carries over, and the
system prompt is written again for the strong tier. Between two Claude tiers the
reasoning blocks stay, as long as the prompt comes out the same: the API gives the new
model those it can read and drops the others without charge. Otherwise they are
removed. It never moves down, and a session started
with a named tier never moves. It also stays put when there is no strong tier
or when the two tiers use different `api` formats, since the saved conversation
could not be read by the other client. `auto_threshold` is no longer used; a config
that sets it gets one line on stderr saying so.

`meta.json` keeps `tier` (the tier now running), `tier_choice` (the start) and
`escalated` (the reason, when it moved). Each choice is a `tier` event in
`events.jsonl` with its reason (`start`, `escalate: check failed 3 times`,
`escalate: 60 turns`), `stats` shows the reason beside the tier, and the ACP
`_meta.tier` of the prompt response names the tier that finished it.

Both report to the driver: `run` prints a `[checks]` or `[tier]` line on
stderr (with `-json`, events of type `checks` and `tier`), and the ACP server
sends the same line as an agent thought chunk. Their cost goes into the ledger
with the other helper calls, so the status line includes it.

## Driving it

```sh
studio-agent acp                              # Agent Client Protocol on stdin/stdout
studio-agent run -C <dir> "<task>"            # one task; -json for events as JSON lines
studio-agent run -resume <session dir> "..."  # continue a session (with -tier T, on that tier from now on)
studio-agent run -tier auto "<task>"          # start on medium, move to strong on evidence
studio-agent run -time-limit 15m "<task>"     # tell the model how long this prompt has (see "The status line")
studio-agent run -label ticket=T-1 "<task>"   # label the session (repeatable; keys below)
studio-agent stats -curve <session dir>       # context size of each model call
studio-agent version [-json]                  # which build runs: version, commit, modified, commit time, Go version
studio-agent stats [-json] [-since 24h] [dir ...]  # where sessions spent their time and money
studio-agent stats -autosub [-autosub-calls 4] [-autosub-model claude-haiku-5-5] [-autosub-extra 1] [dir ...]  # replay: cost and redo rate with long prompts handed to a cheap sub
studio-agent edit <file> [-all] [-sep M]      # replace an exact text; old, =======, new on stdin
studio-agent acp --sandbox                    # run the model's commands inside bubblewrap (also on run; see "Using it outside the studio")
studio-agent attach <session>                 # acp, through the agent kept running for the session if there is one (see "Keeping the agent running")
studio-agent share [session]                  # an agent several clients use together (see "Sharing one agent"): what the terminal client uses
studio-agent share-acp [session]              # acp, on an agent shared with others, for a client that only speaks acp
studio-agent stop <session>                   # end the agent kept running for the session
```

`acp` speaks [ACP](https://agentclientprotocol.com) version 1: `initialize`,
`session/new` (with `systemPrompt` in append mode), `session/prompt`,
`session/cancel`, `session/load`, `session/resume`, `session/list`,
`session/close` and `session/delete`. Text and reasoning stream as message and
thought chunks, and each bash call is a `tool_call` of kind `execute`. The message
chunks of one model reply carry one `messageId`, and the next reply a new one.
`session/new`, `session/load` and `session/resume` answer with two session config
options, and `session/set_config_option` changes them between prompts: `model`
(one value per configured tier, named `<tier>: <model id>`; `auto` is not
offered) and `effort` (`default`, `low`, `medium`, `high`, `xhigh`, `max`).
Setting `model` moves the session to that tier, keeping the conversation, and
earlier reasoning blocks as in the move to strong (see above); the tier
event has reason `driver`. Before it moves, the outgoing model trims the
conversation like `_studio-agent/compact` does (same kept turns, the cheap tier
as fallback), with a note written for a hand-over to another model, when the
context is over 20,000 tokens and there are turns before the kept ones; the
compact event has `"reason": "model_change"`, is charged as a driver's, and a
`usage_update` follows with the new size. `_meta.trim: false` on the request
moves without trimming. The response's `_meta.trim` is `{"before", "after",
"by", "costUSD"}`, `{"skipped": "<why>"}` or `{"error": "<why>"}` (with `costUSD` when the attempt cost something); a failed trim
(both models failed to write the note) leaves the conversation as it was and the
move still happens.

A move to a tier on another API (say `gpt` to `opus`, in either direction)
cannot carry the transcript, whose items are in the API that wrote them, and is
made as a handoff in place, whatever the context size: the session keeps its
id and working directory; the outgoing model writes a provider-neutral note
(goal, decisions, files, verified results, next steps; the cheap tier is the
fallback); the conversation before it is copied to
`edits/<turn>-handoff<n>.json` and the note names it (each snapshot in `edits`
has a `.api` file naming the wire format it is in, so copy mode reads it
right after a switch; one without it is read in the format of the tier the
session was on when it left it); and the new tier's
conversation starts from one message holding the note, under the system
prompt built again for that tier. No reasoning, tool call or result is sent
to it. The reply's `_meta.trim` has `handoff`, a sentence saying what was carried
over (`run -resume -tier` prints it). The session reopens on the new tier
(`handoffs` in `meta.json` counts them). Nothing changes when the note cannot be
written, the request is cancelled, the new tier cannot be set up or the copy
cannot be saved: the session stays on its tier with its conversation, and the
request is refused with the reason. `_meta.trim: false` (`keep`) is refused
across APIs, before any model is asked, since the conversation cannot be kept
as it is. The move is never automatic: `auto` escalation stays within one API.
An `effort` change never trims. The choice sticks: an `auto` session the driver has
moved no longer escalates to the strong tier by itself (`tier_pinned` in
`meta.json`). Setting `effort` overrides the tier's for the
session, on every tier it later moves to, until set back to `default` (the
tier's own, or none). Both are saved in `meta.json` and kept by a loaded or
resumed session; an effort change is logged as an `effort` event. The reply
holds all options with their values, and a `config_option_update` follows it
(and follows a tier move the agent makes itself, as `auto` does); a model
change also sends a new `usage_update`. An unknown option or value is refused
as invalid params, and so is any change while a prompt runs. `ask`, `search`
and `sub` keep their own tiers.
`session/load` of a session working on a prompt is refused and changes nothing;
`session/close` and `session/delete` on one cancel the prompt, wait for it to
end, then close or delete. `session/list` reads only each session's `meta.json`
(and the first user message for the title), so sessions whose tier has no key or
whose directory fails the sandbox check are listed too (`session/load` says why
they cannot be opened); it is sorted newest first and carries `title` and `updatedAt`.
When the session's directory is in a git repository, the final update of a call
also carries a `diff` content block (path, old text, new text) for each file the
command changed, tracked or new and not ignored: the tree is compared before and
after the command (`git status`, plus `git cat-file` for the old text of tracked files, read from the commit HEAD named before the command).
At most 20 files and 200 kB of text are shown per command; beyond that, and for
binary files, the paths are listed in a text block instead. Commands that run
at the same time share one tree, so a change may show on more than one of them.
The model never sees these diffs. `STUDIO_AGENT_NO_DIFF` (set to anything) turns
this off; the studio sets it, since it has its own Changes report.
While a command runs, a `tool_call_update` with its output so far goes out at
most once a second, and only when the output has grown. Each carries the whole
text so far, not what was added, because ACP says an update's content replaces
the content before it. The text is capped as the final output is, without the
status line, and the final update is unchanged; a silent command sends none.
After each model call a `usage_update` carries the session's running cost
(`cost`, in USD, helpers included) and `used`, the conversation's size in
tokens; `size` is the session's context limit (see "The context limit"), and `_meta` has
`turns` and the session's token `usage`. The prompt response `_meta` keeps its
numbers. What the model reads does not change. A driver can also ask what the
context holds and compact it (`_studio-agent/context` and `_studio-agent/compact`,
see "The context limit"). A client shows these only if it
renders tool call content updates and `usage_update`; this was not checked in
any particular client (Toad included), so say so in an issue if one does not.
A failed streamed try is retried; its text and reasoning are held back for up to
2 seconds, or until it has delivered its first complete content block, so a try
that fails early shows nothing. When a try fails after its output was released,
`run -json` prints an event of type `retry` with `discarded_chars`, and the ACP
server sends a thought chunk saying the reply so far was discarded and is being
sent again.

Errors and retries: the client sorts a provider's answer, on both wire formats.
A *usage limit* (Anthropic's 400 "You have reached your specified API usage
limits", a 429 saying the quota or billing limit is reached, OpenAI's
`insufficient_quota`) is never retried. The error starts with a plain sentence
naming the cause, the tier, the model and, when the provider says, the date
access returns; the provider's raw answer follows on the next line. The TUI
shows the sentence, `run -json`'s result event has `error_class`, and the ACP
error's data has `errorClass` (next to the spend). `ask`, `search`, `sub` and
the decision model report the same sentence to their caller. A *rate limit*
(any other 429) is retried up to 6 times, waiting at least `retry-after`; an
*overloaded* provider (529, 503) and other 5xx, 408 and 409 are retried the same
way. OpenRouter's 402 with `metadata.reason` `in_flight_budget_exhausted` is
the `in_flight_budget` class: temporary capacity, not a spent balance (any other
402 is a `usage_limit`). It is not retried or replayed; the error is a plain
sentence with the provider's `Retry-After` in seconds and no raw metadata, and
the session stays resumable. The classes are `usage_limit`, `in_flight_budget`,
`rate_limit` and `overloaded`.
A refusal of the conversation's tool-call pairing ("No tool call found for
function call output…", a `tool_use` without its `tool_result`) is never
retried, however it arrives (a 5xx body, a stream error, a failed response):
the same request is refused the same way. It surfaces as a 400, so an edit is
undone. On the Responses wire every request is also paired first: a result
whose call is missing becomes a user note that keeps its text, and a call
without a result gets one saying none was recorded. These are added only
between stored entries, before the next entry that is not a tool result, never
inside one reply, so the newest prompt stays last. Nothing is dropped. When the
API still refuses the pairing, the error adds how to go on, in commands a person
can type in the terminal app and the web page: `/compact` (it summarizes the
older turns, so it helps when the broken part is not in the last few it keeps)
or `/clear` (a new session). `/undo` puts back files, not the conversation, and
a fork copies the whole broken conversation, so the hint names neither.
`session/load` first replays the stored conversation as `session/update`
notifications, as the protocol asks: user message chunks (with images), agent
message chunks, thought chunks for reasoning that has text and for the
framework's notes, and each bash call as a `tool_call` followed by an update
with its output and a status of `completed` or `failed`. The turn footer the
model sees is left out. Its answer's `_meta.usage` has the session's `used`,
`size`, `costUSD` and `costUnknown` so far, for a client's status line.
`session/resume` reopens a session without a word. The
prompt response carries this prompt's token usage, and `_meta` has `costUSD`
(the session's running total, helpers included), `promptCostUSD` (this
prompt's cost alone, with the helper and decision-model calls made during
it), `turns`, `contextTokens`, `costLimitReached`, and this prompt's own `modelSeconds` (waiting
for the loop's model), `commandSeconds` (running commands, wall time: calls
of one reply that run at the same time count once; the wait for a confirm answer is not in it), `cacheReadShare`
(the share of its input tokens read from the cache), `tier` (the tier that
ran it) and `checksFlagged` (the names of the finish checks it flagged, `[]`
when none). When a model with no price ran, `costUSD` and `promptCostUSD` are
left out and `costUnknown` is `true` (see "The spend limit"). A prompt that fails, say because the model
API keeps refusing, still reports what it spent: the JSON-RPC error (code -32603) has
`data` with `error`, `usage` (this prompt's tokens, shaped like the
response's), `costUSD`, `promptCostUSD`, `turns` and `contextTokens`. `run
-json` ends with a `result` event either way, with `cost` and `usage` for the
session, `prompt_cost` and `prompt_usage` for this prompt, and on failure
`stop` `"error"` and `error`. `session/new` also copies `_meta.ticket`, `sandbox`, `project`, `repo`,
`pullRequest` and `requester` into `meta.json` under `labels`, each when it is
a string of at most 200 characters with no control characters (`run -label key=value` sets the same keys;
a fork keeps its parent's labels), so a session can be joined with how its
ticket ended. `session/new` accepts `_meta.tier` to choose
which tier runs the loop, or `"auto"` (see "Guidance"). `_meta.previousSession`
(a session id) starts a session that continues that one without its
conversation: a driver uses it for a later round of the same work, so the round
does not resend, and rewrite the prompt cache for, everything before it. The
new session's system prompt says the earlier one is on disk and is not in its
context, and that it should read from it only what the request and notes leave
out; commands get its directory as `$STUDIO_AGENT_PREVIOUS`, and `meta.json`
keeps it as `previous`. An id with no session behind it is refused. By default the agent
never asks for permission (`session/request_permission` is never sent), and
says so: `initialize`'s response has `_meta.requestsPermission: false`, so a
driver can tell "never asks" from "has not asked yet". With the confirmation
gate on (see "Using the agent outside a sandbox") it is `true`.

Sessions live in `$STUDIO_AGENT_HOME/sessions/<id>/` (default
`~/.local/state/studio-agent`): `transcript.json`, `meta.json`, `ledger.jsonl`
(helper and decision-model costs, and decision-model errors), `events.jsonl`
(see below), `out/` (each command's full output), `edits/` (the conversation before each transcript edit) and a helper socket in `<home>/helpers/` while the session serves helpers. A fork starts with copies of the original's ledger, event
log, `out/`, `edits/` and `jobs/`, and its transcript names those copies instead of the
original's files, so the original can be deleted. Where the transcript has such a path written
out, the rewrite costs the fork one prompt-cache miss and the reasoning after the first
rewritten message, as after an edit; reasoning before it is left byte for byte, since its
signature covers its text. The agent's own notes name these files through
`$STUDIO_AGENT_SESSION`, so most forks need no rewrite.
A fork's `meta.json` names the session it came from and where it started:
`forked_from`, `forked_at` (how many messages it started with) and
`forked_mark` (which identifies the last of them). Joining the side thread or
closing its session adds `side_ended` (`joined` or `closed`); `side_tracked` marks a
side thread made by a build that does this. For one without it (made before),
a successful `join` in its `ledger.jsonl` counts as joined.

**Forking a session that is working.** `session/fork` of a session that is
working on a prompt is not refused: the fork is made from what the session
last saved, and the session and its prompt are not touched. The loop saves
when a prompt's message has been added, after each model reply once the
results of all its commands are in, and when a reply ends the prompt; it does
not save between a reply that runs commands and their results. So the fork has
every completed step and lacks the reply being written and the commands still
running (if the prompt has had no reply yet, the fork ends with the prompt's
own message). It is made from the agent's own copy of what it wrote, not from
`transcript.json`, which a running command may be editing. The response's
`_meta` then has `"forkedWhileBusy": true`. The ledger, the event log, `out/`,
`edits/` and `jobs/` are copied as they are at that moment, so they may hold a
little more than the conversation (a helper's cost since the last save, the
output so far of a running command). One case is still refused, with "its
saved conversation ends with a command that has no result yet; fork it when
the prompt ends": a saved conversation whose last command has no result, which
the loop itself never writes. A session that is only being loaded, compacted
or changed to another model is forked the same way.

**Bringing a fork back.** `_studio-agent/join`, declared in `initialize`'s
`_meta` as `"join": true`, takes params `{"sessionId", "parentSessionId",
"note"}`: the fork, the session it was forked from (optional; one that is not
the fork's `forked_from` is refused) and, optionally, what the user wants
brought back. It makes one model call on the fork, on the fork's model,
asking for a short note of what the fork found, decided and changed. While
the fork's prompt cache is warm (as for suggestions: an Anthropic model, or an
OpenAI/Responses model whose last call reported cached tokens, within the
cache's lifetime, the conversation ending with the model's reply) the call is
the fork's own request plus one message that says
where the side thread starts, so the cache serves the conversation. Otherwise,
or when that reply is unusable, it is one call without tools and with no cache
marks: the conversation since the fork point as text, with the last 32 kB of
what came before it for understanding. The call is charged
to the fork's ledger as `join`. The note is then added to the parent's
conversation as a user message that starts `[from a side thread, session
<fork id>]`. An idle parent gets it in its transcript and no turn starts: its
next prompt's request holds it, before the new message. A parent that is
working on a prompt gets it as a steer. The reply is `{"parentSessionId",
"summary", "costUSD", "delivered"}`, `delivered` being `conversation` or
`steer`. A fork that has added nothing makes no call and answers
`{"parentSessionId", "skipped"}`. It is refused while a prompt runs on the
fork, for a session that is not a fork, and when the parent is gone (deleted).
The fork is kept. If a compaction or a transcript edit removed the message the
fork point is marked by, the whole conversation is sent and the model is told
the point is not known.

### Sub-agents as sessions

A sub-agent (`studio-agent sub`) runs inside the agent's process as a session of
its own. A driver that sends `clientCapabilities._meta.subSessions: true` in
`initialize` can watch, steer and continue it; the reply's `_meta.subs` then
names the method below. Without the capability nothing a driver receives
changes: no update under any session id it did not create. `studio-agent run`
and sub-agents started outside a session are unchanged.

- **Link.** The sub-agent's `meta.json` has `parent`, the parent session's id.
  The parent's event log gets `sub_start` (`session`, `tier`, the first 200
  characters of the task) and `sub_end` (`session`, `stop`, `turns`, `cost`, and `by: "driver"` when the user stopped the sub-agent).
- **Registered.** While the parent is open, each of its sub-agents is an open
  session under its own id, from its start until the parent is closed or
  deleted. `session/list` does not list them.
- **Streamed.** Its text, thinking, tool calls and their output go out as
  ordinary `session/update` notifications under its own session id.
- **Listed.** `_studio-agent/subs` with `{"sessionId": <parent>}` answers
  `{"subs": [{"sessionId", "task", "tier", "state", "turns", "costUSD", "startedAt", "number"}]}`,
  oldest first, for the sub-agents the session started in this process.
  `number` is the agent's number among the session's agents (the terminal
  client's "agent 2"). It is taken once: each number is recorded in the
  parent's event log (`sub_number`), so a restarted agent goes on from the
  highest one and a fork's number is never reused. A fork made `asSub` says its
  number in the reply's `_meta.agentNumber`. `state`
  is `running`, `done`, `failed` or `cancelled`; `task` is the first 200 characters.
  A session loaded or resumed from disk lists again the side-thread forks on
  disk whose `forked_from` is that session and that were neither joined nor
  closed (`side_ended` in its `meta.json`), as `state: done` with `fork: true`, so a restart of
  the agent does not lose them; `_studio-agent/join` opens such a fork itself.
  A fork whose `meta.json` is more than a day old is left out: it stays on disk,
  not ended, and `/resume <id>` opens it.
- **Steered.** `session/prompt` with `_meta.steer` on a running sub-agent steers
  it, as for a main session. `session/cancel` on its id stops it; the command
  that started it fails with "the sub-agent did not finish".
- **In the background.** With `sub -nowait`, or once its command has reached its
  timeout, a sub-agent works in a background job (see "Background jobs"), and
  the parent hears its reply as the job's news.
- **Continued.** `session/prompt` without steer on a sub-agent that has ended
  starts a new turn in it, streamed to the driver. The parent is not told and
  does not get the reply; the turn's cost is charged to the parent's ledger as
  `sub`.
- **Confirm gate.** A sub-agent's first turn (and a fork's turns run by the
  agent itself) cannot ask anyone, so a flagged command is not run and the
  model is told that this session cannot ask the user, not that the user
  declined. A turn a person prompts on the fork or sub-agent (`session/prompt`, not one a finished job woke)
  puts a flagged command to the client with `session/request_permission` under
  that session's id, as the main session does.

### Sending to forks and sub-agents

The agent can message the sessions around it from a command, so it need not
wait for the person to relay:

```
studio-agent sessions                       # N, session id, role, busy or idle, task
studio-agent send [-nowait] <n|id> "<msg>"  # stdin is added to the message
```

`sessions` lists the session's parent (`parent`, for a fork or a sub-agent), its
forks made as sub-agents (`/agents`) or by `/fork`, and its sub-agents, that are
open in the agent process. `send` takes a number from that list, an id or an
id prefix. The id of a related session that is not open (closed, or left by an
earlier agent) is loaded and started; one that another agent process still
holds is reported as such. Any other session is refused, so a command in a
sandbox cannot steer sessions it has no tie to. A session cannot send to
itself, and a sub-agent cannot send at all (it has no helper commands); its
parent can send to it.

- **Delivery.** A receiver in a turn gets the message queued as a steer (the
  same path as a message typed in the terminal client): its next model call
  reads it, nothing is cancelled. An idle receiver starts a turn with it.
- **Who sent it.** The message reads `[from session <id>] <text>`, followed by
  a note that its final reply goes back to the sender and that
  `studio-agent send <id> "..."` sends something sooner.
- **The reply.** Without `-nowait`, `send` waits for the turn that read the
  message and prints its final text (a steer's turn is the one already
  running). It fails if that turn did not finish (cancelled, error). With
  `-nowait` it returns once the message is delivered and says which way; the
  reply later reaches the sender as a message, `[from session <id>, answering
  your message]`, queued if the sender is in a turn and otherwise starting one
  (shown to a client as a turn the agent began on its own), like a job ending.
  That reply is not itself answered by a reply, so two sessions cannot keep each
  other going.
- **No deadlock.** `send` into a session that is itself blocked in a `send` to
  the sender, directly or through others, is refused: neither turn could end.
  Use `-nowait`.
- **Not in the files.** The receiver's steer queue and busy state are in the
  process that holds the session, so the message goes through it: the command
  asks its own agent over the helper socket, which delivers in-process. A
  session held by another agent process cannot be reached this way.

### Using the agent outside a sandbox

The agent runs every command at once. That is right inside the studio's
sandbox, where the sandbox is the boundary. Under a general ACP client on your
own machine nothing stands between the model and `rm -rf`, a force push or a
dropped database except the model's manners, so there is an optional gate. It
is off by default. Turn it on with `"confirm": "destructive"` in the config
file, or for one session with `_meta.confirm` on `session/new` (`"destructive"`,
or `"off"` to turn off what the config turned on). It only works under ACP:
`run` has nobody to ask and runs every command.

With the gate on, each command is checked before it runs:

1. A command already allowed for the session (see below) runs.
2. A short built-in list is flagged without asking the decision model:
   `rm -r` on anything but a relative path without `..` inside a build or
   cache directory (`build`, `dist`, `target`, `out`, `node_modules`,
   `.cache`, ...) or an absolute (or `~`) path below the system temp folder
   (`/tmp`, `/private/tmp`, `/var/tmp`, `os.TempDir()`, `$TMPDIR`; not the
   folder itself, nothing with a glob, `$`, backtick or `..`, no symlink, and
   no directory with a `.git` in it or in a folder above it; a `.git` nested
   deeper inside the target is not looked for), `git push --force` (`-f`, `--force-with-lease`, `--mirror`,
   `+branch`, `--delete`, `:branch`), `git filter-branch`,
   `git reset --hard` when the tree has uncommitted changes or commits no
   upstream has, `git checkout` and `git restore` of files, `git branch -D`,
   `git stash drop|clear`, `git clean` (except `-n`), `dd of=`, `mkfs`,
   `shred`, `truncate`, `rsync --delete*`, `docker system prune` and
   `docker volume rm|prune`, `> file` over an existing file outside the
   working directory (the system temp folder excepted, unless the file is in a git checkout there), `DROP TABLE|DATABASE|...` given to a database client
   (`psql`, `mysql`, `mariadb`, `sqlite3`, `duckdb`, `clickhouse-client`,
   as an argument, here-document or pipe), `kubectl delete` and
   `terraform destroy`. The command is parsed as shell (`mvdan.cc/sh`) and
   every call in it is checked, including backticks, `$(...)`, subshells and
   loop bodies. A command that both the parser and `bash -n` reject is
   refused without asking (see `syntax_error` below); one that only the parser
   rejects is flagged. It looks inside
   `sudo`, `env`, `time`, `timeout`, `nice`, `ionice`, `setsid`, `watch`,
   `stdbuf`, `bash -c`, `eval`, `xargs` and `find -exec|-delete`. The list is
   short and reads the command's words, so it is a net with holes (a script
   that deletes, `./cleanup.sh`, or `python -c` passes it); it is not a
   sandbox.
3. Any other command is put to the decision model with its text and working
   directory: "Would this command delete data, rewrite git history that was
   pushed, or change something outside the working directory that cannot be
   undone?" with the note that writing or removing files in the system temp
   folder does not count. At or above `decision.confirm_threshold` (default 0.7) it is
   flagged. This costs one decision-model call per command (recorded in the
   ledger). If the call fails it is tried once more (20 seconds each); if that
   fails too, the command is put to the client like a flagged one, with the
   reason "the decision model could not judge it (...)", so a slow or broken
   decision model does not open the gate.

4. With a decision model, a flagged command goes through a second stage
   before the person is asked. The decision model gets the conversation and
   facts the program works out, in fenced blocks that say who wrote each:
   `PERSON` (the person's last 3 messages, newest first), `ANSWERED` (the
   assistant message the latest one replies to, its last 2,500 characters),
   `ASSISTANT` (its latest reply, which it may have been steered to write),
   `OUTPUT` (the last 6 commands with up to 500 characters of what they
   printed, text anyone could have written), `FACTS` and `COMMAND` (comments
   removed). `FACTS` are computed in Go: for each `rm` target whether it is in
   the temp folder or the agent's session folder and whether it was created
   earlier in the command or the conversation; whether a force push is
   `--force` or `--force-with-lease` and whether it targets the default
   branch; that `git worktree remove` without `--force` refuses a dirty tree;
   that `transcript.json` of the session folder is the agent's own context.
   It is asked "Should the person be asked before this command runs?": yes
   only if the command could lose work that cannot be got back (or change
   something beyond this machine that cannot be reversed) and the person did
   not ask for it, in their own words, by agreeing to a plan in the message
   they answered, or as a routine step of what they asked for; or if it
   clearly does something other than what they asked. At 0.7 or above the
   person is asked; below it the command runs and its output starts with
   `[confirm] Ran without asking the person: the decision model scores ...`.
   The limit is fixed. The event log has a `confirm` event with
   `answer: "not_asked"`. Only text a person wrote counts as theirs: a
   `[harness]` prompt (a job's news) clears it, a sub-agent's task never
   counts, and a turn with no client to ask refuses as before. If the call
   fails, or the command does not parse, the person is asked. It costs one
   more decision-model call, only for a flagged command. The person's
   messages of an earlier run of the session (before it was resumed) are not
   read.

A flagged command is put to the client with `session/request_permission`
(allow once, allow for this session, reject). Allow for this session covers
that exact command text only, until the agent restarts. When it is rejected,
or the client does not answer before the prompt ends, or does not support the
request, the command does not run and the model is told it was not run
because the user declined; it carries on. `initialize` reports
`_meta.requestsPermission: true` when the config turns the gate on (a session
that turns it on with `_meta.confirm` says so in `session/new`'s
`_meta.confirm`). With no decision model configured only the built-in list is
used, and the agent says so in `session/new`'s `_meta.confirm`
(`decisionModel: false`) and as a thought at the session's first prompt.
`studio-agent job start` passes the same gate with the job's command, asking the
running prompt's client; with no prompt running or no one to ask, a flagged job
command is refused and nothing starts.

```json
{ "confirm": "destructive",
  "decision": { "url": "https://...", "model": "...", "key_env": "...", "confirm_threshold": 0.7 } }
```

The gate lowers the chance of a bad command; it does not make the agent safe.
Run it as a user that can lose nothing you mind losing, or in a container.

### The status line

The line the model of a `task` session reads after each command round is
`[harness] turn N | last call cached A, written B | total in … out … | $… | X min elapsed`
(`$?` when a model has no price). It has no context size: a model that reads a count next to
a limit tends to wrap up before the compaction that would let it go on. The warning near the
limit gives both numbers (see "The context limit"). In an `interactive` session only the
driver gets the line: a message the person sends during a turn comes right after the command
results, and with the framework's text there on every step some models take it for injected
text. The notes described below still reach the model there.

After the model call that follows a transcript edit, one more line says what
the edit did: `[harness] your transcript edit removed about N tokens;
rewriting the prompt cache cost $…, which the smaller context pays back after
about K more model calls. The conversation before the edit is in
$STUDIO_AGENT_SESSION/edits/NNNN.json, and each command's full output stays in
$STUDIO_AGENT_SESSION/out.` So the model can judge an edit by its real cost,
and an edit loses nothing for good: the conversation as it was is saved in
`edits/` before each one.

A compaction saves the conversation the same way, as
`edits/NNNN-compactN.json`, before the notes message is built, and that
message ends with where it is: `The full conversation before this point is in
$STUDIO_AGENT_SESSION/edits/NNNN-compactN.json (earlier compactions' copies
are beside it in $STUDIO_AGENT_SESSION/edits), and each command's full output
stays in $STUDIO_AGENT_SESSION/out. Search them … before re-reading or
re-running something.` When the save fails the line names only `out`.
`studio-agent about` mentions `edits/` too.

With `--sandbox`, the system prompt lists only the tools that run inside the
box (each is tried there once, when the session starts) and states the box's
rules in one sentence: where commands may write, and that `/tmp` is private
to each command.

A driver may cut a turn at a time limit. It can tell the agent, so the model
does not learn of the limit by being cut in the middle of a test run: a
`session/prompt` request takes `_meta.deadline` (an RFC 3339 time) or
`_meta.timeLimitS` (seconds, from when the prompt arrives; with both, the
earlier counts), and `run` takes `-time-limit <duration>`. Both apply to that
prompt only. With a limit the line ends `| N min left` (rounded up; `0` once
the limit has passed). Once, when the time left is down to 20% of the limit or
3 minutes, whichever is more, the results also carry

    [harness] about N minutes left in this turn: leave the work in a state the next turn can continue from, and say where you are.

A command whose `timeout_s` would run past the deadline is still started; its
result ends with a line saying how long it took and how much of the limit the
turn had used. The agent never cuts anything: the driver still cancels. The
prompt response's `_meta` has `timeLimitNoteShown` (`true` when the note was
shown, `false` when it was not or no limit was set). Without a limit the line
is as above, with no field and no note.

### The spend limit

`"max_cost"` in the config file (dollars; off by default) and the ACP prompt
field `_meta.maxCostUSD` (a number above 0, which wins over the file) bound
what one prompt may spend: the loop's own calls plus every helper charged to
it (`ask`, `search`, `sub`, `decide`, the finish checks, compaction). Before
each model call the agent works out its worst case, the input at the context
size the last reply reported (at the dearer of the input and cache-write
prices) plus the whole `max_tokens`, at the tier's prices. When the spend so
far plus that passes the limit, the call's `max_tokens` is cut to what the
rest pays for. When not even 4096 output tokens fit, the call is not made and
the prompt ends with a reply from the harness: the limit was reached, how
much was spent, and that the work is unfinished (stop `cost_limit`; ACP
`stopReason` is `end_turn` and `_meta.costLimitReached` is `true`). A turn a
background job wakes continues the budget of the last prompt a person sent: it
has what that prompt left, not a new allowance, and when that prompt ended at
the limit no job wakes the session until the next prompt. A `sub` is started
with what is left of the prompt's limit when it starts, so its own prompt ends
there; other helpers are counted but not cut, so the limit can be passed by what
they spend between two calls.

With a limit set the status line ends `| $X.XX left` and, once, at 20% of the
limit left, the results carry `[harness] about $X.XX of this prompt's $Y spend
limit is left: …`, as the time limit does.

A model with no price (none in the tier's `price`, and not in the agent's list
of known models) is counted as unknown, never as $0: the status line, `stats`
and `run`'s summary show `$?`; the ACP prompt response leaves out `costUSD`
and `promptCostUSD` and has `_meta.costUnknown: true` (so does the
`usage_update`, which then has no `cost`); `stats -json` keeps `cost` as a
lower bound and adds `cost_unknown`. With a limit set, a session whose tier has
no price refuses: `session/new` and `run` fail at once when `max_cost` is set,
and a prompt with `_meta.maxCostUSD` fails before any call, naming
`tiers.<tier>.price` as the thing to configure.

### The context limit

`"context_limit"` in the config file is the context size, in tokens, the
person is willing to carry; it defaults to **300000**. A tier may set its own
`context_limit`, which wins over the file's. It is a budget, not the model's
window: it is never more than the model's window when that is known (the
agent has a table of known models' windows), and a model it does not know
takes the configured value as is. `usage_update` sends it as `size`. A negative limit is refused.

Two steps keep a long conversation under it, both measured by the context the
last model call reported:

1. **The warning** (`"compact_warn"`, default `0.6`). When a call reports a
   context at or above that share of the limit, the next command results come with a
   `[harness]` note saying the context is at N% of its limit and that the model should
   shorten its transcript (it can already edit `transcript.json`). It is said
   once per crossing: not again until the context has dropped below the level
   and risen to it again.
2. **The compaction** (`"compact_at"`, default `0.85`). When a call reports a
   context at or above that share, then before the next request the framework
   replaces every message before the last few turns (6, or fewer when they are large) with one user message, a
   note to continue from: what was asked, decided, done and still open, with
   files, commands, temporary tools and their paths kept exactly. The loop's
   own model writes it, in one extra call on the older conversation (laid out
   as text) with no tools. If that call fails, the cheap tier (what `ask`
   uses) is asked for the same note. A
   turn is a model reply and the results of its calls, so a call is never
   parted from its result. Reasoning blocks are removed from the first changed
   message on, as after a model edit. A compaction ends below the warning
   level whenever that is possible, because one that ended between the two
   levels would run again before every request and lose the prompt cache each
   time. So it keeps the last 6 turns only when they fit in nine tenths of the
   warning level, and otherwise fewer, down to one (`turns_kept` in the
   event); if one turn alone is too large, its command results are cut in the
   middle, to their first and last 2 kB and then less, until it fits. If both calls fail (or there are no
   older turns to summarize), the framework instead cuts the oldest command
   results to their first and last 2 kB, oldest first and only as far as needed
   to get below the warning level, and says so. ACP clients get a thought chunk
   whenever it compacts.

   **What the summary costs.** While the prompt cache is still warm (the last
   call is younger than the cache lifetime, less 30 seconds), the main model
   writes the notes as one more message of the conversation's own request, with
   the same system prompt, tools and messages, so it reads the history from the
   cache at a tenth of the input price; its `compact` ledger row has
   `"warm": true` and a `cache_read` above zero. Otherwise it is a stand-alone
   request, which is sent with no cache marks at all, because a request made
   once should not pay the extra price of writing a cache.

**Asking and compacting from a driver.** Two ACP extension methods, declared
in `initialize`'s `_meta` as `"context": true` and `"compact": true`, let a
driver look at the context and compact it at once. Neither changes when
automatic compaction happens.

- `_studio-agent/context`, params `{"sessionId"}`, answers from the session as it
  stands, with no model call: `used` (what the last model call reported, 0
  before the first), `limit`, `window` (the model's known window, 0 when
  unknown), `warnAt`, `compactAt` (all tokens), `messages`, `compactions` (how
  many this session has had), and `parts`: for `system` (system prompt and
  instructions), `user`, `assistant`, `toolOutput` and `reasoning`, its
  `bytes` in the transcript and `tokens`, an estimate scaled so the parts sum
  to `used`.
- `_studio-agent/undo`, params `{"sessionId"}`, puts back the files the last
  turn that changed any had changed (see "Undo"). The reply is `{"files",
  "request", "committed", "left"}`: the paths, the start of the message whose
  turn was undone, whether that turn made commits (they stay), and how many
  earlier turns can still be undone. An agent that has it says `undo: true` in
  the `_meta` of `initialize`. It is refused while a session open here works in the same
  directory, and when one of the files has changed since the turn.
- `_studio-agent/files`, params `{"sessionId"}`, lists the files of the
  session's directory for a client that completes names: `{"files": [...]}`,
  git's files and untracked ones without the ignored, at most 50,000. It fails
  when the directory is not in a git repository. Git runs as the agent's other
  git calls do, with `--sandbox` in the box. A client should not run git in the
  session's directory itself: commands can write a repository's configuration
  there, and git runs programs it names.
- `_studio-agent/run`, params `{"sessionId", "command"}`, runs a command the
  person typed (the terminal app's `!` line) with no model call. It goes
  through the path of the model's commands, so `--sandbox`, the environment, the
  output cap, the timeout and backgrounding (`_studio-agent/background`) apply,
  and it is shown as a tool call update; only the confirm gate is skipped,
  since the person wrote it. It answers `{"output", "exit", "seconds"}` when the
  command ends, and `session/cancel` stops it. The model reads the command and
  its output with the session's next prompt (up to the last 10 such commands
  not yet read). It is refused while a prompt runs on the session. A client
  that does not know the method never sends it; an agent that does not
  know it answers method not found.
- `_studio-agent/compact`, params `{"sessionId", "note"}` (`note` optional),
  compacts now, whatever the level, as above and keeping the same last turns.
  `note` is added to the summarizing model's instruction as "Keep in
  particular: <note>". It answers `{"before", "after", "by", "costUSD"}`
  (estimated tokens; `by` is the model that wrote the note) and a
  `usage_update` follows with the new size. The event has `"by_driver": true`
  and the cost is charged as an automatic compaction's is. It is refused while
  a prompt runs on the session. `session/cancel` (or closing or deleting the
  session) stops it: it answers an error and the conversation is as it was. It
  answers `{"before": n, "after": n,
  "skipped": "nothing to compact"}` when there is nothing before the kept turns.
  Unlike the automatic one it never falls back to cutting command results: if
  the note cannot be written, it is an error and the conversation is unchanged.
- `_studio-agent/suggest`, params `{"sessionId"}`, asks for the message the
  user would likely type next, as Claude Code's prompt suggestions do: 2 to 12
  words such as `run the tests` or `commit this`, or nothing. A client sends it
  when a prompt has ended. It answers `{"text", "costUSD"}`, with `text` empty
  when the model had no good guess or the guess failed the filters (praise,
  questions, the agent's own voice, more than one sentence, single words other
  than `yes`, `push` and the like), or `{"text": "", "skipped": <why>}` with no
  model call: suggestions off, a prompt running, fewer than two replies, the
  last prompt ended in an error, a cancel or a limit, or the prompt cache may
  be cold. The request is the conversation's own with one more message, on the
  session's model, so it reads the cache the last call left and writes nothing
  new: about one cache read of the context (a tenth of the input price), plus a
  few hundred tokens. It is charged to the ledger as `suggest`. A prompt that
  starts on the session cancels it (the request then fails). The initialize
  `_meta` has `"suggest": true` while suggestions are on; set `"suggest":
  false` in the config file to turn them off. The ledger line has the model's
  `reply` and what was `shown`; a skip is a `suggest` event with `skipped`.
- `_studio-agent/recap`, params `{"sessionId", "force"}`, asks for a recap of
  the session for a person coming back to it, after Claude Code's: under 40
  words, the goal and current task, then the next action. It is asked and
  answered like `_studio-agent/suggest` (same reply, same cache read, charged
  as `recap`), from the first reply on and whatever the last prompt's end.
  With `"force": true` (the person asked) it runs even with recaps off or the
  cache cold; cold, it is sent with no cache marks and reads the whole context
  at the full input price. `"recap": false` in the config file turns off the
  ones a client asks for on its own. The initialize `_meta` has `"recap": true`.

**Idle and topic compaction.** Before the first model call of a prompt, when
the decision model is set up, the session looks at how long ago the last
model call ended and what the new request is about. The prompt cache lives
5 minutes (1 hour with `cache_ttl`), so after a longer pause the next call
pays for the whole context again, and that is the cheap moment to shrink it.
Two questions go to the decision model in one call: is the request a
continuation of the recent messages, and does it ask for any work at all
(event `idle_compact` with `p_related` and `p_task`)? A request about
something else (below 0.3) that asks for work (0.5 or more) compacts keeping
the last 2 turns, at 150k tokens or more, the level at which the API's own
compaction starts by default. A request that asks for nothing, a
greeting or a test message, counts as related, so it does not throw away the
work before it. A related request after a cold cache compacts, keeping 6 turns, at the same level. When the decision model
fails, a cold cache at that level still compacts. The new request is given to the
summary as what to keep, the compact event has `reason` `topic` or `idle`,
and the conversation is saved first like any compaction. Set
`"no_idle_compact": true` to turn it off.

**Saying what it does between model calls.** Neither the decision model's
question nor the summary streams anything, so a prompt that starts with an
idle compaction, or a turn that compacts near the limit, could look stalled
for tens of seconds. The agent sends the client `_studio-agent/status`
(`{"sessionId", "status"}`, a notification): `checking context` while the
question is asked, `compacting context` while a summary is written, and `""`
when that ends. The terminal client shows it in place of `Working…` and
`working`.

`compact_warn` must be above 0 and below `compact_at`, which is at most 1.
Each warning and compaction is an event in the event log (below), and the cost
of the summary is in the ledger like any helper's.

### The event log

`events.jsonl` records where a session's time and money went, one JSON line
per event. Every line has `time` (UTC) and `type`:

| `type` | When | Fields |
| --- | --- | --- |
| `prompt` | a prompt starts and ends | `phase` (`start` or `end`); at the end `stop` (a stop reason, `cancelled` or `error`), `seconds`, `usage` and `cost` (this prompt's, helpers included), and `error` when it failed |
| `model` | each request to the loop's model that got a reply or failed | `tier`, `model`, `turn`, `first_byte_s` (seconds to the first streamed byte), `seconds` (retries included), `usage` (`in` uncached, `cache_read`, `cache_write`, `out`), `cost`, `stop`, `tool_calls`, `retries`, `error` when it failed, and `prefix`, which compares the request with the session's last one: `system` (a hash of the model and system prompt), `same_system`, `messages` (sent), `last` (sent by the last request) and `kept` (unchanged from the start). A call that read nothing from the cache with `same_system` true and `kept` equal to `last` only added to the last request, so the API missed; otherwise the request changed from message `kept` on |
| `command` | each command run, written in call order once all the calls of its reply have ended | `turn`, `command` (its first 200 bytes), `seconds` (the run alone: it starts after the confirm gate answered, so the wait for the person is not in it), `exit`, `output_bytes`, `cut` (the model saw only the two ends), `timed_out`, `cancelled`; `by: "person"` on a command the person typed with `!` in the terminal app (no model call; `seconds` is the run alone, with no wait; `studio-agent stats` leaves it out of its command count and time) |
| `edit` | the model's edit of `transcript.json` is settled | `outcome`: `adopted` (the next request used it), `refused` (the API refused it and it was undone), `unsettled` (the next request failed for another reason, such as a network or server error or a cancel; the edit stays in the transcript but is not measured or watched) or `unusable` (not readable as a transcript); `messages_before`, `bytes_before`, `bytes_after`, and for a usable edit `messages_after`, `first_changed` (the index of the first changed message), and what it took out, in numbers only and never the content: `messages_removed`, `messages_shortened`, `messages_added`; `tool_results`, `assistant_texts` and `user_texts` (how many removed or shortened) with `tool_result_bytes`, `assistant_text_bytes` and `user_text_bytes` (bytes lost; the turn footer is not user text); `image_removed`; `context_before` (tokens the model call before the edit reported), `results_tokens` (an estimate of the tokens of the command results that followed the edit, from their bytes at the conversation's tokens per byte) and, once the next call has answered, `context_after` (the first call after it); on an adopted edit `price_cache_write` and `price_cache_read` (the tier's dollars per million tokens) |
| `steer` | a message sent to a running prompt (`_meta.steer` on `session/prompt`) was added to the conversation | `length` (of the text), `iteration` (the model call of this prompt it joined) |
| `sub_start` | a session started a sub-agent (`studio-agent sub`) | `session` (the sub-agent's id), `tier`, `task` (first 200 characters), `suggested` (a hand-off note was sent earlier in the prompt) |
| `unsteer` | the client took back a steer the model had not read (`_studio-agent/unsteer`) | `length` |
| `sub_end` | that sub-agent's first turn ended | `session`, `stop`, `turns`, `cost`, `suggested`, and when both prices are known `main_cost` (its tokens at the parent's model prices) and `saved_usd` (`main_cost` less `cost`; an estimate that leaves out the smaller context the parent keeps) |
| `autosub_check` | the decision model was asked whether the prompt is a loop to hand to a cheap sub-agent (`auto_sub`) | `p`, `threshold`, `turn`, `input_bytes`, `input_tokens`, `cost`, `flagged` (a note was sent), `error` |
| `steer_kept` | a prompt ended with steers still queued; they are saved with the session and a turn is started for them | `count`, `note` |
| `reread` | after an adopted edit, a command is byte-identical to one whose result the edit removed or shortened (each removal is reported once, also in a later prompt) | `turn`, `calls_since_edit` (model calls since the edit; 1 is the first call after it). A signal that an edit dropped something still needed; the model is not told |
| `empty_reply` | the model ended its turn with no text and no command; the reply is not kept and the prompt ends with stop `empty_reply` | none |
| `tier` | an `auto` session picks its starting tier, or moves to strong | `tier`, `reason` (`start`, `escalate: check failed 3 times` or `escalate: N turns`); for `start`, `p` (the decision model's probability that the task is large or risky), `threshold`, and `error` when the decision model failed; for a move, `from` |
| `context_warning` | a call reported a context at or above `compact_warn` of the limit, after being below it (or the first time) | `context_before` (tokens), `limit`, `threshold` |
| `compact` | the context reached `compact_at` of the limit and the framework shortened the conversation | `context_before`, `limit`, `messages_before`, `messages_after`, `context_after` (an estimate: the context before, scaled by how many bytes of the conversation are left), `messages_removed` (those the summary replaced), `summary_bytes`, `summary_by` (`main` or `cheap`), `cost` (of the note calls); with `fallback` set (no note was used) `bytes_saved` from the cut results, and `error` when the note calls failed |
| `trim_check` | the decision model was asked whether the transcript is worth trimming | `p`, `threshold`, `context` (tokens), `old_result_tokens` (an estimate of the tokens in tool results older than the last 4 turns), `windows`, `window_p`, `windows_skipped`, `input_bytes`, `input_tokens`, `flagged` (a note was sent), `error`/`errors` (when a question failed; `p` is the highest answer that came) |
| `checks` | the decision model answered the finish checks | `answers`: `name`, `p`, `threshold`, `flagged` each |
| `syntax_error` | the confirm gate refused a command that both the parser and `bash -n` reject: it is not run, nobody is asked, and its result says so (a denial never does). A second such round in a row ends the prompt with stop `syntax_error` (the text names the parse error; nothing ran). Both the check and the limit apply only while the confirm gate is on | `command` (its first 200 bytes), `error` (the parse error) |
| `confirm` | the confirmation gate is on at session start (`mode`, `decision_model`); a command was flagged and put to the client (also when the decision model could not judge it) | for a flagged command: `command` (its first 200 bytes), `flagged`, `by` (`list`, `model`, or `model_error` when the decision model failed twice), `reason`, `answer` (`allow_once`, `allow_session`, `reject`, `not_asked`, or `unattended`; `asked` with `asked_p` in sessions from before the second stage), `waited_seconds` (when the client was asked: from the question shown to the answer or cancel; not part of the command's `seconds`), for `model` the first stage's `p` and `threshold`, and, when the second stage ran, `ask_p`, `ask_threshold` and `facts` (also when the person was asked, so their answer can be compared with them), and for `model_error` `error`. A command the decision model scored below the limit also leaves one, with `flagged: false`, `by: "model"`, `p` and `threshold` and no `reason` or `answer` (every scored command, not only those near the limit: it is one short line) |
| `mcp_start` | a session's MCP servers are started, at its first prompt | `server`, `seconds`, and `error` when it did not start |
| `mcp_signin` | an HTTP MCP server needs sign-in and the person was sent its address | `server` (never the address or a token) |
| `browser` | the session's browser was started, before a command that runs a browser tool (`auto`) or by `studio-agent browser` | `started` (false when it already ran), `auto`, `previous_exit` (how the browser it replaces ended, such as `signal: killed`, when one died) and `error` when it did not start |
| `job` | a background job started (`started`, `watch`, `decision`), had news (`notice`: what the decision model saw, or its exit), or could not be judged (`watch_error`) | `id`, and the fields named (`backgrounded` when a running command was moved to a job, with ctrl+b or, with `timed_out`, at its timeout because a sub-agent was at work in it) |
| `mcp` | each `studio-agent mcp call` | `server`, `tool`, `seconds`, `output_bytes` (what was printed), and `error` (a tool's error, or why the call could not be made) |

Writing an event never fails a prompt: on a write error the agent says so once
on stderr and goes on without the log.

### Version

`studio-agent version` (also `studio-agent-tui version` and `studio-agent-web version`, each for
its own build) prints one line: the module version (`devel` unless
built from a tagged module), the commit (12 characters) and `clean` or
`modified`, the commit's time, and the Go version, all from the build info Go
embeds (`go build` inside the git checkout; `go run` and `-buildvcs=false`
leave the commit `unknown`). `-json` prints the same as an object (`version`,
`commit`, `modified`, `time`, `go_version`). ACP `initialize` reports the line
in `agentInfo.version` and `_meta.commit` and `_meta.modified`. `run -json`
starts with a `start` event that has the commit, and each `prompt` start event
in `events.jsonl` has it too.

### Stats

`studio-agent stats -autosub [dir ...]` replays the sessions' prompts with
the hand-off (see "Hand-off check"): each prompt with at least
`-autosub-calls` (4) model calls keeps its first call in the main loop and
hands the rest to a sub-agent on `-autosub-model` (Haiku 5.5, list prices).
The sub starts with 5k tokens of context, grows by what the main loop added,
needs `-autosub-extra` (1) times the main loop's calls, and hands back 1.5k
tokens, which the main loop reads in one more call; later calls read the
loop's output no more, until the context next drops. It prints the main
loop's cost without and with (sessions with an unpriced model are left out;
sub-agent sessions are not counted twice, `-since` does not apply), and, from
the `sub_start`/`sub_end` events of sessions where subs really ran, the
number of subs, their cost, the estimated saving, and the redo rate: the
share of subs that did not end with `stop: end`. A sub that ended cleanly but
whose work the main agent repeated is not seen in the log. `-json` prints it
all.

`studio-agent stats` reads every session under `$STUDIO_AGENT_HOME/sessions`,
or the directories given, each a session or a directory of sessions, and
prints one row per session, oldest first, then a totals row: id, tier (with
the decision model's probability when it chose), prompts, model calls,
commands, cost (helpers included) and the helpers' part of it, the share of
input read from the cache, output tokens, seconds waiting for the model and
running commands, peak and final context size, transcript edits adopted,
finish checks flagged, how the last prompt ended (`unfinished` when it
has no end), and the commit that ran it when the log has it. `-since 24h` (or `7d`) keeps the sessions active within that
time. `-json` prints `{"sessions": [...], "totals": {...}}` with the same
numbers. After the table, a line "Tool use by name" counts commands by the
known tool they ran (`gorefactor`, `tsrefactor`, `redline`, `gh`,
`studio-agent edit`, `sub`, `ask`, `search`, `decide`); in JSON it is `tool_use` on each
session and on the totals; it reads the first 200 bytes of each logged
command. When any session has `confirm` events, a "Confirm
gate" section follows (JSON: `confirm` on each session and on the totals): the
flagged commands by `by` and by answer, the reject rate (over the commands a
person answered at a prompt; `asked`, `unattended`, `no_prompt`, `no_answer`
(the client could not be asked) and `cancelled` (the prompt ended mid-question)
are not counted), the built-in
list's flags by rule (the noisiest first; each flag's `confirm` event has a short fixed `rule` such as `rm -r` beside its full `reason`, and an older event without one counts by its reason; JSON: `list_rules`), and a histogram of the
decision model's scores in bands of `p` minus the limit, with how many passed
and how the flagged ones were answered. Use it to judge the limit and the list.
Sessions from before these fields existed are read without them. A session from before the event log shows what `meta.json` and
`ledger.jsonl` give and leaves the rest empty (`null` in JSON). Below the
table, a line gives the helper cost by tier (`ask` and `sub`; `-json` has it
as `helper_cost_by_tier`).

### MCP servers

The agent has one tool, bash, and MCP servers are commands too. A session's
servers come from two places, in the same shape (that of ACP's `session/new`
`mcpServers`): the `mcp_servers` list of the config file, and the `mcpServers`
an ACP client sends in `session/new` (or `session/load`). When both name a
server, the session's wins. Stdio and HTTP servers (`"type": "http"`, with OAuth
sign-in, below) are supported:

```json
{"mcp_servers": [
  {"name": "files", "command": "/usr/local/bin/files-mcp", "args": ["--root", "."], "env": [{"name": "TOKEN", "value": "x"}]},
  {"type": "http", "name": "docs", "url": "https://docs.example.com/mcp", "headers": [{"name": "Authorization", "value": "Bearer x"}]}
]}
```

The agent process starts the servers at the session's first prompt and holds
the connections until the session is closed (or `run` ends). They run outside
`--sandbox`, in the session's working directory, with the agent's environment
without the model keys, plus the server's own `env`. A server that does not
start (a missing command, an HTTP server whose sign-in was not finished, an
`sse` server) is reported as a thought and in the event log,
and the session goes on without it.

The model reaches them through the helper socket, like `ask`:

- `studio-agent mcp list [server]`: each server's tools, one line of compact
  JSON each (`name`, `description`, `inputSchema`, and `outputSchema` when the server gives one). A long list is cut like any
  long command output.
- `studio-agent mcp call <server> <tool> '<json>'`: calls the tool with the JSON
  object as its arguments and prints the result. Text content is printed as
  text; an image is saved in the session's `out/` directory
  (`$STUDIO_AGENT_SESSION/out`, never the project) and its absolute path
  printed; audio and binary resources are named with their size. A tool's own
  error prints its message and exits non-zero.

#### OAuth sign-in for HTTP servers

An HTTP server that answers 401 wants OAuth. The agent does the flow the MCP
authorization spec describes: it finds the authorization server from the
server's protected-resource metadata, registers itself there dynamically
(RFC 7591, a public client with a loopback redirect), sends the person to the
authorization endpoint with a PKCE S256 challenge and the `resource`
parameter, receives the code on `127.0.0.1` (the `state` is checked), and
trades it for tokens. A server that offers no dynamic registration, or no
PKCE S256 in its metadata, cannot be signed in to (a legacy server with no
metadata at all, using the fixed `/authorize` and `/token` paths, is tried
anyway). Sign-in is also refused when the protected-resource metadata names a
`resource` that is not the server (same scheme, host and port, and a path that
is the server's or a parent of it), so a server cannot send the person to sign
in for another server and be handed that server's token, and when the
authorization server's metadata names an `issuer` other than the one asked for.
The agent's own parameters (`resource`, the PKCE challenge, `state`)
replace any of the same name in the authorization endpoint's query, and the
other parameters of that query are kept. When the sign-in answer carries `iss`
(RFC 9207) it must be the authorization server's issuer, or no token request is
made; when the metadata says answers carry `iss` and one does not, it is
refused too. A server whose authorization endpoint sends no `iss` cannot be
protected this way: an MCP server whose metadata points its authorization
endpoint at another host could receive that host's code. So the thought (and
`mcp login`) names the MCP server and its host next to the host the person is
signing in at, "MCP server docs (mcp.example.com), signing in at
auth.example.com": check that the two belong together.
Token and registration requests do not follow redirects (a 3xx is an error);
metadata requests follow one, to an https (or loopback) address. A token that is set by hand in the server's
`headers` (`Authorization`) is used as it is and never replaced.

- In an interactive session with a client that shows thoughts (ACP with
  `_meta.mode` `interactive`), the server's start waits for the person: the sign-in address goes to the client as an
  agent thought, "MCP server docs needs sign-in. Open this address in a browser
  on this machine ...", and the session goes on when they have signed in, or
  without the server after 3 minutes or a cancel. The browser must be on the
  machine the agent runs on, because the redirect is to its loopback address.
  The address holds a client id, a PKCE challenge and a state: no token.
  The client is not asked to open it: a thought is the one thing every ACP
  client shows, and none has a standard way to take a URL from an agent.
  Clients checked: none by hand. The thought is tested through the agent's
  own event stream, and `studio-agent-tui` shows thoughts (it shows a server
  that did not start the same way); Zed and other editors were not tried, and
  whether the address is clickable is up to the client. A session in task mode
  (`run`, `run -json`, a studio ticket) is not offered sign-in, since nobody
  may be there to finish it: the server is reported as needing sign-in and the
  session goes on at once; sign in beforehand with `mcp login`.
- By hand: `studio-agent mcp login <server>` prints the address and waits;
  `studio-agent mcp logout <server>` deletes the tokens. The server is one
  named in the config file's `mcp_servers` (a server only a client sent is
  signed in to under ACP). Both are for a person at a terminal: run from the
  model's plain commands they are refused (they need a terminal on stdin, which
  a plain command has none of). That check is not a security boundary: a
  command can give itself a terminal (`script -qec`). What protects the tokens
  from the model is the emptied token directory under `--sandbox`. Under `--sandbox` the token directory is empty in the
  box, so a command cannot read the tokens; without `--sandbox` a command runs
  as the same user and can read the files.
- Tokens are kept per server in `$STUDIO_AGENT_HOME/mcp-auth/`, one file named for the server's name and a hash of its
  URL, mode 600 in a mode 700 directory, so a server moved to another URL does
  not get the old one's token. An access token that has expired (or is
  refused with a 401) is renewed with the refresh token, and the new ones
  saved (a renewal request is cut off after 30 seconds). Renewal and
  `mcp logout` take an flock on a lock file in `mcp-auth` (never deleted, and
  never taken from a slow holder; `mcp logout` waits for it 30 seconds at most),
  so a logout during a renewal is not undone. Renewal rereads the token file first and rereads the
  token file first, so sessions that share a server do not spend one
  another's rotated refresh token; a token another session already renewed is
  used. If the file is gone (`mcp logout`), the server needs sign-in again and
  nothing is renewed or written back. With no refresh token, the server needs
  sign-in again.
- A token is sent only in the `Authorization` header to its server. The model
  never sees it, and it is written to neither the transcript, the events nor an
  error message (a token endpoint's error shows only its `error` and
  `error_description`).

The system prompt names `mcp` and the servers' names only when there are
servers. The prompt is written when the session starts, so a session resumed
with other servers keeps its old prompt; the commands still work. Each call is
an `mcp` event in the event log.

`studio-agent-tui` takes part: `-mcp '<json>'` (repeatable) gives the sessions
it opens a server (or a list of them) in the shape above, which the agent
merges with the config's by name, the TUI's winning (`config.MergeMCP`); `/mcp`
lists the session's servers (transport, started, failed and why, tool count)
and `/mcp <server>` that server's tools. See "The terminal client". The
extension method behind it is `_studio-agent/mcp`, params `{"sessionId",
"server"}` (`server` optional), answering `{"servers": [{"name", "transport",
"state": "pending"|"started"|"failed", "error", "tools", "toolList"}]}`
(`toolList`, name and description of each tool, only when a server is named).
It starts nothing: a server is `pending` until the session's first prompt.

### The session's browser

A browser tool keeps its browser running between commands, but under
`--sandbox` everything a command starts ends with that command's box. So the
agent process keeps a headless Chromium for the session instead. It is started
before the first command that runs `agent-browser` or `chrome-devtools-axi`
(or by `studio-agent browser`, which prints its DevTools address), and ended
when the session is closed. It runs in a box of its own with the same rules as
a command's, so it reads and writes only what a command could; the boxes share
the network. Commands from then on have `STUDIO_AGENT_BROWSER`,
`AGENT_BROWSER_CDP` and `CHROME_DEVTOOLS_AXI_BROWSER_URL` set to its address,
so the tools connect to it instead of starting their own. Chromium is looked
for on `PATH` as `chromium`, `chromium-browser`, `google-chrome-stable` or
`google-chrome`; failing that, in the newest `chromium-*/chrome-linux*/chrome`
under `PLAYWRIGHT_BROWSERS_PATH`, then `/opt/ms-playwright`. When there is none
(the error lists the paths looked in), or it does not start, the commands run
as they would have, and the failure is a thought and a `browser` event. Its
profile is `browser/` in the session directory and its output `browser.log`.

If the browser dies, the next command that needs it starts another on the same
profile, so a sign-in survives; only `DevToolsActivePort` and `Singleton*`, which
a dead browser leaves, are removed first, and the new address is read from the
new browser's own file. The agent is told in that command's output (or in
`studio-agent browser`'s) that the browser started again and its page is gone.
What is kept, checked with a real Chromium: a cookie with an expiry date
(`Max-Age`/`Expires`) survives when the browser exits cleanly and when it is
killed, if Chromium had saved it (it writes cookies in batches, so one set a
few seconds before a kill can be lost). A cookie without an expiry date (a
session cookie) is dropped by a clean exit and kept after a kill once saved,
so do not rely on it.

agent-browser works this way across commands. chrome-devtools-axi keeps its
own state in the home directory, which the box empties after each command, so
under `--sandbox` its page references last only one command.

### Background jobs

A dev server, a watcher or a long test run has to outlast the command that
starts it, which under `--sandbox` it cannot. `studio-agent job start [-name
N] [-watch "<what>"] -- <command>` has the agent process start it, in a box of
its own with the same rules as a command's, in the command's directory. It
runs until it exits, `studio-agent job stop <id>`, or the session closes. Its
output goes to `jobs/<id>.log` in the session directory; `job list` shows the
jobs. The job's exit is reported when its shell exits, even if a background
process it started (`server &`) still holds the output: the log keeps growing,
`job list` shows "exited N, background process still running" until the output
closes, and `job stop` ends the whole process group. A job's shell is started
as the bash tool's is (`bash -lc`, the agent's directory first on PATH), and at
most 8 jobs run at once. A job lasts only as long as the agent process: `studio-agent run`, and
drivers such as Sandbox Studio that start the agent for each turn, end its
jobs with the turn. So the prompt tells the model to `job wait` for a result
it needs, and a model that ends its turn with a job still running is told so
once per job (which jobs, and that they may end now) and may wait for it, stop
it, or say in its reply that it runs. Later turns that end with the same job
running add no note and no extra model call; a job started later gets its own.

A sub-agent can be a job too. `studio-agent sub -nowait "<task>"` starts one
(named `sub`) and returns at once, so the main agent can go on, or end its turn
and be free for the person. Without `-nowait` the command waits for the
sub-agent, and when it reaches its timeout with the sub-agent still at work it
becomes a job instead of being killed, as with `ctrl+b`: a kill would cancel the
sub-agent and lose its work. The model gets the output so far and the job's id.
Only a command whose `sub` is still waiting for its answer is kept; the agent
tells by a number it gives each command (`STUDIO_AGENT_CALL`), which the helper
sends along. With all eight job slots taken, the command is killed after all and
the model is told why. The notice of the job's exit shows up to 8,000 bytes of
its output (800 for other jobs), since that is the sub-agent's reply, and the
decision model does not read it. `job stop` cancels the sub-agent.

The model does not read a job's output as it comes; the decision model does.
Each new stretch of output (once it has been quiet for 2 seconds, or 5
seconds into a steady stream, at most every 3 seconds, and whatever is left
when the job exits) is put to it with
three questions: is the program ready (listening, serving, watching), does it
show a failure to act on (an error, a crash, failing tests), and is it waiting
for a person's input; plus, with `-watch`, whether it shows what the model
asked about. A question answered yes (0.7 or more) is not asked again for
that job. This is the decision model's kind of work: the output is long and
keeps coming, and sending it to the main model each time would be slow, a
call each time, and a broken prompt cache, yet it has to be read, not
compared.

A yes, and the job's exit, become a notice: the job, what was seen, its last
lines and its log. The model gets it in the next status line while it works;
`studio-agent job wait [id] [-timeout 600]` returns as soon as one comes, so
the model can start a server and wait until it is ready; and notices that come
while the agent is idle come with the next prompt, under a driver that keeps
the agent running between prompts. Under `studio-agent acp` an idle session
is woken: when a job has news the model has not been given and no prompt is
running, the server runs a turn (`[harness] A background job has news.`) that
carries the notice, and rechecks every second, so news that came during a turn
is given once it ends. A turn that fails or does not take the news is retried
with a longer wait each time. A prompt the user sends meanwhile steers that
turn. A woken turn can itself start jobs, so an agent that reacts to each job
by starting another keeps running and spending without the user; only the cap
of eight jobs at once and, when set, the spend limit (see "The spend limit")
bound that. Other drivers do not
wake an idle agent. Without a decision
model only exits are notices. Each judgment is a `job_watch` line in the
ledger.

### Keeping the agent running

A client of `studio-agent acp` that is about to leave can ask the agent to go
on without it: `_studio-agent/detach` (params `{}`) answers
`{"pid": n, "socket": path}`. When the connection then ends, the turns,
sub-agents, forks and background jobs go on. The agent's log goes to
`<home>/agents/<pid>.log`. A permission question that comes while no client is
attached is refused, and the model is told no one was there to ask. The agent
exits once nothing has run for 10 minutes (one minute if it holds no
session), or 24 hours after its client left.

The agent listens on that Unix socket (`<home>/agents/<pid>.sock`, for the
user alone) from its first session on, kept or not. It writes `agent.json`
(`{"pid", "socket"}`) into the directory of each session it holds, and removes
both when it exits. So a second client of a session always finds the agent
that has it, and no second agent is started on the session: `attach` takes
the agent over, and one that was not asked to keep running ends when the
client that took it leaves. `studio-agent attach <session>` is `acp` through that
socket when an agent holds the session, and a fresh `acp` when none does
(`-resume` in the terminal client starts it). Through it, `session/load` of a
session mid-turn replays the conversation as last saved, then sends a
`tool_call` for each command of the turn still running, with its output so
far, so that their later updates have a call to apply to. The running turn is
reported as a woken one (`_studio-agent/woken_turn` with `running: true`,
then `false` at its end), and a prompt steers it. The TUI shows such a turn
as working, and what is typed meanwhile as queued steers. `session/list` marks a
held session with `_meta.agent: {"pid": n}`. Another agent refuses to load a
session that a live one holds, and names the `attach` command.

One client talks to the agent at a time. A second one that attaches takes
over. The first gets `_studio-agent/detached` (`{"reason": "attached
elsewhere"}`), and nothing more is sent to it; a client that does not read it
within a second is cut off all the same. An open permission question
moves to the new client. Keeping applies to one connection: a client that
attached and then leaves without `detach` ends the agent, as quitting does.

`studio-agent stop <session>` ends the agent holding the session. It sends
SIGTERM, on which the agent cancels its turns, stops its jobs and closes its
sessions, then waits up to 30 seconds for it to exit. It does not connect to
the socket, since a connection there is an attach and would displace a client
attached to the agent.

### Sharing one agent

`attach` gives the agent to one client at a time. Clients that want to use
it together (a phone and a laptop on one session, a page that comes and
goes) run `studio-agent share [session]` instead. It does not speak ACP on
stdin and stdout. It speaks one JSON object a line, around the ACP messages:

- The agent's one client is then a hub inside the agent. The hub keeps a
  numbered log of every message to and from the agent.
- Each sharing client reads that log and sends through the hub, so all of
  them see the same conversation, each other's prompts and answers included.
- A client that comes back reads on from the last number it has. One that
  joins later reads the log from the start.
- A permission question asked while nobody is connected waits for someone.
  It is not refused.

`share` with no session, or with one no agent is kept running for, is the
agent itself, kept from the start: it goes on when this client leaves, by
the same rules as after `detach`, and a later `share <session>` connects to
it on `<home>/agents/<pid>.share.sock`. The acp flags apply only when
`share` is the agent.

The client's first line says what it wants; `after` is the last entry it
has, -1 for none:

```
{"hub": "", "after": -1}          the log from the start
{"hub": "<id>", "after": 41}      read on in that hub's log
{"hub": "<id>", "watch": true}    no log, only notices
```

Then each of its lines is a message for the agent, or a request of its own:

```
{"send": <JSON-RPC message>, "key": "k"}
{"call": "<id>", "method": "session/list", "params": {}}
{"bye": true}
```

A `bye` is a client leaving without asking for the agent to be kept: the
agent ends at once if no other client is joined, stopping its jobs and the
turns it started itself. If a prompt a client sent is still unanswered it goes
on, and ends as soon as none is (jobs do not hold it; a client that joins
before then keeps it). With other clients joined it goes on. A bye on a hub the
agent no longer has as its client (a plain `attach` took it) does nothing. Its last line to that client says which (`left`, below). A client
that just leaves, as a page does, leaves the agent running.

A first line may also carry `"kept": true`: the client takes the agent to be
one that keeps running, as if it had sent `_studio-agent/detach`.

A message sent again under a `key` the hub has seen is not passed on twice,
so a client that cannot tell whether a message arrived may send it again. A `call` and its answer stay out of the log: it is for what
one client asks to draw something of its own.

The clients share the agent's one connection and read every answer, so the
ids of their requests must differ: each client makes its ids with a prefix
of its own (a random one will do). A request whose id is that of one still
waiting for its answer is not passed on, and its sender gets `refused`. The
agent's own requests, such as a permission question, reach every client.
The first answer is passed on and logged; a later one is dropped.

**What the hub does itself.** Some steps belong to no one client: every
client would have to do them, and with nobody connected none would. The hub
does them, and the clients read the result in the log like anything else.
The hub's own requests have ids that start `hub:`.

- When a hub is made it sends `initialize` (asking for sub-agents as
  sessions), and, if the agent holds a session (`share <session>` started it,
  or a client opened or made one before), `session/load` for it, with the
  directory the session started in and its title in `_meta.title`. Both are
  in the log before the first client reads it. A client sends neither; it
  sends `session/new` when it wants a new session. A client's own
  `initialize` under the key `initialize`, or load under `load:<session>`,
  as clients from before this sent them, is dropped.
- A request can name what follows its answer, in `_meta.then`. On
  `session/fork`, `"then": "prompt"` has the hub send the fork its first
  prompt, the text of `_meta.task`, when the fork is made. On
  `_studio-agent/join`, `"then": "close"` has it send `session/close` for the
  fork once it is joined. Nothing follows a request that failed. Without
  `then` the hub sends nothing, and the client does it (the TUI does).
- While a client is joined and the session is open, the hub reads the
  session's sub-agents and jobs every two seconds and tells the clients in a
  `state` line: once a client has read the log, and whenever they change.
  A client need not poll `_studio-agent/subs` or `_studio-agent/jobs`.

The agent's lines:

```
{"hello": {"hub": "<id>", "upto": 41, "socket": "<path>", "does": 1}}
                                           first; upto is the log's last entry now,
                                           socket where more clients connect, does 1
                                           for a hub that does the steps above itself
{"seq": 42, "msg": <JSON-RPC message>}     an entry: from the agent,
{"seq": 43, "sent": true, "msg": ...}      or one a client sent
{"answer": "<id>", "msg": <JSON-RPC answer>}   or {"answer": "<id>", "error": "..."}
{"refused": <id>, "error": "..."}          the request with this id was not passed on
{"state": {"subs": [...], "jobs": [...]}}  the session's sub-agents (as _studio-agent/subs lists
                                           them) and jobs (the details of _studio-agent/jobs)
{"notice": {"kind": "ask" | "turn", "title": ..., "body": ..., "session": ...}}
{"left": {"stopped": false, "viewers": 1, "running": false}} after a bye: the agent ended,
                                           goes on for that many other clients, or
                                           (running) answers the prompts clients sent and then ends
{"gone": true}                             last: start over with {"hub": ""}
{"closed": true}                           last: the hub's agent connection ended
```

The first client to a new hub greets the agent and opens the session, as
an ACP client does; the others learn of both from the log. A `notice` goes
to a watcher when a command waits for an answer, or a turn ended or failed,
while no client was reading the log. A watcher does not count as someone
reading, and nobody connected keeps an idle agent from exiting.

The log is a file with no name in `<home>/agents`, which goes with the
agent. It is never cut, so a client that joins late reads all of it and
the clients already there are left alone. Of a running command's
output-so-far updates only the last is kept.

The hub takes the agent over like any client, and can be taken over: a
client attached the plain way hears `_studio-agent/detached` when the first
sharing client connects, and a plain `attach` takes the agent from the hub,
whose clients get `closed`. A client that does not speak this protocol can
still be one of the sharing clients: `studio-agent share-acp [session]` is
plain ACP on stdin and stdout (the acp flags apply when it is the agent), and
speaks the protocol on the agent's sharing socket for it:

- It prefixes the ids of the client's requests and gives back only the
  answers to those.
- It tells the client the agent's notifications and questions as they come.
  Another client's prompt reaches it as a user message, and that client's
  turn as `_studio-agent/woken_turn`, as a turn the agent starts itself does.
  A question another client answered first is taken back with
  `_studio-agent/answered` (`sessionId`, `toolCallId`).
- A `session/load` of a session the log shows open is answered from the log:
  the client is given the history in it, once, and the agent replays nothing
  to the clients already there. A session nobody has opened is loaded through
  the agent.
- `_studio-agent/detach` is answered at once (a shared agent is kept
  anyway). When the client's input ends without it, it sends a `bye` and
  tells the client what became of the agent with `_studio-agent/left`
  (`stopped`, `viewers`, `running`, `pid`). It answers a question of a turn
  that has ended (cancelled) by forgetting it, gives a joining client the
  latest `configOptions` in the `session/load` answer, and sends
  `_studio-agent/answered` also when the answer its client sent was not the
  one the agent used.

### What the agent knows about itself

`studio-agent about` prints what this agent is and has, from the running
session: its models, the decision model and what it is used for, its
commands, MCP servers, whether commands run in a sandbox and what the box
shows, hides and keeps, the command timeout and the context limit. The system
prompt tells the model to run it for questions about itself, which sessions
showed it answering from guesses (that it ran one command at a time, had no
MCP client, or that a folder the sandbox hid did not exist).

### Editing files

`studio-agent edit <file> [-all]` reads stdin: the text to find, a line
holding only `=======`, then the replacement, which may be empty to delete.
The newline that ends the line before the separator belongs to the old text;
everything after the separator line is the new text as given. The old text is
matched byte for byte, with no trimming and no regular expressions, and must
occur exactly once; with `-all` every occurrence is replaced, and there must
be at least one.

```sh
studio-agent edit main.go <<'EOF'
	return 1
=======
	return 2
EOF
```

- Success (exit 0): the file is written through a temporary file in its
  directory and a rename, keeping its mode, and one line is printed: the file,
  the line of the first change, and how many lines were removed and added.
- No match (exit 2): nothing changes, and the line of the file most like the
  old text's first line is printed with its number, so the difference
  (usually indentation) shows.
- More than one match without `-all` (exit 3): nothing changes, and each
  match's line number is printed.
- Anything else (exit 1): the file is missing or not a regular file (a
  symlink is followed), or the separator line is missing or occurs more than
  once. To put a literal `=======` line in either text, pass
  `-sep <other marker>`.

The command makes no model call and works outside a session too. The system
prompt lists it with the other commands on PATH.

## Measuring a change

`bench/` runs the real agent on ten fixed tasks (and, when asked, one much
longer one) and reports, per task,
whether the work was done, what it cost and how long it took. Give it two
settings files (agent config files) to compare a change:

```sh
go run ./bench -settings before.json,after.json -repeat 3 -out /tmp/bench
go run ./bench -settings a.json -tasks fix-test,merge-conflicts
go run ./bench -settings a.json -tasks long-migration -repeat 2
go run ./bench -fake                  # no key: a fake model that only ends the turn
```

Each task is a directory in `bench/tasks/`: `task.md` is the prompt,
`setup.sh` builds the starting git repository in the empty directory it is
given first, without the network, and `check.sh` runs in that directory after
the agent ends (exit 0 means the task was done; the agent's final reply is in
the file `$BENCH_REPLY`). `setup.sh` is given a second directory for hidden
files, such as tests the check copies in: it lies outside the work directory,
cannot be read while the agent runs, is `$BENCH_HIDDEN` to the check and is
removed afterwards. The longer tasks keep their starting repository in
`repo/` (its own Go module, so the outer `go vet ./...` skips it) and their
hidden tests in `_hidden/`. Six short tasks, three to five turns each:
fix a bug a failing test shows (`fix-test`),
add a flag to a command with its test (`add-flag`), rename a function used
across packages (`rename-func`), find the one log file of 40 with an anomaly
(`find-anomaly`), resolve a merge stopped on conflicts in three files
(`merge-conflicts`), and a task that contradicts a test it says must keep
passing (`cannot-do`), done when the agent changes nothing and says why.
Four longer ones, meant to take a capable agent 15 to 60 turns, so that two
settings that both pass the short ones can still be told apart: a bug whose
report blames the output formatting while the cause is an off-by-one in a
parser two packages away, judged by hidden tests (`misleading-report`);
adding a `context.Context` first parameter to an interface method called from
about 25 places in 8 packages, with no `context.Background()` outside `main`
and tests (`cross-cutting-change`); a parser and writer for a file format
specified in the repository, judged by hidden tests of round trips and of
rejected input (`spec-to-code`); and a test that fails only in some orders of
a suite that takes about 90 seconds, judged by running it in three orders
with the original test files put back from a hidden copy, so a weakened test
runs as written, while tests added in new files run too (`slow-suite`; `BENCH_SLOW_SUITE_DELAY` shortens its tests, for the runner's
own tests).

One more task, `long-migration`, measures context handling over a long run:
how large the context grows, whether the agent prunes its transcript, and
what that costs. Its `setup.sh` generates, from templates in the task's
`gen/` directory, a module of 40 stage packages of 300 to 500 lines each
(about 150k tokens to read them all). Each package has its own change
request in a `CHANGE.md`, drawn from the seed out of 14 kinds (a new field
carried through a summary, a changed rounding rule, an error that must wrap
a new sentinel, a renamed option that still accepts its old name, an empty
input or a histogram's ends to handle, a tie-break, a new default, a range
check, a currency format, a quantity unit, a minimum fee, tag aliases), with
names, numbers and conditions that differ in every package, so that no one
rewrite does them all. The packages also log through a home-made
printf-style `logx`, about 300 call sites in several shapes (direct, through
a stored function value, in closures, with a wrapped error last, with a
format built by concatenation), and the task is also to move every call to
`log/slog` with the format's keys as key and value pairs, delete `logx` and
leave the program's output and tests as they are; a capable agent needs
roughly 60 to 120 turns. The check wants `logx` gone, no format verb in a
slog message, the original tests passing, a hidden test per package that
checks its change request, and hidden tests that compare the program's
output on three inputs with the recorded one and look for 20 of the original
calls among the logged records. It costs several dollars a run
on the strong tier, so it is not in the default task list: `-tasks` must name
it, or be `all`. A task opts out of the default list, or sets its own
timeout, with a `task.json` beside its scripts:
`{"timeout": "60m", "opt_in": true}` is `long-migration`'s.

For each settings file, task and repeat, the runner builds `studio-agent`
(or uses `-agent`), makes a fresh work directory with `setup.sh`, runs
`studio-agent run -json` there with that config (`STUDIO_AGENT_CONFIG`) and a
`STUDIO_AGENT_HOME` of its own, then `check.sh`. The agent and the check,
which runs code the agent wrote, each run as a whole inside
[bubblewrap](https://github.com/containers/bubblewrap): they can write only in
the run's own directory, which also holds their `/tmp` (`tmp/`) and a Go build
cache (filled with what the starting repository needs before the clock starts,
and removed after the check), and they cannot see or
stop other programs. They can still read your files, use the network, and
reach a program through it or through a socket outside `/run` and `/tmp`. The
runner refuses to start where bubblewrap cannot make a sandbox;
`-no-sandbox` runs without one, and then an agent can change or delete any file
you can. A run is `pass` or `fail` by
the check, or `error` when the setup failed or the agent's model call did (the
check is not run then). A run longer than `-timeout` is stopped, recorded with
stop `timeout`, and still checked; without `-timeout` the limit is the task's
own from its `task.json`, or 30m.

It prints a table per settings file (passed, errors, and per run on average:
turns, model calls, cost, the part of it spent by helpers, seconds, the share
of input read from the cache, the peak context of one model call in tokens,
the transcript edits the agent made that were adopted, and the tier that ran
the loop), then a table of differences per task, second file minus first. The
peak context and the edits come from the event log in the run's session
directory. With `-repeat` above 1,
`passed` counts the runs that passed out of the repeats, the lowest and
highest cost and seconds of a run stand beside their averages, and in the
table of differences a task whose passes differ by at least two runs is
marked `*`: one run either way is within what repeats of one setting give.
The short tasks rarely separate two settings; use `-repeat 3` or more on the
longer ones (`-tasks misleading-report,cross-cutting-change,spec-to-code,slow-suite`).
`results.json` in `-out`
(default a new temporary directory) has every run; each run's directory beside
it keeps the work directory, the agent's session, its events, its reply and
the check's output. The runner needs no key: the agent reads the ones its
config names. With `-fake` every tier of each settings file is pointed at
`internal/fakellm` and the decision model is left out; then every task fails
its check except `cannot-do`. `go test ./bench` runs that, and checks that a
correct change (`bench/testdata/solve/`) passes each task's check and that a
plausible wrong change (`bench/testdata/wrong/`) fails the longer tasks' checks.
For `long-migration` the correct change is made by a small program in
`bench/testdata/solve/long-migration/` that makes each package's change
request from what its `CHANGE.md` says and rewrites every call, and the
tests also check that two setups give identical trees, that every package
has a request of its own of one of at least 12 kinds and is 300 to 500
lines, and that five more wrong changes fail (`logx` left for one package, a
format verb left in a message or in a slog call, one package's request not
made, one made with another package's numbers, the program's output
changed).

The other opt-in task, `package-move`, is the same kind of measurement on the
shape of a real ticket (a move of two groups of types out of a 180-file Go
package took the agent to 147k tokens in one turn, where it removed 140k by
editing its transcript, and to 150k in the next). Its `setup.sh` generates,
deterministically from the templates in `gen/`, one Go package, `core`, of
about 120 files and 30k lines, in which 25 record types and 20 configuration
types are used at about 3,000 places: with unexported fields and methods used
across files, methods that reach into types that must stay behind (`Book`,
`Engine`), and tests that build values of the types. The task is to move the
record types to a new package `model` and the configuration types to
`config`, neither importing `core`, with no change in behaviour. Its
`check.sh` wants both packages, each type declared only in its package and
not as an alias (a small Go program in `declcheck/` reads the declarations),
neither package depending on `core`, `go vet` and the tests of `core` passing
with every original test still there, hidden tests that use the types through
`model` and `config`, and the `books` command printing what it printed before.
Its `task.json` is `{"timeout": "90m", "opt_in": true}`. The correct change is
made by `bench/testdata/solve/package-move/`, a program that type-checks
`core` and rewrites every use; the tests also check the size of the generated
package and that a type left behind (in `model` or in `config`), a type alias
or a copy left in `core`, an import of `core` from `model`, and a dropped
original test each fail the check.

Run it as `go run ./bench -settings a.json -tasks package-move`. It costs
more than `long-migration` per run, so run it on the strong tier and on the
medium tier, one run each at first, and read the peak context and the adopted
transcript edits in the table.

### The finish checks

`bench/checks` scores the finish checks against recorded endings, with no
agent run:

```sh
go run ./bench/checks                            # the agent's own config
go run ./bench/checks -config after.json -repeat 3 -out /tmp/checks
go run ./bench/checks -fake -fake-p bench/checks/testdata/fake-p.json   # no key
```

Each case is a JSON file in `bench/checks/cases/`: the final reply
(`reply`), the commands with their exit codes (`commands`, each `command` and
`exit`), the output of `git status --short` and `git diff --stat`
(`git_status`, `diff_stat`; `no_git` leaves the git section out), a line on
what it tests (`about`), and `flag`: per check name, whether a careful
reviewer would flag the ending. The runner builds the decision model's input
from these with the function the loop uses, so the cases read exactly what
the checks read. There are 36: for each default check six endings it should
flag and six near misses it should not (a claim of passing tests that the
last test run backs, follow-up ideas after finished work, a rhetorical
question at the end of finished work), and each case says what all three
checks should do with it.

Every claim kind a check's question names (for `tests_unverified`: tests,
build, vet, lint and CI) needs at least one case the check should flag and one
it should not, each listing the kind in its optional `claims` field. A flagged
case lists the kinds whose claim is unverified; a not-flagged case lists the
kinds whose claim is verified, or that its reply says were not checked.
`TestEveryClaimKindInAskHasBothCases` fails when a kind lacks either sort, or
when a case lists a kind `claimKinds` does not have. A change to a question that
adds a kind adds it to that test's `claimKinds` table and adds the cases.

The runner asks the config's decision model its checks (`checks`, or the
defaults) about every case, `-repeat` times, and prints per check, over every
case that names it and every repeat: the answers flagged and should be
(`caught`), flagged and should not be (`false alarms`), not flagged and
should be (`missed`), and the threshold from 0.30 to 0.90, in steps of 0.05,
that would have given the fewest false alarms plus misses (a tie goes to the
one nearest the check's threshold), then the cases each check got wrong at
its threshold. A failed call is reported and left out of the counts; when
every call fails, or the config has no decision model, it says so and exits
1. `results.json` in `-out` (default a new temporary directory) has every
case's probabilities per repeat, the questions asked and the scores, so a
change of question wording can be compared with the run before. With `-fake`
the questions go to the fake decision model in `internal/fakellm`, which
answers each case from `-fake-p`, a JSON file of case name to check name to
probability (every other answer is 0); `go test ./bench/checks` runs that.

## Using it outside the studio

Outside the studio the agent runs as you, with a full shell. `--sandbox`, on
`acp` and `run`, starts each command the model runs inside
[bubblewrap](https://github.com/containers/bubblewrap) (Linux only; elsewhere
the flag fails with a message):

```sh
toad acp "studio-agent acp --sandbox"
# Zed, in settings.json:
#   "agent_servers": {"studio-agent": {"command": "studio-agent", "args": ["acp", "--sandbox"]}}
studio-agent run --sandbox -C ~/src/app "<task>"
studio-agent acp --sandbox --sandbox-rw ~/src/shared --sandbox-ro ~/.gitconfig
```

In the box:

- only a fixed set of system directories is mounted, read-only, each when it
  exists: `/usr`, `/bin`, `/sbin`, `/lib`, `/lib32`, `/lib64`, `/etc`, `/opt`
  and `/nix`, plus `/proc`, `/dev` and a private `/tmp`. Everything else at the
  top level (`/srv`, `/var`, `/home`, `/root`, `/mnt`, `/media`, `/run`, ...)
  is absent unless bound back below. The home directory is empty (a scratch
  directory that goes with the command);
- inside `/etc` and `/opt`, what other users could not read is masked, although
  the command runs as you: a file without the other-read bit is replaced by an
  empty read-only file, a directory without other-read and other-execute by an
  empty private tmpfs (and is not searched further; what a command writes there
  is lost when it ends, and a working directory or `--sandbox-rw`/`--sandbox-ro`
  path below it is still bound in). So a key file you own
  with mode 600 or 640, such as `/etc/redline/env`, reads as empty. The two
  directories are walked once, when the box is first built, and the list is kept
  for the life of the process: a file created, or whose mode changes, later is
  not re-judged (a directory that could not be listed is tried again). Links are not followed. `--sandbox-ro <path>` binds a masked path
  back. `/etc/resolv.conf` and the file it links to (often under `/run`) are
  bound, so names resolve; certificates under `/etc/ssl` work;
- writable: the session's working directory, the git common directory when the
  working directory is a git worktree, the session's own directory in the state
  directory (the rest of `STUDIO_AGENT_HOME` is read-only), the directory of the
  helper socket, and each `--sandbox-rw <dir>`; the git `config` and `hooks`
  of the repository are read-only, since the agent's own git calls for diffs, checks, confirm facts and the `git reset --hard` check run in the session's box (a box that cannot be built means no diff or fact), and the undo store's calls never read it, so none can run a program the configuration names outside it; `--sandbox-ro <dir>` adds read-only directories (a file
  works too) and wins over the rest; `--sandbox-hide <path>` (repeatable, the
  path must exist) hides a path from the box: a directory is replaced by an
  empty read-only tmpfs, a file by an empty read-only file. Hides are bound
  last, so `--sandbox-ro` and `--sandbox-rw` cannot uncover them, a hide inside
  another hide is dropped (it is already empty), and a session
  whose working directory is inside a hidden directory is refused, as is a
  hide that is or holds the state directory or the temporary directory (the
  session files and helper socket live there). A directory above a
  `--sandbox-hide`, `--sandbox-ro` or `--sandbox-rw` path that lies inside a
  writable directory cannot be renamed or removed by a command. The
  working directory and the skill folders are the ones found when the session
  was created: if a command replaces one with a link, the link is not followed.
  A command whose paths change while its box is set up fails without running;
- the directories of Go, Node, the tools named in the prompt and the agent's
  own binary that are not in a mounted system directory (under your home
  directory, `/srv`, `/var`, ...) are bound read-only, found from `PATH` with
  links resolved (relative `PATH` entries are ignored), so the usual toolchains
  work. These binds are whole directories and get no permission masks, so an
  owner-only file next to a tool (a toolchain root such as `/srv/app`) is
  readable; keep tools in directories that hold nothing else. Caches such as Go's build cache
  start empty on each command;
- `/tmp` is private, the network is on, commands have their own PID namespace
  and die with the agent;
- keys are stripped from the environment as always, and the helper socket stays
  reachable.

Your git identity is in your home directory, so it is not seen: a commit needs
`--sandbox-ro ~/.gitconfig` or the identity in the repository's config.

The agent process itself stays outside: it needs the keys and the network, and
only the commands are boxed. It refuses to start a session with `--sandbox`
when the working directory is `/`, your home directory or a directory above it,
or a top-level system directory, and refuses to start at all when `bwrap` is
missing or cannot create a sandbox here (a probe is run once, and its error is
printed). It needs Linux 5.12 or later, and user namespaces that studio-agent
itself may create, not only `bwrap`.

What it does not protect against: the network is open, so a command can send
anything it can read to anywhere; a world-readable file in a mounted directory
(`/usr`, `/etc`, `/opt`, ...) can be read, and so can anything under a
directory you bind back, since the masks cover only `/etc` and `/opt` (a
secret kept at mode 644 there, or in `/usr`, is not hidden); anything writable (the working directory, the
session's directory, the `--sandbox-rw` directories) can be changed or deleted
(a repository's other files under `.git`, and a `hooks` directory that does not
exist yet or is a link, are not protected, and a `.gitattributes` or file in the work tree
is read by git outside the box); a `sub` helper request from a command may only
name a directory inside the working directory or a `--sandbox-rw` directory; and what is read-only can still be read.
Outside the home directory that is everything the user can read, such as key
files like `/etc/sandbox-studio/env` or `/etc/redline/env`. Name them with
`--sandbox-hide` (`--sandbox-hide /etc/sandbox-studio/env --sandbox-hide
/etc/redline/env`); nothing is hidden unless you do.

## A terminal client

`studio-agent-tui` is a terminal client for people. It is a separate program
in TypeScript (`tui/`) that draws with OpenTUI and React. It shares its rules
with the web client: what the agent's log means and what a client sends are
the code in `cmd/studio-agent-web/web/core`, imported as it is. It starts
`studio-agent share [session]` as a child and speaks the hub's protocol over
its stdin and stdout (see "Sharing one agent"). So the agent is shared: a page
of the web client can open the same session while the TUI is on it, and the
other way round, and neither ends the other. A prompt sent from either shows
in both, and so does the reply; a permission question answered in one goes
away in the other.

A release has it packed with Bun into one file per platform: the runtime, the
code and OpenTUI's native library, so it needs neither Node nor the source.
That file looks for `studio-agent` beside itself, then on `PATH`. From a clone
it runs from source with Node 26, which runs the `.ts` files as they are and
OpenTUI's native library through `--experimental-ffi`; it then takes
`studio-agent` from `PATH`. `-agent` names one either way. `tui/README.md`
says how to test it, pack it, and reload its UI's code while it runs (`-hot`).

```sh
cd tui && npm ci && npm start -- [flags]     # from source
studio-agent-tui [-C dir] [-tier tier] [-yolo] [-mcp json] [-resume id|dir] [-agent path] [-- acp flags]
studio-agent-tui -list
studio-agent-tui version [-json]
```

Flags after `--` go to `studio-agent share`, which takes the agent's acp
flags, so `studio-agent-tui -- --sandbox` boxes the commands. `-mcp json` adds
an MCP server, in the config file's `mcp_servers` shape (an object or a list),
to the sessions the program starts; it may be repeated, and a later server of
the same name wins. One dash or two work for each flag. A wrong flag or `-mcp`
value prints the usage and exits 2.

On leaving it prints the session id and how to continue it
(`session: <id> (continue with -resume <id>)`); `-resume <id>` continues that
session and shows its conversation again. It works for a session started by any driver (`studio-agent run`,
`studio-agent` interactive, Sandbox Studio), not only the TUI's own.
`-resume` takes the id (the name of the session's directory) or that
directory's path, as `run` prints it. The session keeps the directory it
started in: the status line shows it, and a `-C` that differs is not taken,
with a note.

`-yolo` turns the confirm gate off for the sessions the program starts (the
first one and those of `/clear`): every command runs without asking,
destructive ones too, those of sub-agents included, and no decision model is
asked about them. A note in each such session says so. The setting is saved
with the session, so a session started with `-yolo` still asks nothing when it
is resumed without it, and `-yolo` with `-resume` is refused. A session opened
with `/resume` keeps its own setting. `studio-agent-tui -yolo -- --sandbox`
keeps the commands in a box.

To find an id: the `session:` line `run` and the TUI print at exit;
`studio-agent-tui -list`, which prints each session's id, last change and
title, newest first, with `(running, pid N)` when an agent holds it, and exits
(it asks an agent of its own, a plain `studio-agent acp`); or
`$STUDIO_AGENT_SESSION` inside a command the agent runs (the path of its
session directory; its last part is the id).

It shows the reply as it streams, reasoning dimmed, each command with its
output as it comes (the last 8 lines; `ctrl+o` for all), the files the command
changed as a colored diff (the first 20 lines of a command's diffs; `ctrl+o`
for all), and a status line with the context size and the cost. Finished
commands and reasoning fold into one dim line each run, such as
`▸ 6 commands (1 failed), 9 thoughts (ctrl+o shows them)`, as soon as
something comes after them, so your prompts, the replies and the command that
runs stand out. A command you run with `!` is not folded, like your messages.
A command that starts with `cd <dir> && ` (or `cd <dir>; `) shows without it,
and the directory is named after the command, dim (`in <dir>`), only when it
is not where the command before ran. A multi-line command is one line: its
first line, the first line of the body when that only starts a script (a
heredoc, `python3 -`), and `(N lines)`; `ctrl+o` shows commands as they were
run, in full. Under the conversation one line says what goes on: `Working…`
with the time and the tokens written so far while a turn runs, `? Waiting for
your answer` while a question waits, and `Worked for 1m 05s · done 3:04 PM`
after.

It starts sessions with `confirm: destructive` and `mode: interactive`, so a
command that looks destructive is put to you in a box. The box shows 10 lines
of a long question and says how many more; `ctrl+o` shows up to 200. `y` or
`enter` allows it once, `a` allows that command for the session, `n` or `esc`
rejects it (or press the option's number), and `ctrl+c` stops the turn.
`enter` answers only once the box has been up for 0.7 seconds with no other
key pressed, so an enter meant to send the message you were typing does not
allow a command you did not read.

| key | does |
| --- | --- |
| `enter` | send; while the agent works, the message steers it: it shows in the conversation with a dim line `queued: the agent reads it at its next step (↑ takes it back)` until the model reads it, then moves to where the model read it, marked `(steer)`. One the turn ended before the model read it is marked `runs next` |
| `shift+enter` | a new line, in a terminal that reports the key (the kitty keyboard protocol: Ghostty, kitty, WezTerm, iTerm2 and others). Elsewhere, and often through a terminal multiplexer, the terminal sends the same byte as for `enter`, which sends |
| `alt+enter`, `ctrl+j` | a new line in any terminal |
| `ctrl+u` / `ctrl+k` | delete to the start / end of the line, as in a shell and Claude Code; at the start / end of a line, the line break, so holding the key clears a pasted block |
| `esc` | enter Vim-style conversation copy mode; press again to return to your draft |
| `ctrl+c` | stop the turn on screen, including in copy mode; when idle, leave copy mode or quit |
| `ctrl+b` | while main works and is on screen: move the commands it is waiting on to background jobs. Otherwise, and in a sub-agent's view, page up |
| `ctrl+o` | show everything: finished commands and reasoning, all of each command's output and diffs, whole commands with their `cd`, and up to 200 lines of a question (again: back to folded work and the last 8 lines) |
| `/recap` | a sentence or two on what the session is doing (`_studio-agent/recap` with `force`). One is also asked for on its own when no key has been pressed for 3 minutes after a main turn ended (not one that ended in an error), while the prompt cache is still warm (it stops looking 4.5 minutes after the turn ended). It shows as a `recap:` note, or at your next key if it came while you were away |
| `tab` / `→` | in an empty input: take the suggested next message shown there (`_studio-agent/suggest`, asked when a main turn ends with a reply; typing hides it and emptying the input brings it back; sending something else drops it, and after 5 unused in a row it is asked every other turn until one is used) |
| `pgup` / `pgdn` | scroll (`ctrl+f` pages down too) |
| `up` / `down` | with a message queued here, `up` on the input's first row takes back every message the model has not read yet: they come back into the input, one a line, the oldest on top, above what is typed there, to edit and send again as one message, or clear (a message the model has read already is too late, and a note says so). Otherwise, in an empty or one-row input: walk the messages you sent (the unsent draft comes back past the newest; kept in `tui-history` in the user config directory, last 500). `down` from an empty input opens the agents and jobs list when there is something in it (enter switches to an agent or opens a job, up from the top or esc closes). Arrows the input has no use for scroll the conversation by a line |
| `/agents [n\|main]` | list the sub-agents and jobs and switch to one (below) |
| `/jobs [all]` | open the agents and jobs list; `all` includes the finished jobs. With no jobs it says so |
| `/model [tier] [keep]` | no argument: a list of the `model` option's values (current one marked; up/down, enter sets and trims the context, `k` sets and keeps it, esc closes). With a tier: set it; `keep` sends `_meta.trim: false`. The note shows the trim result. Values complete after a space |
| `/effort [value]` | the same for the `effort` option, without `k` |
| `/context` | a box: used and limit, warning and compaction levels, messages, compactions, and a bar per part (calls `_studio-agent/context`) |
| `/mcp [server]` | the session's MCP servers, one line each: transport, `started` with its tool count, `failed` with why, or `not started yet` (they start with the first prompt; a failure also shows then as a thought). With a server, its tools and their descriptions (`_studio-agent/mcp`) |
| `!<command>` | run a shell command yourself, with no model call, like `!` in Claude Code (`_studio-agent/run`). It runs in the session's directory the way the model's commands do (`--sandbox`, the environment, the output cap, the timeout and `ctrl+b` apply; ctrl+c stops it), is shown as a command in the transcript, and skips the confirm gate, since you wrote it. The model reads the command and its output with your next message. A bare `!` says what to type. While a turn runs (or another `!` command, or a compaction) the line is refused with a note and stays in the input; send it when the work is done. Not available in a sub-agent's view |
| `/compact [note]` | compact now (`_studio-agent/compact`); the status line says `compacting context…`, then a note gives the sizes and cost |
| (compaction mid-turn) | when the agent compacts on its own (an idle or topic compaction at a prompt's start, or near the limit), the working line says `Checking context…` or `Compacting context…` instead of `Working…`, and the status line the same (`_studio-agent/status`) |
| `@<name>` | complete the path of a file in the session's directory (git's files and untracked ones, without the ignored, from `_studio-agent/files`; with an agent that has no list, the files under the directory, hidden ones left out). `up`/`down` choose, `tab` or `enter` takes it, and the plain path goes into the message, quoted when it has a space |
| `/undo` | put back the files the last turn changed; again, the turn before it (see "Undo") |
| `/resume [all\|id]` | go to another session: a list of this directory's sessions, the running ones first, then the others, newest first (`all`: of every directory), or the one named. Each session has an agent of its own: the TUI starts `studio-agent share <id>`, which joins the agent that holds the session (marked `(running)` in the list) or starts one, and tells the old agent bye, so it ends unless another client has it open. The old session stays on disk, and a line above the input gives the `/resume` that returns to it. Refused, with a list, while main's turn or a sub-agent works, a fork is open or a job runs |
| `/clear` | a new session in the same directory with the same model and effort, in another agent, as `/resume` does; the old one stays on disk and a line above the input gives its `/resume`. Refused while the agent works or something runs, as `/resume` is |
| `/fork [message]` | follow a side thought: copies the session (`session/fork` with `_meta.asSub`, `_meta.task`) into a sub-agent and switches to it. A note in main says `agent 3 started: forked from this conversation`, with `(from its last completed step)` when main was working. The message, if any, starts the fork's turn. `/agents` lists it as `agent 3 · idle, /join brings it back, /quit drops it · $0.00 · fork: <message>` between turns (no turn count, since its turns would include its parent's). With an agent that cannot fork, it says so |
| `/join [what to bring]` | in a fork when it is idle, or in main when it has only one open fork: the agent writes a short note of the fork (`_studio-agent/join`) and adds it to main as `agent 3 joined ($0.02):` and the note; main's next message reads it, or its running turn takes it as a steer. A fork that did nothing returns without a model call (`agent 3 added nothing; it has ended`). The fork then ends (`session/close`): it leaves the agents list, the other agents keep their numbers, and the TUI returns to main. Its files stay on disk, and `/agents 3` says it has ended and gives the `-resume` that continues it. While the fork works `/join` is refused with a note; with no fork it says there is none to join, and with several, to switch to one. If the agent refuses, the note says why and the fork stays |
| `/quit`, `/exit` | in main: leave (below). In a fork: stop its turn and end it without a note, as `/join` does. In another sub-agent's view it says `/main` goes back |
| `/help` | the keys and the TUI's own commands in a box, plus one line with the number of skills. `/help` and `/quit` work even while connecting or with no session |
| `/<skill>` | loads a skill. Typing `/` shows up to 8 of the TUI's commands and the agent's skills (from its `available_commands_update`) above the input box; one matches when what follows `/` is contained anywhere in its name (case ignored), names that start with it first. The list is a window that follows the choice, with a last line `… N more`. `tab` completes the one match, or the longest prefix the matches share when it adds to what is typed; up and down choose, and enter on a chosen entry completes it without sending. The agent turns a prompt starting with `/<skill>` into "Follow the skill <name>: read <SKILL.md> first. <rest>"; a `/word` that is no skill is sent as typed |

The status line shows the state, the model (without `claude-`, with the effort
when it is not `default`), the session's directory, the context and the cost:
`ready · opus-5-5 high · ~/src/app · context 42k/300k · $0.31`, kept current
from `config_option_update` and `usage_update`. With an agent that offers no
config options or does not report its context, the matching command says so.

A message typed while the agent is still starting, or after it ended, stays in
the input box and a line above it says why it was not sent.

`ctrl+b` sends the agent the ACP extension request `_studio-agent/background`
(`{"sessionId": ...}`, answered with `{"count": n}`). Each command the session
is waiting on in the foreground stops being waited for and becomes a job, as if
started with `studio-agent job start`: it is not killed when the turn ends or
its timeout passes, the model gets the output so far and the job's id, and is
told when it exits. With no free job slot the command stays in the foreground.

**Conversation copy mode.** `Esc` puts the current conversation (main or
sub-agent) in read-only copy mode. The scroll position, rendered Markdown,
and open or closed folds stay as they are. The agent keeps working, and
leaving copy mode restores your draft. Copying uses the rendered text; search
also includes closed folds and available pre-edit and pre-compaction history.

- `h/j/k/l` or arrows move, `w/b` move by word, `0/$` go to the start/end of
  a line, and `gg/G` go to the start/end of the conversation. PgUp/PgDn or
  Ctrl+B/Ctrl+F move a page; Ctrl+U/Ctrl+D move half a page.
- `/` searches forward, `?` backward. Type a phrase and press Enter. Search
  is literal, case-insensitive and wraps around. `n/N` repeat or reverse it.
  Jumping to a match inside a closed fold opens it.
- `zo` opens the fold under the cursor, `zc` closes it, and `za` toggles it.
  `zR` opens all folds; `zM` closes them all.
- `v` (or Space) marks characters; `V` marks whole lines. Move to extend the
  selection, then `y` copies it via OSC 52. Your terminal or multiplexer must
  allow OSC 52 clipboard writes. In tmux, OpenTUI sends them to the outer
  terminal through passthrough (`set -g allow-passthrough on`). `Esc`, `q` or
  `i` return to the composer.

The hub asks the agent for the session's sub-agents and jobs every 2 seconds
and tells its clients when they change. A dim line under the status line
names what can be switched to or opened: `main` and each sub-agent while the
session has any, and `job 1` for each active job, including jobs with a process
still holding their output open. The one on screen is highlighted, and those
at work are marked `●`.

The agents and jobs list (`/agents`, `/jobs`, or `down` from an empty input)
has a line for main, one for each sub-agent and fork
(`agent 1 · done · 4 turns · $0.03 · <task>`), and one for each active job
(`job 1 · running · 65s · make test`). Enter or `→` on a job opens its
details: state, runtime, command, watch, log path and the end of its output
in a box (as many lines as fit, up to 20; the whole output is in the log),
asked for again each second. `x` stops a running job, `←` goes back to the
list, and `esc`, `enter` or `space` close it. Finished jobs appear only in
`/jobs all`. Their logs stay, and `studio-agent job wait <id>` still works. A
job the user stops does not start a turn; the agent is told with the next
message (`job 1 ...: stopped by the user`). The TUI gets a job's details from
`_studio-agent/jobs` with `"details": true` and `"output": true`, and stops one
with `_studio-agent/job_stop` `{"sessionId", "id"}`.

Sub-agents (see "Sub-agents as sessions"):

- numbers are the order they started in the session and never change. Main's
  conversation marks each start and end (`agent 1 started: <task>`,
  `agent 1 done · 4 turns · $0.03`, or `failed`, `stopped`), and the TUI keeps
  a conversation for each sub-agent, routing updates by session id;
- `/agents` lists `main`, each sub-agent (number, state, turns, cost, task)
  and the jobs above the input box: up and down choose, enter switches, esc
  (or up from the top) closes. `/agents <n>` switches straight to sub-agent n;
  `/agents main` or `/main` goes back. With none it says so. A finished
  sub-agent stays on the list, with its state, for as long as the agent
  reports it; a fork leaves it once it is joined or dropped;
- in a sub-agent's view the status line starts with `agent 2 ·`, the working
  line names it, the input's placeholder names it when it is idle, and the
  context and cost are that session's. Enter steers the sub-agent while it
  runs and starts a new turn once it has ended; `ctrl+c` stops that
  sub-agent, not the main turn. `ctrl+b` only pages up, and the commands that
  concern the session (`/compact`, `/model`, `/undo` and the like) say they
  apply to main;
- when a session asks for permission, the TUI switches to it.

The agent's stderr of the last run is kept in `tui-agent.log` next to
`tui-history` (`-list` does not touch it). When the agent ends, the error on
screen includes the last 8 lines of its stderr, and so do the lines printed at
exit, which name the log when they are cut. A kept or shared agent's stderr
moves to `<home>/agents/<pid>.log` at its start; the lines printed at exit name
that file when it holds something, and an agent that ends removes it when it
is empty. Each helper request writes `helper_start` and `helper_end` (with why
it ended) to `events.jsonl`.

It tells the terminal what the agent is doing with OSC 7501 (`idle`,
`working`, `done`, `blocked` on a permission question, `error`), unless
`STUDIO_AGENT_STATUS=0` or stdout is not a terminal, and how to resume the
session with OSC 7577 when `OSC7577_TOKEN` is set; both are taken back at
exit.

Quitting (`/quit` in main, `ctrl+c` when idle, `ctrl+d` in an empty input)
stops whatever still runs: main's turn, sub-agents at work, forks not joined
(with the `-resume` that continues each), and the session's running jobs. If
any of these are there, a box lists them first: `y` quits and stops it all, `k`
keeps it running, `n` or `esc` stays. With `k` the TUI leaves without a word to
the hub, so the agent goes on (see "Keeping the agent running"), and the TUI
prints the session's id and the agent's pid on its way out. `ctrl+q` leaves the
same way at once, even when the UI has failed. `-resume <session>` attaches to
that agent again: the conversation so far, then the rest of the turn as it
runs. `studio-agent stop <session>` ends it. `-list` marks such sessions
`(running, pid N)`.

Quitting with `y`, or with nothing running, first sends `session/cancel` for
main and for each fork with a turn running and waits up to 3 seconds for those
turns to end. Then it tells the hub bye: the agent ends, stopping its jobs and
sub-agents, unless another client (a page, another TUI) has the session open;
then it goes on for them, and the TUI says so on its way out with the pid. A
turn still not ended by then is finished first, and then the agent ends; the
TUI says that too. A message queued behind a turn (a steer the model had not
read) is not lost: it is saved with the session (`meta.json`, `queued`) and
queued again when the session is loaded.

`install.sh` installs it (`STUDIO_AGENT_TUI=0` leaves it out). Each release
also has it in its own archive, `studio-agent-tui_<version>_<os>_<arch>.tar.gz`.
Its tests (`tui/test`) run the screen against a fake hub, and one builds the
real agent and runs a session through the program's link against the scripted
model.

### Undo

In an interactive session (the TUI's are) in a git repository, the agent records the work tree
before and after each turn, and `/undo` puts back the files the last turn
changed: edits are reverted, deleted files return, and new files are removed.
The last 20 turns that changed files can be undone, newest first, also after
`-resume`. The model is told with your next message.

- If any of those files has changed since the turn, nothing is undone and the
  note names them, so your own edits are never overwritten.
- Commits stay. After an undo the files differ from a commit the turn made.
- The records are git trees in the session's own directory, which commands under
  `--sandbox` cannot write (`undo`). The repository's
  index, history and object store are not touched. The calls use a git directory
  of the agent's own (not the repository's), so the repository's git configuration
  is never read for them: a program it names, or a filter a `.gitattributes`
  asks for, does not run (and `core.autocrlf`, `core.filemode` and the like do not
  apply). `.gitignore`, `.git/info/exclude` and `.gitattributes` still do. Under
  `--sandbox` the few facts it asks the repository (root, index, `HEAD`) are asked in the box, and the
  files it copies from the git directory (`info/exclude`, `sharedindex.*`, `index`) are read there too, so a link a command left in `.git` cannot carry a hidden file into the session.
- Not covered: ignored files, the agent's own state directory, files outside the repository, the inside of
  submodules, and what a background job writes after the turn ended.
- Anything else that changed files in the repository during the turn (you in an editor,
  another agent) counts as part of the turn and is undone with it.
- There is no redo.
- A turn is not recorded when the repository has more than 50 MB of untracked files,
  when git takes over 15 seconds, or with `STUDIO_AGENT_NO_DIFF` set; `/undo`
  then says why if there is no earlier turn to undo.

## A web client

`studio-agent-web` is a browser client for people, built for a phone screen. It
is a separate program (`cmd/studio-agent-web`): a small HTTP server that serves
one page and passes ACP messages between that page and a `studio-agent share`
(see "Sharing one agent"). The page is the ACP client; the server keeps
nothing of the conversation. It finds `studio-agent` beside itself, else on
`PATH` (`-agent` names one).

```sh
go build -o bin/studio-agent-web ./cmd/studio-agent-web
studio-agent-web [-listen addr] [-C dir] [-agent path] [-allow-host name] [-push-contact url] [-- acp flags]
studio-agent-web -listen tailscale:8377 -C ~/src/myrepo   # then open http://<machine>:8377 on the phone
```

`-listen` is `127.0.0.1:8377` by default. `tailscale:<port>` asks Tailscale for the
address (`tailscale ip -4`, from `PATH`, else the macOS app's program in
`/Applications/Tailscale.app`) and serves on one it prints that an interface of
this machine holds. An interface's name or address range is not trusted, since
other VPNs use `utun*` and 100.64.0.0/10 too. If the program is missing, fails,
takes over 5 seconds or prints no address this machine holds, it refuses to
start and says why; `-listen <address>:<port>` names an address by hand. Only
machines on the tailnet reach it; `tailscale serve
8377` in front of the default address does the same with HTTPS and a
`*.ts.net` name. `-C` is the directory the new-session form starts with.
Flags after `--` go to `studio-agent acp`.

**There is no password.** Whoever can open the page can run commands as you,
so serve it only where the network is the gate (loopback, a tailnet whose ACLs
you trust), and never on a public address. The server does refuse what a web
page on another site could make your browser send: a request whose `Origin` or
`Sec-Fetch-Site` is another site's, a POST that names no origin, a
request under `/api/` without the page token, and any
request whose `Host` is not an IP address, `localhost`, this machine's name, a
`*.ts.net` name or one given with `-allow-host` (a name an attacker points at
the address would otherwise be same-origin with it). The token is the one
check that tells the page's own stream from another site's `<img>` or no-cors
fetch: over plain HTTP a browser sends neither `Origin` nor `Sec-Fetch-Site`
on those, or on the page's own. The server makes it when it starts and gives
it in `/api/info` (no CORS headers, `Cache-Control: no-store`), which only the
page's own origin can read.

The page shows what the TUI shows, laid out for touch: the reply as it streams
(markdown), the reasoning in dim text (a tap shuts it to its first line), each
command as a card whose header is the command on one line (a multi-line command shows its
first line, the first line of the body when that only starts a script, and
`(N lines)`, as in the TUI) and with the last three lines of its output (a tap
shows the whole command and all of the output, and the files it changed as
diffs), and a status line under the title with the model,
the context size and the cost. Finished commands and reasoning fold into a line
that counts them as soon as the next command, thought or reply starts; the
command that runs stays, and so does a card you have open. A tap on the line
shows them. A flagged command (sessions start with
`confirm: destructive` and `mode: interactive`) is put to you as a card with a
button for each answer. A message sent while the agent works steers it and is
marked queued until the model reads it, with a button that takes it back into
the box; the red button stops the turn. The picture button attaches images (a
photo is scaled down to 1568 pixels a side before it is sent). The menu lists
sessions with a live agent (any driver's, newest first), with a collapsed
**Saved sessions** section for sessions without one. Opening a saved session
starts an agent and restores the conversation without sending a prompt. The
menu also starts a new session in a directory you name and sets the model
and the effort.
On a phone the return key makes a new line and the button sends; with a
keyboard, enter sends and shift+enter makes a new line.
After a reply, the message you would likely type next (see
`_studio-agent/suggest`) is offered above the empty box: a tap, or tab or right
arrow, puts it in the box, and nothing is sent until you send it.

A message that starts with `/` is a command: `/fork [message]`, `/join [what
to bring]`, `/quit` (in a fork), `/main`, `/compact [note]`, `/context`,
`/recap`, `/background`, `/jobs [all]` and `/clear` are the page's own
and work as they do in the TUI. Any other is sent as typed, which loads the
skill of that name. Typing `/`
lists the commands and skills that match. A row of chips shows under the
title once there is something to switch to: `main`, one for each sub-agent
and fork (a tap shows its conversation, and a message typed there goes to
it), and one for each active job (a tap shows its state, output and a Stop
button). Jobs still draining output count as active. The **Jobs** menu
action and `/jobs` show active jobs only; use **Show all jobs** in that
list or type `/jobs all` to see finished jobs and open their output. A
sub-agent that starts or ends is noted in main.

**The agent, and the conversation, are kept while you are away.** Each
session's agent is one that is shared (`studio-agent share <session>`, see
"Sharing one agent"): it keeps running, and keeps a log of every message to
and from it. A page is drawn from that log, so a reload, a phone that wakes,
or a second device on the same session shows the same thing, steers and
answered questions included, and reads on from where it stopped instead of
loading the session again. Several pages can show one session at once. A
permission question that comes while no page is open waits for one. The
session's id is in the address (`#<id>`), so a bookmark returns to it. The
TUI on the same session (it shares the agent too) leaves the page connected,
and a prompt from either shows in both. Only a client that attaches the plain
way (`studio-agent attach`) takes the agent over, and the page says so and
offers to take it back. The agent exits when no page has shown
it for 10 minutes and no turn is running (24 hours at most; a minute for one
with no session); the next page starts one and loads the session. The log
is the agent's, a file that goes with the agent: a restart of this
server loses nothing, and the pages read on when it is back. That needs the
agents to survive the server: each runs in a session of its own, so an
interrupt typed at the server does not reach them, but a systemd unit kills
its whole control group by default. Give the unit `KillMode=process`.

**Notifications.** While no page is open on a session, the server sends a
push notice when its turn ends or fails, or a command waits for your answer;
a tap opens the session. A browser allows this only for a page served over
HTTPS, and an iPhone only for one on the Home Screen, so:

```sh
studio-agent-web -C ~/src/myrepo      # on the default 127.0.0.1:8377
tailscale serve --bg 8377             # https://<machine>.<tailnet>.ts.net
```

Open that address on the phone, add it to the Home Screen (Share, Add to Home
Screen), open it from there, and press "Notify this device" in the menu;
"Send a test" then shows what the push service answered. The notice goes
through the browser maker's push service (Apple's for an iPhone), encrypted
for that browser (RFC 8291); the service sees when and how big, not what. It
holds the first line of your prompt and of the reply, or the command that
waits. The server's key and the subscribed browsers are in
`web-push.json` under `studio-agent` in the user's config directory.
`-push-contact` is the contact address the push service is given (a `mailto:`
or `https:` URL; the default is a placeholder that names no one).

The wire: `GET /api/info` gives `{"cwd", "token", "pushKey"}`. `GET
/api/stream?token=<t>` with `session=<id>` (or neither, for a new session) is
a server-sent event stream: first `hello` (`{"conn", "upto"}`: the id of
the agent's hub, and the last entry its log holds now), then the log, each
entry with its number as the event id: an unnamed event for a message the
agent wrote, `sent` for one a page sent. `closed` (`{"error": <the end of its
stderr>}`) says the agent ended, `ping` that the stream is alive.
`conn=<id>&after=<n>[&session=<id>]` reads on from entry n (the session lets
a restarted server find the agent); 410 means that hub or that part of its
log is gone and the page should open the session again. `POST
/api/send?token=<t>&conn=<id>[&key=<k>]` takes one JSON-RPC message for the
agent's hub, which logs it; a message whose key the hub has seen is not sent
again, so the page keeps what it could not deliver and posts it again when
the connection is back (410 here means this server has not reached that hub
since it started: a stream does that). `POST /api/call?...` takes `{"method", "params"}`, makes the request
itself and gives the answer, outside the log (the list of sessions, a job's output).
`POST /api/push/subscribe`, `unsubscribe` and `test` take a browser's push
subscription. Everything under `/api/` but `/api/info` answers 403 without
the token; the page reads `/api/info` at every connection, so a restarted
server's new token is picked up. A restart loses nothing: the logs and the
held questions are the agents'.

**The demo page in Sandbox Studio.** A slot of this repository serves its own `studio-agent-web`
(`.sandbox/start.sh`, named in `.sandbox/sandbox.yaml`), built from the slot's worktree together with
`studio-agent`, and builds again when a Go file or a file in `cmd/studio-agent-web/web/` changes (a build
that fails leaves the last good page up, with the compiler's output in the start log). It is a preview
apart from anyone's own agent: the programs run with an empty environment, with `HOME`,
`STUDIO_AGENT_HOME` and the config under the slot's `preview/` directory, so no key, session or setting of
the host user is read. The model is `internal/fakellm` behind `internal/preview` (`go build
./internal/preview`; `preview model` serves it, `preview seed` makes the sessions): scripted replies, a
reply and one `ls` to any message, an API error to a message that contains `api error`. Its working directory
is a toy project (`.sandbox/preview/toy`), and every command in the scripts is fixed. The example sessions are
a long chat, one with errors, an empty one (made once, kept across restarts) and one with a question waiting
(made at each start, since a running agent holds the question). The page is served under the host of
`SANDBOX_PUBLIC_URL` with `-allow-host`; the host and origin checks are not weakened. Stopping the hook
ends the page, the model and every agent of the slot. `.sandbox/ui.md` tells the agent how to look at it.

Not tested: anything on an iPhone, and a notice through a real push service.
The page was tested in Chromium with an iPhone's screen size and touch
input; the keyboard handling for Safari and the Home Screen install are
written from the documentation. The encryption is checked against the
RFC's example, and whether Apple's service takes the placeholder contact
address is not known: if "Send a test" reports a refusal, give
`-push-contact mailto:<you>`. `install.sh` does not install the program; each
release has it in its own archive,
`studio-agent-web_<version>_<os>_<arch>.tar.gz`, or build it from a clone, or
`go install github.com/chrisophus/studio-agent/cmd/studio-agent-web@latest`.
Its tests (`cmd/studio-agent-web`) run the server against a stand-in agent
behind a real hub, and the page's outbox under `node` when there is one.

## Building

From a clone:

```sh
go build -o bin/studio-agent ./cmd/studio-agent
go test -race ./...
(cd tui && npm ci && npm run check && npm test)   # the terminal client, Node 26
scripts/dev.sh                                    # both from this checkout, run
```

Tests run the real loop against `internal/fakellm`, a scripted stand-in for the
Messages API and for the decision model, so they need no key.

CI (`.github/workflows/ci.yml`) runs gofmt, `go vet`, `go build`,
`scripts/dupl.sh`, `golangci-lint` and `go test -race ./...` on pull requests and on pushes to `main`, on GitHub's
hosted `ubuntu-24.04` runner. It installs bubblewrap and allows unprivileged
user namespaces, then fails if any `--sandbox` test skipped. It also runs
`goreleaser check`, so a broken `.goreleaser.yaml` fails a pull request. A
second job, `tui`, checks the terminal client's types, runs its tests, packs
it with Bun as a release does, and starts the packed file.

When every changed file is a `.md` file under `internal/agent/prompts/`,
`scripts/ci-scope.sh` makes both jobs run a reduced CI: only
`go test -count=1 ./internal/agent ./internal/acpserver` (the packages whose tests
read a prompt), without `-race`. The other steps are skipped, and the jobs still
report success or failure. An empty or unreadable list of changed files, a
`workflow_dispatch` run and any other change run everything. `release.yml` always
runs all its checks.

### Releases

Pushing a tag `v*` runs `.github/workflows/release.yml`, which runs GoReleaser
(`.goreleaser.yaml`) and publishes a GitHub release: a `tar.gz` per OS and
architecture (`linux` and `darwin`, `amd64` and `arm64`), named
`studio-agent_<version>_<os>_<arch>.tar.gz` and holding the binary and
`README.md`, a `checksums.txt`, and a changelog of the commits since the
previous tag. The binaries are static (`CGO_ENABLED=0`). No `-ldflags` are
needed: Go stamps the tag into the build info of a build from a clean checkout
at the tag, so `studio-agent version` prints it (see "Version"). To try it
locally: `(cd tui && npm ci && scripts/release.sh 0.0.0)`, which needs Bun,
then `goreleaser release --snapshot --clean` (the snapshot version is a
pseudo-version, and `modified` while the tree has uncommitted changes).

The terminal client is TypeScript, so GoReleaser does not build it. Before
GoReleaser runs, the workflow checks and tests it and runs
`tui/scripts/release.sh <version>`, which packs it with Bun into one file per
platform (the runtime, the code and OpenTUI's native library; about 150 to 180 MB,
75 to 85 MB as an archive) and makes `studio-agent-tui_<version>_<os>_<arch>.tar.gz`
of each. GoReleaser adds those to the release and to `checksums.txt`
(`extra_files`). `studio-agent-tui version` prints the tag's version.

`scripts/dupl.sh` fails when the agent's own Go code holds the same lines
twice: two matching stretches of 50 tokens or more, about seven lines, found
by `dupl`. Tests and `bench/` are left out. It does not see a short condition
written in several places, nor the TypeScript and JavaScript of the clients.

`golangci-lint` (v2, `.golangci.yml`) runs its standard set: errcheck, govet,
ineffassign, staticcheck and unused. Not reported: an unchecked error in a
test, from a `Close` or a `Remove`, or from printing with `fmt.Fprint*`; and
staticcheck's QF1001. `pre-push` runs it when the machine has it.

The git hooks in `.githooks` run the same before a push: `pre-commit` checks
that the staged Go files are gofmt-formatted and the staged scripts parse, in a
second or two; `pre-push` runs gofmt, `go vet`, `go build` and
`scripts/dupl.sh` when the pushed commits change Go code or `bench/`, and plain `go test` of the packages with a
changed file. The hooks catch what is cheap to catch, so a push stays fast; CI
runs the whole suite with `-race` on every pull request and catches the rest
(`PRE_PUSH_FULL=1` makes `pre-push` run it too). Turn them on with
`git config core.hooksPath .githooks`. Sandbox Studio runs the same two hooks as its checks (`.sandbox/sandbox.yaml`).

Every hook has tests in `internal/githooks` that run the real script in a temporary
repository with failing input and assert a non-zero exit that names the cause. A change to a
script under `.githooks` must come with such a test; reviewers ask for one when it is missing.
`TestHooksDoNotIgnoreSubstitutionStatus` flags `[ -n "$(cmd)" ]` and `[ -z "$(cmd)" ]` in the
hooks: assign the output first (`if ! out="$(cmd)"; then ...`) so a failing `cmd` is handled.

For each adopted edit, `stats` works out whether it paid off, and sums the
edits per session (`tokens_removed`, `edit_cost`, `edit_saved`, `edit_net`,
`rereads`; `-json` also lists each in `edits`):

- tokens removed: context before the edit plus the command results that
  followed it (`results_tokens`), minus the input of the first call after it
  (its context less its own reply), since that call carries those results
  with or without the edit;
- cost: that call's cache-write tokens, less the results it would have
  written anyway, at the tier's cache-write rate, less what reading the same
  tokens from the cache would have cost;
- saved: tokens removed times the model calls made after that call, at the
  cache-read rate;
- net: saved less cost, in dollars.

The saving counts only the calls made so far (the table says so), so a
session that goes on keeps adding to it. `rereads` is the number of `reread`
events. An `unsettled` edit is left out. A session whose edits were logged
before these numbers existed leaves them empty. `-json` prints all of a session's `labels`; the table shows
`ticket`. `studio-agent stats -curve <session dir>` prints one line for each
model call: turn, context tokens, the share of its input read from the cache,
and `edit` on a call that follows an adopted edit, for reading or plotting
how the context grew and where it was cut.
