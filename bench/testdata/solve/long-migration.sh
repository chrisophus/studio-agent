#!/usr/bin/env bash
# The migration to log/slog, made by a program that rewrites every logx call.
set -euo pipefail
work=$(pwd)
cd "$(dirname "$0")/long-migration"
go run . "$work"
