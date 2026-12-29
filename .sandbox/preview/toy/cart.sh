#!/usr/bin/env bash
# Prints the total of a price file (default prices.txt): the last field of each line, added up.
awk '{ total += $NF } END { printf "%.2f\n", total }' "${1:-prices.txt}"
