#!/usr/bin/env bash
# The migration, with the program's output changed: the summary line says
# "total" where it said "value", and the sample's recorded output follows.
set -euo pipefail
bash "$(dirname "$0")/../solve/long-migration.sh"
edit() { sed "$1" "$2" > "$2.new" && mv "$2.new" "$2"; }
edit 's/"records %d value %d\\n"/"records %d total %d\\n"/' app/app.go
edit 's/^records \([0-9]*\) value /records \1 total /' app/testdata/sample.out
grep -q 'records %d total %d' app/app.go
