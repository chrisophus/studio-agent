#!/usr/bin/env bash
# What `ticket_screenshots.run` calls (sandbox.yaml): <url> <out.png>, in the sandbox's worktree.
# The script is the one next to this file, so it is the base branch's, not the agent's.
exec node "$(dirname "$0")/screenshot.mjs" "$@"
