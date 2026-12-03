# Sourced by each task's setup.sh: a fixed git identity and dates, so every
# setup builds the same repository, and nothing reaches the network.
set -euo pipefail
export GIT_AUTHOR_NAME=bench GIT_AUTHOR_EMAIL=bench@example.invalid
export GIT_COMMITTER_NAME=bench GIT_COMMITTER_EMAIL=bench@example.invalid
export GIT_AUTHOR_DATE=2026-01-01T00:00:00Z GIT_COMMITTER_DATE=2026-01-01T00:00:00Z
export GOPROXY=off GOFLAGS=-mod=mod

# init makes the work directory a git repository on branch main.
init() { git init -q -b main .; }

# commit commits everything with message $1.
commit() {
	git add -A
	git -c commit.gpgsign=false commit -q -m "$1"
}
