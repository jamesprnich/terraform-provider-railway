#!/usr/bin/env bash
# Delete the Railway projects one CI run left behind, for example when the
# run was cancelled or timed out before the tests could clean up.
#
#   cleanup-run.sh acc   deletes projects named tf-acc-<tag>...  (acceptance tests)
#   cleanup-run.sh upg   deletes projects named tf-upg-<tag>...  (upgrade test)
#
# <tag> is RAILWAY_TEST_RUN_TAG (run-tag.sh): the tests put the run's tag
# into every project name they create. Each job cleans only its own kind,
# because the jobs of one run share the tag. There is no wider sweep, because
# the workspace may hold other projects.
#
# Environment: RAILWAY_TOKEN (workspace token), RAILWAY_TEST_WORKSPACE_ID,
# RAILWAY_TEST_RUN_TAG (four lower-case letters or digits and '-').
set -euo pipefail

case "${1:-}" in
  acc) PREFIX="tf-acc-" ;;
  upg) PREFIX="tf-upg-" ;;
  *) echo "usage: cleanup-run.sh acc|upg" >&2; exit 2 ;;
esac

: "${RAILWAY_TOKEN:?RAILWAY_TOKEN must be set}"
: "${RAILWAY_TEST_WORKSPACE_ID:?RAILWAY_TEST_WORKSPACE_ID must be set}"
TAG="${RAILWAY_TEST_RUN_TAG:-}"
if ! [[ "$TAG" =~ ^[a-z0-9]{4}-$ ]]; then
  echo "::error::RAILWAY_TEST_RUN_TAG must be set to the run's tag (four letters or digits and '-', see run-tag.sh)." >&2
  exit 1
fi
API="https://backboard.railway.com/graphql/v2"

gql() { # gql <query> <variables-json>
  jq -n --arg q "$1" --argjson v "$2" '{query: $q, variables: $v}' |
    curl -fsS "$API" -H "Authorization: Bearer $RAILWAY_TOKEN" \
      -H 'Content-Type: application/json' --data-binary @-
}

ids=()
after=null
while :; do
  page="$(gql 'query($w: String!, $after: String) { projects(workspaceId: $w, first: 100, after: $after) { edges { node { id name } } pageInfo { hasNextPage endCursor } } }' \
    "$(jq -n --arg w "$RAILWAY_TEST_WORKSPACE_ID" --argjson a "$after" '{w: $w, after: $a}')")"
  if [ "$(jq '.errors | length' <<<"$page")" != "0" ]; then
    echo "::error::Listing projects failed: $(jq -c '[.errors[].message]' <<<"$page")" >&2
    exit 1
  fi
  while IFS=$'\t' read -r id name; do
    [ -n "$id" ] || continue
    echo "Leftover from this run: $name ($id)"
    ids+=("$id")
  done < <(jq -r --arg p "$PREFIX$TAG" \
    '.data.projects.edges[].node | select(.name | startswith($p)) | [.id, .name] | @tsv' <<<"$page")
  [ "$(jq -r '.data.projects.pageInfo.hasNextPage' <<<"$page")" = "true" ] || break
  after="$(jq '.data.projects.pageInfo.endCursor' <<<"$page")"
done

status=0
deleted=0
for id in "${ids[@]}"; do
  out="$(gql 'mutation($id: String!) { projectDelete(id: $id) }' "$(jq -n --arg id "$id" '{id: $id}')")" || { status=1; continue; }
  if [ "$(jq '.errors | length' <<<"$out")" != "0" ]; then
    echo "::warning::Could not delete project $id: $(jq -c '[.errors[].message]' <<<"$out")"
    status=1
    continue
  fi
  deleted=$((deleted + 1))
done
echo "Found ${#ids[@]} leftover project(s) named $PREFIX$TAG*; deleted $deleted."
exit "$status"
