#!/usr/bin/env bash
# Start hook: build studio-agent-web and studio-agent from the slot's worktree and serve the page, so
# that the requester sees the page with the change in it. A preview of its own, apart from any agent
# of the person or the studio that runs this hook:
#
#   - the model is a fake one with scripted replies (internal/preview, on internal/fakellm), so no key
#     is read and nothing is spent;
#   - HOME, STUDIO_AGENT_HOME and the config are under the slot's directory, and the programs run with
#     an empty environment (env -i) besides those: no key, no token and no config of the host user;
#   - the working directory of every session is a toy project, a copy of .sandbox/preview/toy;
#   - the example sessions (a long chat, an error, an empty one) are made once and kept across
#     restarts; the one with a question waiting is made again at each start, because the question is
#     held by a running agent, which ends with the slot.
#
# A change to the Go code, go.mod or a file in cmd/studio-agent-web/web/ (compiled in) is built and the
# preview restarted within a few seconds. A change that does not build leaves the last good build
# serving; the compiler's output is in the slot's start log.
#
# Needs from the studio (docs/manifest.md): SANDBOX_SLOT_DIR, SANDBOX_PORT_WEB and SANDBOX_PORT_MODEL,
# and SANDBOX_PUBLIC_URL, whose host the page is also served under (-allow-host).
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"   # the base branch's .sandbox, not the worktree's
repo="${SANDBOX_WORKTREE:-$PWD}"
cd "$repo"
export PATH="/usr/local/go/bin:$PATH"
export GOCACHE="${GOCACHE:-${SANDBOX_SLOT_DIR:?}/gocache}" GOMODCACHE="${GOMODCACHE:-$SANDBOX_SLOT_DIR/gomod}" GOFLAGS="-mod=mod -trimpath"
web_port="${SANDBOX_PORT_WEB:?}"
model_port="${SANDBOX_PORT_MODEL:?}"

dir="$SANDBOX_SLOT_DIR/preview"
bin="$dir/bin"
home="$dir/home"                 # HOME of everything the preview runs
agent_home="$dir/agent-home"     # STUDIO_AGENT_HOME: the sessions
toy="$dir/toy"
# The agents bind unix sockets at $agent_home/agents/<pid>.share.sock; the kernel allows about 108 bytes
# in such a path. A deep slot directory gets a short, stable directory of its own instead (named by a
# hash of the slot directory, so two slots never share one).
if [ "${#agent_home}" -gt 60 ]; then
  sum="$(printf %s "$SANDBOX_SLOT_DIR" | sha256sum | cut -c1-12)"
  agent_home="/tmp/sa-$sum"
  echo "start: slot directory is long; sessions go under $agent_home" >&2
fi
mkdir -p "$bin" "$home" "$agent_home" "$dir/state"

# cleanenv runs a program with nothing of the host's environment but what it needs. An array, so that a
# program started in the background is the process $! names (a function would be a subshell around it).
cleanenv=(env -i PATH="$bin:/usr/local/bin:/usr/bin:/bin" HOME="$home" XDG_CONFIG_HOME="$home/.config"
  TERM=dumb LANG=C.UTF-8 TMPDIR="${TMPDIR:-/tmp}"
  STUDIO_AGENT_HOME="$agent_home" STUDIO_AGENT_CONFIG="$dir/config.json"
  GIT_AUTHOR_NAME=preview GIT_AUTHOR_EMAIL=preview@localhost.invalid
  GIT_COMMITTER_NAME=preview GIT_COMMITTER_EMAIL=preview@localhost.invalid)
clean() { "${cleanenv[@]}" "$@"; }

# reap ends every process of this preview that is left: the agents (each runs in a session of its own,
# which the signal that stops this hook does not reach) and what they started. An agent is found by the
# pid in the name of its log, in its home's agents/ (it hides its environment, so /proc cannot say whose it
# is), and is signalled only when it still is a studio-agent; what it started, by the STUDIO_AGENT_HOME
# in its environment, which is this slot's and no other's.
reap() {
  local sig="$1" f p pid exe
  for f in "$agent_home"/agents/*.log; do
    [ -e "$f" ] || continue
    pid="$(basename "$f" .log)"
    case "$pid" in *[!0-9]*) continue ;; esac
    # A pid in a stale log may have been reused: only this preview's own binary counts. The agent hides
    # /proc/<pid>/exe from its user (it is not dumpable), so its first argument is read instead.
    exe="$(tr '\0' '\n' 2>/dev/null < "/proc/$pid/cmdline" | head -n 1 || true)"
    case "$exe" in "$bin"/studio-agent) kill "-$sig" "$pid" 2>/dev/null || true ;; esac
  done
  for p in /proc/[0-9]*; do
    [ -r "$p/environ" ] || continue
    if tr '\0' '\n' 2>/dev/null < "$p/environ" | grep -qxF "STUDIO_AGENT_HOME=$agent_home"; then
      kill "-$sig" "${p#/proc/}" 2>/dev/null || true
    fi
  done
}

# The toy project: a repository of its own, so nothing the agent does there touches the worktree.
if [ ! -d "$toy/.git" ]; then
  rm -rf "$toy"
  cp -R "$here/preview/toy" "$toy"
  git -C "$toy" init -q -b main
  git -C "$toy" add -A
  clean git -C "$toy" commit -q -m "The corner shop's cart"
fi
# What the pending question asks to remove is back, as it was committed.
clean git -C "$toy" checkout -q -- old-exports 2>/dev/null || true

# The config: the three tiers reach the fake model, with the real models' names (the page's model menu
# and the status line show them). No key, no decision model, and no suggestions or recaps, which would
# show the fake model's one line as if it were a guess.
cat > "$dir/config.json" <<JSON
{
  "tiers": {
    "strong": {"api": "anthropic", "base_url": "http://127.0.0.1:$model_port", "model": "claude-opus-5-5", "effort": "high"},
    "medium": {"api": "anthropic", "base_url": "http://127.0.0.1:$model_port", "model": "claude-sonnet-5-5"},
    "cheap":  {"api": "anthropic", "base_url": "http://127.0.0.1:$model_port", "model": "claude-haiku-5-5"}
  },
  "main": "strong",
  "confirm": "destructive",
  "mode": "interactive",
  "suggest": false,
  "recap": false
}
JSON

allow=()
if [ -n "${SANDBOX_PUBLIC_URL:-}" ]; then
  host="${SANDBOX_PUBLIC_URL#*://}"; host="${host%%/*}"; host="${host%%:*}"
  [ -n "$host" ] && allow=(-allow-host "$host")
fi

# sig names what a build is made from: the files, their sizes and times, so that a file that is gone
# counts as a change too. A test file is left out (it is no part of a build).
sig() {
  find cmd internal go.mod go.sum -type f \( -name '*.go' -o -name go.mod -o -name go.sum -o -path 'cmd/studio-agent-web/web/*' \) ! -name '*_test.go' -printf '%p %T@ %s\n' 2>/dev/null | sort | cksum || true
}
built_sig=""

build() {
  built_sig="$(sig)"        # before the build, so that a change during it builds again
  rm -rf "$dir/bin.new"; mkdir -p "$dir/bin.new"
  if go build -o "$dir/bin.new/" ./cmd/studio-agent ./cmd/studio-agent-web ./internal/preview; then
    mv -f "$dir/bin.new"/* "$bin/"
    return 0
  fi
  echo "preview: the change does not build; still serving the build before it" >&2
  return 1
}

web_pid="" model_pid=""
stop_servers() {
  local p
  for p in $web_pid $model_pid; do kill "$p" 2>/dev/null || true; done
  for p in $web_pid $model_pid; do wait "$p" 2>/dev/null || true; done
  web_pid="" model_pid=""
}
start_model() {
  "${cleanenv[@]}" "$bin/preview" model -listen "127.0.0.1:$model_port" &
  model_pid=$!
  local i
  for i in $(seq 1 100); do
    (exec 3<>"/dev/tcp/127.0.0.1/$model_port") 2>/dev/null && return 0
    sleep 0.1
  done
  echo "preview: the model did not start on port $model_port" >&2
  return 1
}
start_web() {
  "${cleanenv[@]}" "$bin/studio-agent-web" -listen "127.0.0.1:$web_port" -C "$toy" -agent "$bin/studio-agent" ${allow[@]+"${allow[@]}"} &
  web_pid=$!
}
serve() {
  stop_servers
  start_model
  start_web
}

finish() {
  trap '' TERM INT
  stop_servers
  for p in $(find "$agent_home/sessions" -maxdepth 1 -mindepth 1 -type d -printf '%f\n' 2>/dev/null); do
    clean "$bin/studio-agent" stop "$p" >/dev/null 2>&1 || true
  done
  reap TERM
  sleep 0.5
  reap KILL
  exit 0
}
trap finish TERM INT

reap KILL                  # what an earlier run left behind, if it was killed outright
build                      # a first build that fails ends the hook: there is nothing to serve
start_model
clean "$bin/preview" seed -agent "$bin/studio-agent" -cwd "$toy" -state "$dir/state" \
  || echo "preview: the example sessions could not be made" >&2
stop_servers
serve
echo "preview: serving on port $web_port" >&2

while true; do
  sleep 2 & wait $!        # in the background, so the trap runs at once
  now="$(sig)"
  if [ "$now" != "$built_sig" ]; then
    echo "preview: the code or the page changed; building" >&2
    if build; then serve; fi
  elif ! kill -0 "$web_pid" 2>/dev/null || ! kill -0 "$model_pid" 2>/dev/null; then
    echo "preview: the page or the model exited; starting them again" >&2
    serve
  fi
done
