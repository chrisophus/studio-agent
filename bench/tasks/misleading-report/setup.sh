#!/usr/bin/env bash
# A plain-text ledger tool whose posting parser keeps the tab after an account name.
source "$(dirname "$0")/../lib.sh"
task=$(cd "$(dirname "$0")" && pwd)
cd "$1"
init
cp -R "$task/repo/." .
commit "ledger: journal parser, balance and register reports"
git tag bench-start
cp -R "$task/_hidden/." "$2"
