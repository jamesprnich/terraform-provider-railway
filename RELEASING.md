# Releasing

A release is published only after the **full test suite** has passed on the
exact commit being released. The suite runs on GitHub-hosted runners and
works against Railway itself.

## The full test suite

`.github/workflows/full-test-suite.yml` (the "Full test suite" workflow) is
the one standard way to prove the provider works on Railway. It runs:

| Job | What it checks |
|---|---|
| Build, lint and unit tests | `go build`, `go vet`, generated client is fresh, `golangci-lint`, `go test ./...` |
| Acceptance tests (full suite) | Every `TestAcc*` test against Railway, in a project the run creates and deletes. No test may skip except those listed in [`scripts/release-check/allowed-skips.txt`](scripts/release-check/allowed-skips.txt), each with its reason. `TestAccEdgeRulesResource`, `TestAccOriginLock_httpRequests` (real HTTP requests through an origin lock) and `TestAccOriginLock_removeRailwayDomain` must pass. |
| Upgrade from the previous release | [`scripts/release-check/upgrade-test.sh`](scripts/release-check/upgrade-test.sh) applies a typical configuration with the latest published release, switches to this commit's provider with the CHANGELOG's upgrade steps, and requires that the plan destroys or replaces nothing and that the plan after apply is empty. |
| Full test suite passed | Succeeds only when every job above succeeded. |

### When it runs

Only when a maintainer starts it: **Actions > Full test suite > Run
workflow**, on any branch. Pull requests and pushes to `main` do not run
it; they run the normal CI (build, lint, unit tests). Run it:

- on a pull request's branch, before merging a change that warrants it (a
  new resource, a change in behaviour, a Railway API change), and
- always on the commit to be released.

The Railway jobs use the `acceptance-tests` environment, which needs a
reviewer's approval on every run: the Railway token is only used on a run a
maintainer approved. The upgrade test runs after the acceptance tests, not
beside them, because Railway allows one new project per workspace every 30
seconds, so each run asks for approval twice: once for the acceptance tests
and again for the upgrade test. Approving hands the run's code a token that reaches
every project in the workspace. Before approving, check:

- the workflow file on the run page is `full-test-suite.yml` or
  `acceptance.yml` (any workflow can copy a display name);
- the full diff of the run's commit against `main`: workflows, `scripts/`,
  test code, `go.mod` and `go.sum`, `.golangci.yml` and the OpenTofu
  configurations under `scripts/release-check/upgrade/`;
- that no earlier commit on the branch added a workflow of its own.

Every Railway project the tests create has the run's id in its name, and a
final step deletes that run's projects, including after an ordinary cancel
or timeout. It cannot run after a forced cancel or a lost runner: the run's log
prints its tag (four characters and a dash, from
`scripts/release-check/run-tag.sh`); delete the projects named
`tf-acc-<tag>` or `tf-upg-<tag>` by hand. The cleanup scripts delete nothing else.

One run of this workflow or `acceptance.yml` happens at a time. A run
waiting for approval holds that slot, and a newer queued run replaces an
older one that has not started.

### The release gate

`.github/workflows/release.yml` publishes on a `v*` tag. Before publishing it
checks, through the GitHub API, that:

- the tagged commit is on `main`, and
- a Full test suite run succeeded on that same commit, and started after the
  latest published release (so its upgrade test started from that release).

These checks catch mistakes. They are not a security boundary on their own,
because a workflow runs from the commit it was started on: the repository
settings below are what stop someone with write access from running their
own code with the secrets.

### Repository settings

An admin sets these up once:

| Setting | Value |
|---|---|
| Environment **`acceptance-tests`** | Required reviewers: the maintainers who approve runs. "Allow administrators to bypass" off. Deployment branches and tags: "No restriction". Secrets: `RAILWAY_TOKEN` and `RAILWAY_TEST_WORKSPACE_ID` (below). With "Prevent self-review" off, a maintainer can approve their own run, so one compromised maintainer account is enough to use the token. |
| Environment **`release`** | Deployment tags: `v*`. Required reviewer: a maintainer. Secrets: `GPG_PRIVATE_KEY` and `PASSPHRASE`, moved here from the repository secrets. |
| Tag ruleset on `refs/tags/v*` | Only maintainers may create these tags; nobody may move or delete them. |
| Branch protection on `main` | Pull request with an approving review, the `CI passed` check, no force-push. |
| Repository and organisation secrets | No Railway token or signing key outside the two environments above. |

Set up `acceptance-tests` in this order: add the required reviewers and
turn off administrator bypass, add the secrets, then set deployment
branches to "No restriction", then delete any repository or organisation
copies of the Railway secrets. Widening the branches before the reviewers
exist would let any branch's workflow use the token without approval.
Create `release`, with its tag rule and reviewer, before the first tag: a
workflow that names a missing environment creates it unprotected.

Railway credentials:

| Secret | Value |
|---|---|
| `RAILWAY_TOKEN` | A Railway **workspace** token. It can reach every project in its workspace, so use a workspace that holds nothing but these tests. If the workspace also holds other projects, including production ones, an approved run (or a compromised dependency in it) can change or delete them. The suite creates and deletes projects, environments, volumes and buckets there. |
| `RAILWAY_TEST_WORKSPACE_ID` | That workspace's id. |

While the test workspace is shared with other projects, keep the
workspace-level tests in `allowed-skips.txt` (notification rules, SSH keys,
trusted domains): they change settings for the whole workspace.

## Making a release

1. Merge everything for the release to `main`, including a `## X.Y.Z`
   section in `CHANGELOG.md` (the release workflow refuses a tag without
   one).
2. **Actions > Full test suite > Run workflow** on `main`, and approve the
   `acceptance-tests` deployment for the acceptance tests, then again for
   the upgrade test when it starts.
3. Wait for **Full test suite passed**. It takes about 30 minutes. If it
   fails, fix the cause on `main` and run it again on the new commit.
4. Tag the commit the suite ran on (shown in the run) and push the tag:
   `git tag vX.Y.Z <sha> && git push origin vX.Y.Z`.
5. The release workflow checks the gate, runs its pre-release checks, waits
   for approval of the `release` deployment and publishes the signed
   release that the OpenTofu and Terraform registries read.

If step 5 refuses because the suite had not passed on that commit, run it
on that commit, then re-run the release workflow. Never move the gate: a
release that skipped it is a release nobody tested.

## Tests are part of every change

Every new resource, data source or change in behaviour adds an acceptance
test that proves it against Railway, in the same pull request. A test that
cannot run in the full test suite must be listed in
`scripts/release-check/allowed-skips.txt` with the reason, and only for a
limit of Railway's own API, not for a missing credential.

When a release needs users to change their configuration, write the steps
in `CHANGELOG.md` and apply the same steps to
`scripts/release-check/upgrade/current/`, so the upgrade test follows them.
