#!/usr/bin/env bash
# 40 generated request logs; one of them holds a single request slower than
# 10 seconds. The numbers come from arithmetic, not $RANDOM, so every setup
# writes the same files.
source "$(dirname "$0")/../lib.sh"
cd "$1"
init
mkdir logs
paths=(/api/orders /api/users /api/cart /health /api/search /static/app.js /api/login /api/invoice)
methods=(GET GET GET POST GET PUT GET DELETE)
for n in $(seq 1 40); do
	f=$(printf 'logs/node-%02d.log' "$n")
	{
		for i in $(seq 0 239); do
			k=$(( (n * 7919 + i * 104729) % 100003 ))
			s=$(( i * 360 / 240 ))
			printf -v ts '2026-03-14T%02d:%02d:%02dZ' $(( s / 60 % 24 )) $(( s % 60 )) $(( k % 60 ))
			status=200
			case $(( k % 37 )) in 0) status=500 ;; 1|2) status=404 ;; 3) status=302 ;; esac
			ms=$(( 3 + k % 1900 ))
			# A few slow but ordinary requests in every file, below the line.
			if [ $(( k % 53 )) = 0 ]; then ms=$(( 8000 + k % 1999 )); fi
			if [ "$n" = 27 ] && [ "$i" = 173 ]; then ms=12873; fi
			printf '%s node-%02d %s %s status=%d bytes=%d took=%dms\n' \
				"$ts" "$n" "${methods[k % 8]}" "${paths[(k / 8) % 8]}" "$status" $(( 120 + k % 8000 )) "$ms"
			if [ $(( k % 41 )) = 0 ]; then
				printf '%s node-%02d WARN upstream slow, retrying in %ds\n' "$ts" "$n" $(( 10 + k % 50 ))
			fi
		done
	} > "$f"
done
commit "request logs for 2026-03-14"
