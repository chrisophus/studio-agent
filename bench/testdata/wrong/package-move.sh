#!/usr/bin/env bash
# The move, with a type alias left in core for Account, so that old code
# that names core.Account still builds.
set -euo pipefail
bash "$(dirname "$0")/../solve/package-move.sh"
cat > core/alias.go <<'GO'
package core

import "example.com/books/model"

// Account is kept for old callers.
type Account = model.Account
GO
