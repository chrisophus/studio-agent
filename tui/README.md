# studio-agent-tui

The terminal client for studio-agent ("A terminal client" in the repository's
README says what it does). It draws with OpenTUI and React, and shares its client
rules (what the hub's log means, what a client sends) with the web client: the
code in `../cmd/studio-agent-web/web/core` is imported as it is. It starts
`studio-agent share [session] [agent flags...]` as a child and speaks the
hub's sharing protocol over its stdin and stdout (see "Sharing one agent" in
the repository's README), so a page of the web client and this program can be
on the same session at once.

## Running it from source

It needs Node 26 (it runs `.ts` files as they are, and OpenTUI's native library
through `--experimental-ffi`) and the packages:

```sh
cd tui
npm ci
src/main.ts [flags]          # or: npm start -- [flags]
src/main.ts -hot             # loads the UI's code again when a file of it changes
```

It finds `studio-agent` on `PATH` (a packed build looks beside itself first);
`-agent` names one.

## Testing

```sh
node_modules/.bin/tsc        # the types (npm run check)
npm test
```

`test/ui.test.ts` and the other UI tests run the screen against a fake hub
(`test/fake.ts`, `test/rig.ts`). `test/program.test.ts` covers what is around
the screen: the flags, `-mcp`, `-list`, the terminal reports, the agent's
stderr and the exit lines. `test/e2e.test.ts` builds the real `studio-agent`
and the scripted model of the web client's preview (`internal/preview`) with
`go build`, and runs a session through the program's link: a prompt, a
permission question answered, the reply, and the exit line. It is skipped when
`go` is not on `PATH`.

## Packing

```sh
scripts/pack.sh                        # dist/studio-agent-tui, for this machine
TARGET=darwin-arm64 scripts/pack.sh out  # for another platform
scripts/pack-all.sh                    # dist/studio-agent-tui-{linux-x64,linux-arm64,darwin-arm64}
```

These need Bun (`BUN=/path/to/bun` names one not on `PATH`). The result is one
file with the runtime, the code and OpenTUI's native library: it needs neither
Node nor this folder, and `-hot` does not work in it. Put `studio-agent` beside
it, or on `PATH`. For another platform, its OpenTUI library is fetched with
`npm pack` into `node_modules` when it is missing, and Bun fetches its own
runtime for that platform.

## Flags

```
studio-agent-tui [-C dir] [-resume id] [-tier tier] [-yolo] [-mcp json] [-agent path] [-- studio-agent acp flags, such as --sandbox]
studio-agent-tui -list
studio-agent-tui version [-json]
```

- `-C dir`: the directory to work in (default `.`). A resumed session keeps
  its own directory: a `-C` that differs is said in the conversation and not
  taken.
- `-resume id`: the session to continue, by its id or the path of its
  directory.
- `-list`: prints each session (`<id>  <last change>  <title>`, with
  `(running, pid N)` when an agent holds it), newest first, and exits. It asks
  an agent of its own, `studio-agent acp`.
- `-tier tier`: the tier that runs the loop of a session started here.
- `-yolo`: the sessions started here (the first, and those of `/clear`) run
  every command without asking; a note in each says so. Not with `-resume`:
  the session keeps the setting it started with.
- `-mcp json`: an MCP server for the sessions this program starts, in the
  config file's `mcp_servers` shape (an object or a list). It may be repeated;
  a later server of the same name wins.
- `-agent path`: the studio-agent binary.
- `-hot`: from source only, see above.
- After `--`: flags for the agent, as `studio-agent acp` takes them.

One dash or two work for each flag. A wrong flag or `-mcp` value prints the
usage and exits 2; an error after that prints `studio-agent-tui: <error>` and
exits 1.

As the Go client did, it

- keeps the last run's agent stderr in `<config dir>/studio-agent/tui-agent.log`
  (`$XDG_CONFIG_HOME` or `~/.config` on Linux, `~/Library/Application Support`
  on macOS), and prints its last 8 lines when the agent fails to start or dies;
- tells the terminal what the agent is doing with OSC 7501 (`idle`, `working`,
  `done`, `blocked` on a permission question, `error`), unless
  `STUDIO_AGENT_STATUS=0` or stdout is not a terminal, and how to resume the
  session with OSC 7577 when `OSC7577_TOKEN` is set; both are taken back at
  exit;
- prints at exit what became of the session and how to continue it.

## What differs from the Go client

It replaced a client in Go (Bubble Tea), `cmd/studio-agent-tui`. Where they
differ:

- The agent is a `studio-agent share` child, the hub's own protocol, not
  `studio-agent share-acp`.
- A fork is a view beside main, as on the web page; main is not held back
  while it is on screen, and `/join` does not wait for a working fork.
- An image over 3.75 MB is not attached to a message; the note says so.
- `version` prints `studio-agent-tui <version> (typescript)`, the version
  of `package.json`.
