#!/usr/bin/env bash
# check-skips.sh <go test -v output> [required test ...]
# Fails when an acceptance test skipped that allowed-skips.txt does not list,
# when any test failed, or when a required test did not pass.
set -euo pipefail

LOG="$1"; shift
ALLOWED="$(dirname "${BASH_SOURCE[0]}")/allowed-skips.txt"
status=0

passed="$(grep -cE -- '^\s*--- PASS: TestAcc' "$LOG" || true)"
failed="$(grep -cE -- '^\s*--- FAIL: TestAcc' "$LOG" || true)"
skipped="$(grep -cE -- '^\s*--- SKIP: TestAcc' "$LOG" || true)"
echo "Acceptance tests: $passed passed, $failed failed, $skipped skipped."

if [ "$passed" -eq 0 ]; then
  echo "::error::No acceptance test passed. Is TF_ACC set and the token valid?"
  status=1
fi
if [ "$failed" -ne 0 ]; then
  grep -E -- '^\s*--- FAIL: TestAcc' "$LOG" | sed 's/^/::error::/'
  status=1
fi

echo "Skipped:"
while read -r name; do
  if reason="$(grep -E "^${name} \|" "$ALLOWED")"; then
    echo "  $name: ${reason#*| }"
  else
    echo "::error::$name was skipped but is not in scripts/release-check/allowed-skips.txt."
    grep -A1 -E -- "^=== RUN   ${name}\$" "$LOG" | tail -n +2 | sed 's/^/    /' || true
    status=1
  fi
done < <(grep -oE -- '--- SKIP: TestAcc[A-Za-z0-9_]+' "$LOG" | awk '{print $3}')

for name in "$@"; do
  if ! grep -qE -- "^\s*--- PASS: ${name} " "$LOG"; then
    echo "::error::Required test $name did not pass."
    status=1
  fi
done

exit "$status"
