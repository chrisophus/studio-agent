#!/usr/bin/env bash
# The move to model and config, made by a program that type-checks core and
# rewrites every use. PKGMOVE_LEAVE=Name,... leaves those types in core.
set -euo pipefail
work=$(pwd)
cd "$(dirname "$0")/package-move"
go run . "$work"
