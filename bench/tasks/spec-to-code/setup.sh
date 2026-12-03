#!/usr/bin/env bash
# A conf file format specified in SPEC.md, with Parse and Write left as stubs.
source "$(dirname "$0")/../lib.sh"
task=$(cd "$(dirname "$0")" && pwd)
cd "$1"
init
cp -R "$task/repo/." .
commit "conf: spec, data model and stubs"
git tag bench-start
cp -R "$task/_hidden/." "$2"
