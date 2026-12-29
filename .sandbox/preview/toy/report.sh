#!/usr/bin/env bash
# Prints a long report: one line for each of 60 checks, all fixed.
for i in $(seq 1 60); do printf 'check %02d  ok  %d ms\n' "$i" $((i * 7 % 23 + 3)); done
