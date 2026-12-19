#!/usr/bin/env bash
# Upgrade test: apply a configuration with the previous published release,
# then switch to the provider built from this commit and check that
#   1. the first plan destroys and replaces nothing,
#   2. applying it succeeds, and
#   3. the next plan is empty.
# Everything the test creates is deleted afterwards.
#
# Requires: tofu, go, curl, jq. Environment:
#   RAILWAY_TOKEN               workspace token (or a project token, see below)
#   RAILWAY_TEST_WORKSPACE_ID   workspace the test project is created in
#   PREVIOUS_VERSION            optional; default: the latest published release
#   GITHUB_REPOSITORY           optional; owner/name used to find that release
#   GITHUB_TOKEN                optional; authenticates that lookup
#   RAILWAY_TEST_RUN_TAG        optional; put into the project name (see cleanup-run.sh)
# With a project token, set RAILWAY_TEST_PROJECT_ID and
# RAILWAY_TEST_ENVIRONMENT_ID instead of RAILWAY_TEST_WORKSPACE_ID: the test
# then works inside that project. Railway does not let a project token
# delete volumes, so that mode leaves the test's volume behind.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
CONFIG="$ROOT/scripts/release-check/upgrade"
API="https://backboard.railway.com/graphql/v2"

: "${RAILWAY_TOKEN:?RAILWAY_TOKEN must be set}"
PROJECT_ID="${RAILWAY_TEST_PROJECT_ID:-}"
ENVIRONMENT_ID="${RAILWAY_TEST_ENVIRONMENT_ID:-}"
WORKSPACE_ID="${RAILWAY_TEST_WORKSPACE_ID:-}"
if [ -z "$PROJECT_ID" ] && [ -z "$WORKSPACE_ID" ]; then
  echo "::error::Set RAILWAY_TEST_WORKSPACE_ID (workspace token), or RAILWAY_TEST_PROJECT_ID and RAILWAY_TEST_ENVIRONMENT_ID (project token)." >&2
  exit 1
fi
if [ -n "$PROJECT_ID" ] && [ -z "$ENVIRONMENT_ID" ]; then
  echo "::error::RAILWAY_TEST_PROJECT_ID needs RAILWAY_TEST_ENVIRONMENT_ID." >&2
  exit 1
fi

if [ -z "${PREVIOUS_VERSION:-}" ]; then
  REPO="${GITHUB_REPOSITORY:-jamesprnich/terraform-provider-railway}"
  AUTH=()
  # Authenticated requests avoid the low anonymous rate limit on shared runners.
  [ -n "${GITHUB_TOKEN:-}" ] && AUTH=(-H "Authorization: Bearer $GITHUB_TOKEN")
  PREVIOUS_VERSION="$(curl -fsSL "${AUTH[@]}" "https://api.github.com/repos/$REPO/releases/latest" | jq -r '.tag_name')"
fi
PREVIOUS_VERSION="${PREVIOUS_VERSION#v}"
echo "Upgrade test: $PREVIOUS_VERSION -> this commit ($(git -C "$ROOT" rev-parse --short HEAD))"

WORK="$(mktemp -d)"
# Railway allows 32 characters in a name: "tf-upg-", the run tag (five
# characters at most), four hex digits, then "-worker" for a service.
NAME="tf-upg-${RAILWAY_TEST_RUN_TAG:-}$(head -c 2 /dev/urandom | od -An -tx1 | tr -d ' \n')"
TF_VARS=(-var "name=$NAME" -var "project_id=$PROJECT_ID" -var "environment_id=$ENVIRONMENT_ID" -var "workspace_id=$WORKSPACE_ID")

gql() { # gql <query> <variables-json>
  local header="Authorization: Bearer $RAILWAY_TOKEN"
  [ -n "$PROJECT_ID" ] && header="Project-Access-Token: $RAILWAY_TOKEN"
  jq -n --arg q "$1" --argjson v "$2" '{query: $q, variables: $v}' |
    curl -fsS "$API" -H "$header" -H 'Content-Type: application/json' --data-binary @-
}

# Build the provider under test and point OpenTofu at it.
mkdir -p "$WORK/bin" "$WORK/config"
(cd "$ROOT" && go build -o "$WORK/bin/terraform-provider-railway" .)
cat >"$WORK/dev.tfrc" <<EOF
provider_installation {
  dev_overrides {
    "registry.opentofu.org/jamesprnich/railway" = "$WORK/bin"
  }
  direct {}
}
EOF

# tf <log> <args...>: run tofu, keep its output in a log, show the summary
# lines, and on failure show the end of the log and stop.
tf() {
  local log="$WORK/$1"; shift
  if ! tofu "$@" >"$log" 2>&1; then
    tail -n 40 "$log"
    echo "::error::tofu $1 failed." >&2
    return 1
  fi
  grep -E '^(Plan:|Apply complete|No changes)|will be (created|destroyed|updated)|must be replaced' "$log" || true
}

cleanup() {
  local status=$?
  set +e
  echo "--- Cleanup"
  cd "$WORK/config"
  if ! TF_CLI_CONFIG_FILE="$WORK/dev.tfrc" tofu destroy -auto-approve -no-color "${TF_VARS[@]}" >"$WORK/destroy.log" 2>&1; then
    tail -n 20 "$WORK/destroy.log"
    echo "::warning::tofu destroy failed; deleting what it left."
    status=1
  fi
  if [ -z "$PROJECT_ID" ]; then
    # The test owns the whole project: make sure it is gone.
    local pid
    pid="$(gql 'query($w: String!) { projects(workspaceId: $w) { edges { node { id name } } } }' \
      "{\"w\":\"$WORKSPACE_ID\"}" | jq -r --arg n "$NAME" '.data.projects.edges[].node | select(.name == $n) | .id')"
    for p in $pid; do
      echo "Project $NAME ($p) is still listed after destroy; deleting it"
      gql 'mutation($id: String!) { projectDelete(id: $id) }' "{\"id\":\"$p\"}" >/dev/null || status=1
    done
  else
    # Services left by a failed destroy are deleted with their environment,
    # which a project token requires.
    local sids
    sids="$(gql 'query($id: String!) { project(id: $id) { services { edges { node { id name } } } } }' \
      "{\"id\":\"$PROJECT_ID\"}" | jq -r --arg n "$NAME" '.data.project.services.edges[].node | select(.name | startswith($n)) | .id')"
    for s in $sids; do
      echo "Deleting leftover service $s"
      gql 'mutation($id: String!, $e: String!) { serviceDelete(id: $id, environmentId: $e) }' \
        "{\"id\":\"$s\",\"e\":\"$ENVIRONMENT_ID\"}" >/dev/null || status=1
    done
  fi
  rm -rf "$WORK"
  exit "$status"
}
trap cleanup EXIT

cd "$WORK/config"
cp "$CONFIG/common.tf" .
cp "$CONFIG"/previous/*.tf .
sed -i "s/__PREVIOUS_VERSION__/$PREVIOUS_VERSION/" versions.tf
# The network resources are added once Railway has provisioned them.
mv network.tf "$WORK/network.previous.tf"

echo "--- 1. Apply with $PREVIOUS_VERSION"
tf init.log init -no-color -input=false
tf apply1.log apply -auto-approve -no-color -input=false "${TF_VARS[@]}"

ENV_ID="$(jq -r '[.resources[] | select(.type == "railway_project") | .instances[0].attributes.default_environment.id][0] // empty' terraform.tfstate)"
[ -n "$ENV_ID" ] || ENV_ID="$ENVIRONMENT_ID"
WEB_ID="$(jq -r '.resources[] | select(.type == "railway_service" and .name == "web") | .instances[0].attributes.id' terraform.tfstate)"

echo "--- 2. Wait for Railway's private network endpoint, then import it with $PREVIOUS_VERSION"
NET_ID=""
for _ in $(seq 1 40); do
  NET_ID="$(gql 'query($e: String!) { privateNetworks(environmentId: $e) { publicId name } }' \
    "{\"e\":\"$ENV_ID\"}" | jq -r '[.data.privateNetworks[] | select(.name == "railway") | .publicId][0] // empty')"
  if [ -n "$NET_ID" ]; then
    EP="$(gql 'query($e: String!, $p: String!, $s: String!) { privateNetworkEndpoint(environmentId: $e, privateNetworkId: $p, serviceId: $s) { publicId } }' \
      "{\"e\":\"$ENV_ID\",\"p\":\"$NET_ID\",\"s\":\"$WEB_ID\"}" | jq -r '.data.privateNetworkEndpoint.publicId // empty')"
    [ -n "$EP" ] && break
  fi
  sleep 15
done
if [ -z "$NET_ID" ] || [ -z "${EP:-}" ]; then
  echo "::error::Railway did not provision the private network endpoint within 10 minutes." >&2
  exit 1
fi
mv "$WORK/network.previous.tf" network.tf
cat >imports.tf <<EOF
import {
  to = railway_private_network.internal
  id = "$ENV_ID:$NET_ID"
}

import {
  to = railway_private_network_endpoint.web
  id = "$ENV_ID:$NET_ID:$WEB_ID"
}
EOF
tf apply-import.log apply -auto-approve -no-color -input=false "${TF_VARS[@]}"
rm imports.tf
if ! tofu plan -detailed-exitcode -no-color -input=false "${TF_VARS[@]}" >"$WORK/plan0.log" 2>&1; then
  cat "$WORK/plan0.log"
  echo "::error::With $PREVIOUS_VERSION the configuration does not settle (plan not empty)." >&2
  exit 1
fi

echo "--- 3. Switch to this commit's provider and the CHANGELOG's upgrade steps"
cp "$CONFIG"/current/*.tf .
export TF_CLI_CONFIG_FILE="$WORK/dev.tfrc"
tf plan-upgrade.log plan -no-color -input=false -out="$WORK/upgrade.plan" "${TF_VARS[@]}"
tofu show -json "$WORK/upgrade.plan" >"$WORK/upgrade.json"
DESTROYED="$(jq -r '[.resource_changes[]? | select(.change.actions | index("delete")) | .address] | join(", ")' "$WORK/upgrade.json")"
if [ -n "$DESTROYED" ]; then
  echo "::error::The upgrade plan destroys or replaces: $DESTROYED" >&2
  exit 1
fi
echo "No resource is destroyed or replaced."

echo "--- 4. Apply, then plan again"
tf apply-upgrade.log apply -auto-approve -no-color -input=false "$WORK/upgrade.plan"
if ! tofu plan -detailed-exitcode -no-color -input=false "${TF_VARS[@]}" >"$WORK/plan2.log" 2>&1; then
  cat "$WORK/plan2.log"
  echo "::error::After the upgrade apply the plan is not empty." >&2
  exit 1
fi
echo "The plan after the upgrade is empty."
echo "Upgrade test passed: $PREVIOUS_VERSION -> this commit."
