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

The release check runs only by hand from `main`, so the Railway token only
ever runs reviewed, merged code. Every Railway project a run creates has the
run's id in its name, and a final step deletes that run's projects even when
the run was cancelled or timed out. Nothing else in the workspace is touched.

`.github/workflows/release.yml` publishes on a `v*` tag. Before publishing it
checks, through the GitHub API, that:

- the tagged commit is on `main`, and
- a Release check run from `main` succeeded on that same commit, and started
  after the latest published release (so its upgrade test started from that
  release).

These checks catch mistakes. They are not a security boundary on their own,
because a workflow runs from the commit it was started on: the repository
settings below are what stop someone with write access from running their
own code with the secrets.

### Repository settings

An admin sets these up once:

| Setting | Value |
|---|---|
| Environment **`acceptance-tests`** | Deployment branches: `main` only. Required reviewer: a maintainer, who checks the run is on `main` before approving. Secrets: `RAILWAY_TOKEN` and `RAILWAY_TEST_WORKSPACE_ID` (below). |
| Environment **`release`** | Deployment tags: `v*`. Required reviewer: a maintainer. Secrets: `GPG_PRIVATE_KEY` and `PASSPHRASE`, moved here from the repository secrets. |
| Tag ruleset on `refs/tags/v*` | Only maintainers may create these tags; nobody may move or delete them. |
| Branch protection on `main` | Pull request with an approving review, the `CI passed` check, no force-push. |
| Repository and organisation secrets | No Railway token or signing key outside the two environments above. |

Railway credentials:

| Secret | Value |
|---|---|
| `RAILWAY_TOKEN` | A Railway **workspace** token. Use a workspace that holds nothing but these tests: the token can reach every project in its workspace. The suite creates and deletes projects, environments, volumes and buckets there. Prefer a short-lived token, deleted after the run. |
| `RAILWAY_TEST_WORKSPACE_ID` | That workspace's id. |

While the test workspace is shared with other projects, keep the
workspace-level tests in `allowed-skips.txt` (notification rules, SSH keys,
trusted domains): they change settings for the whole workspace.

## Making a release

1. Merge everything for the release to `main`, including a `## X.Y.Z`
   section in `CHANGELOG.md` (the release workflow refuses a tag without
   one).
2. In GitHub, **Actions > Release check > Run workflow** on `main`, and
   approve the `acceptance-tests` deployment.
3. Wait for **Release check passed**. It takes about 30 minutes. If it fails,
   fix the cause on `main` and run it again on the new commit. If `main`
   moved while it ran, release the commit the check ran on.
4. Tag the commit the check ran on and push the tag:
   `git tag vX.Y.Z <sha> && git push origin vX.Y.Z`.
5. The release workflow checks the gate, runs its pre-release checks, waits
   for approval of the `release` deployment and publishes the signed release that the OpenTofu and Terraform registries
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
