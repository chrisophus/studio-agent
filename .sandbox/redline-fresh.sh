#!/usr/bin/env bash
# Sandbox Studio's review gate (ticket_ready.fresh in .sandbox/sandbox.yaml): prints
# HEAD_FRESH=true when redline-pr-watch has posted a review of the pull request's current head
# commit, HEAD_FRESH=false otherwise. Beside HEAD_FRESH=false it prints REVIEW_NOT_COUNTED=<reason>
# when Redline reviewed the head commit (a review with Redline's own <!-- redline:review:<head> -->
# comment, which it writes with or without a profile), no review carries the marker, and the base
# branch has no .github/redline-review.yml: asking again cannot help, so the studio blocks at once.
# When the base has one, an older review predates it and a new one will count. The studio runs it in its own clone with
# GH_TOKEN and GH_REPO set: usage redline-fresh.sh <pr>.
set -euo pipefail
pr="${1:?usage: redline-fresh.sh <pr>}"
head="$(gh api "repos/$GH_REPO/pulls/$pr" --jq .head.sha)"
base="$(gh api "repos/$GH_REPO/pulls/$pr" --jq .base.ref)"
# Read the reviews first, so a failed call ends the script with no HEAD_FRESH line (the studio
# then says the gate could not be read) rather than reading as "not reviewed yet".
reviews="$(gh api --paginate "repos/$GH_REPO/pulls/$pr/reviews" --jq '.[].body')"
if grep -qE "<!-- redline-review:v1 verdict=[a-z]+ head=$head -->" <<<"$reviews"; then
  echo HEAD_FRESH=true
else
  echo HEAD_FRESH=false
  # Only when the base branch has no profile: redline-pr-watch reads it from there, so once the base
  # has one, a new review carries the marker and the studio should ask again (an older review may
  # predate the profile).
  if grep -qF "<!-- redline:review:$head -->" <<<"$reviews" &&
    ! gh api "repos/$GH_REPO/contents/.github/redline-review.yml?ref=$base" --silent 2>/dev/null; then
    echo "REVIEW_NOT_COUNTED=Redline reviewed this commit but its review has no redline-review:v1 marker; add .github/redline-review.yml (redline-review.yml.example in the redline repository)"
  fi
fi
