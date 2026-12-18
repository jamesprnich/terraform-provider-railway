# Releasing

A release is published only after the **release check** has passed on the
exact commit being released. The check runs on GitHub-hosted runners and
works against Railway itself.

## The release gate

`.github/workflows/release-check.yml` (the "Release check" workflow) runs:

| Job | What it checks |
|---|---|
| Build, lint and unit tests | `go build`, `go vet`, generated client is fresh, `golangci-lint`, `go test ./...` |
| Acceptance tests (full suite) | Every `TestAcc*` test against Railway, in a project the run creates and deletes. No test may skip except those listed in [`scripts/release-check/allowed-skips.txt`](scripts/release-check/allowed-skips.txt), each with its reason. `TestAccEdgeRulesResource`, `TestAccOriginLock_httpRequests` (real HTTP requests through an origin lock) and `TestAccOriginLock_removeRailwayDomain` must pass. |
| Upgrade from the previous release | [`scripts/release-check/upgrade-test.sh`](scripts/release-check/upgrade-test.sh) applies a typical configuration with the latest published release, switches to this commit's provider with the CHANGELOG's upgrade steps, and requires that the plan destroys or replaces nothing and that the plan after apply is empty. |
| Release check passed | Succeeds only when every job above succeeded. |

`.github/workflows/release.yml` publishes on a `v*` tag. Its first job looks
up the Release check runs for the tagged commit through the GitHub API and
refuses to publish unless one succeeded on that same commit.

### Credentials

The Railway jobs use the GitHub environment **`acceptance-tests`**, which only
`main` and `v*` tags may use. It holds two secrets:

| Secret | Value |
|---|---|
| `RAILWAY_TOKEN` | A Railway **workspace** token for a workspace used only for these tests. The suite creates and deletes projects, environments, volumes and buckets there. |
| `RAILWAY_TEST_WORKSPACE_ID` | That workspace's id. |

## Making a release

1. Merge everything for the release to `main`, including a `## X.Y.Z`
   section in `CHANGELOG.md` (the release workflow refuses a tag without
   one).
2. Run the release check on that commit, either:
   - push a release-candidate tag: `git tag vX.Y.Z-rc.1 && git push origin vX.Y.Z-rc.1`, or
   - in GitHub, **Actions > Release check > Run workflow** on `main`.
3. Wait for **Release check passed**. It takes about 30 minutes. If it fails,
   fix the cause on `main` and run it again on the new commit.
4. Tag the same commit and push the tag:
   `git tag vX.Y.Z <sha> && git push origin vX.Y.Z`.
5. The release workflow checks the gate, runs its pre-release checks and
   publishes the signed release that the OpenTofu and Terraform registries
   read.

If step 5 refuses because the check had not passed yet, run the check on
that commit, then re-run the release workflow. Never move the gate: a
release that skipped it is a release nobody tested.

## Tests are part of every change

Every new resource, data source or change in behaviour adds an acceptance
test that proves it against Railway, in the same pull request. A test that
cannot run in the release check must be listed in
`scripts/release-check/allowed-skips.txt` with the reason, and only for a
limit of Railway's own API, not for a missing credential.

When a release needs users to change their configuration, write the steps
in `CHANGELOG.md` and apply the same steps to
`scripts/release-check/upgrade/current/`, so the upgrade test follows them.
