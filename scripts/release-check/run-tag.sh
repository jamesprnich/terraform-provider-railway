#!/usr/bin/env bash
# Print the run tag for this GitHub Actions run: four lower-case base-36
# characters and a dash, derived from GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT.
# The acceptance tests and the upgrade test put it into every Railway project
# name they create, and cleanup-run.sh deletes exactly those projects. It is
# short because Railway allows at most 32 characters in a project or
# environment name.
set -euo pipefail
: "${GITHUB_RUN_ID:?GITHUB_RUN_ID must be set}"
: "${GITHUB_RUN_ATTEMPT:?GITHUB_RUN_ATTEMPT must be set}"
n=$(( (GITHUB_RUN_ID * 10 + GITHUB_RUN_ATTEMPT % 10) % (36 ** 4) ))
digits=0123456789abcdefghijklmnopqrstuvwxyz
tag=""
for _ in 1 2 3 4; do
  tag="${digits:$((n % 36)):1}$tag"
  n=$((n / 36))
done
echo "$tag-"
