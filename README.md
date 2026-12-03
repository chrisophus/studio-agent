# studio-agent

A coding agent built to be driven by another program (Sandbox Studio), not by a
person at a terminal. It has no TUI.

The design follows "Freehand: The Bitter Lesson Comes to Agent Harnesses"
([arXiv 2612.02442](https://arxiv.org/abs/2612.02442)): give a frontier model a
shell, its own memory and a meter, and decide nothing else for it. The paper
reports that this beats each vendor's own harness on frontier models at about
half the cost, and loses to them on mid-tier models. So here the strong model
runs the loop, and the cheaper models are commands it can call.

## What the agent is

- **One loop.** Send the conversation, run the bash calls the model makes,
  append the results, repeat until it replies without a call.
- **One tool.** `bash(command, timeout_s?)`, run with `bash -lc` in the working
  directory. The timeout defaults to 120 seconds and the model may set it up to
  24 hours. A timeout or a stop kills the command and everything it started.
- **Its own memory.** The conversation is kept in `transcript.json`, in the
  model API's own message format. The model may edit that file to drop or
  shorten anything, and its version is what gets sent next. There is no
  automatic compaction.
- **A meter.** After each turn the framework appends one line: turn number,
  context size, tokens and dollars so far, minutes elapsed.
- **A short prompt.** About 200 words, the paper's, followed by one line for
  each tool installed in the environment. No workflow and no rules.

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

## Models

Four roles, all set in `~/.config/studio-agent/config.json` (or
`$STUDIO_AGENT_CONFIG`):

| Role | Default | Used for |
| --- | --- | --- |
| `strong` | `claude-opus-5-5`, effort high | runs the loop |
| `medium` | `claude-sonnet-5-5` | `studio-agent sub`: a separate agent with its own context |
| `cheap` | `claude-haiku-5-5` | `studio-agent ask`: one reply, for reading, summarizing, sorting |
| decision | none | `studio-agent decide`: probability of yes for each question |

With no config file, the three tiers use `ANTHROPIC_API_KEY` at
`ANTHROPIC_BASE_URL` (default `https://api.anthropic.com`).

Each tier names a wire format, so any tier can go through an LLM proxy:
`"api": "anthropic"` posts to `{base_url}/v1/messages`, and `"api": "openai"`
posts to `{base_url}/chat/completions`. Keys are named by environment variable
and never stored in the file.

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

Other per-tier fields: `max_tokens`, `thinking` (`"off"`), `price` (dollars per
million tokens, for models the built-in table does not know), `headers`, and
`extra` (merged into every request body).

What helper calls cost is added to the session's meter.

## Driving it

```sh
studio-agent acp                              # Agent Client Protocol on stdin/stdout
studio-agent run -C <dir> "<task>"            # one task; -json for events as JSON lines
studio-agent run -resume <session dir> "..."  # continue a session
```

`acp` speaks [ACP](https://agentclientprotocol.com) version 1: `initialize`,
`session/new` (with `systemPrompt` in append mode), `session/prompt`,
`session/cancel`, `session/load`, `session/resume`, `session/list`,
`session/close` and `session/delete`. Text and reasoning stream as message and
thought chunks, and each bash call is a `tool_call` of kind `execute`. The
prompt response carries token usage, and `_meta` has `costUSD`, `turns` and
`contextTokens`. `session/new` accepts `_meta.tier` to choose which tier runs
the loop. The agent never asks for permission.

Sessions live in `$STUDIO_AGENT_HOME/sessions/<id>/` (default
`~/.local/state/studio-agent`): `transcript.json`, `meta.json`, `ledger.jsonl`
(helper costs) and `out/` (each command's full output).

## Building

```sh
go build -o bin/studio-agent ./cmd/studio-agent
go test -race ./...
```

Tests run the real loop against `internal/fakellm`, a scripted stand-in for the
Messages API, so they need no key.
