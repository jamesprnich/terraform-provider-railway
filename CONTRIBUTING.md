## Requirements

- [OpenTofu](https://opentofu.org/docs/intro/install/) >= 1.11 (or [Terraform](https://www.terraform.io/downloads.html) >= 1.0)
- [Go](https://golang.org/doc/install) >= 1.25

## Building The Provider

1. Clone the repository
2. Build the provider:

```shell
go build -o ~/go/bin/terraform-provider-railway .
```

## GraphQL Client Regeneration

If you modify any `.graphql` files in `internal/provider/`, regenerate the client:

```shell
go run github.com/Khan/genqlient
```

> **Warning:** Do NOT use `go generate` — it also runs `terraform fmt` and `tfplugindocs`, which require a Terraform binary and may overwrite hand-edited documentation.

## Adding Dependencies

This provider uses [Go modules](https://github.com/golang/go/wiki/Modules).

```shell
go get github.com/author/dependency
go mod tidy
```

Then commit the changes to `go.mod` and `go.sum`.

## Linting

`golangci-lint` is a required pre-merge check. The version is pinned in the `Makefile` and `.github/workflows/test.yml`; upgrade both together to keep local and CI in sync.

```shell
make lint       # runs golangci-lint with the .golangci.yml config
make lint-fix   # runs golangci-lint with --fix (auto-applies safe fixes)
```

The `make check` target runs lint + tests + build together and is the recommended pre-commit gate.

## Testing

Unit tests use mock HTTP servers and do not require a Railway account:

```shell
make test
```

Acceptance tests create real resources and require a Railway account token:

```shell
export RAILWAY_TOKEN="your-account-token"
export RAILWAY_TEST_WORKSPACE_ID="your-workspace-id"
make testacc
```

The test suite automatically creates and destroys a fixture project for each run. If a run crashes, the next run cleans up orphaned fixtures automatically.

Find your workspace ID in the Railway dashboard URL: `https://railway.com/workspace/<workspace-id>`.

Both targets automatically set the OpenTofu compatibility environment variables. If running `go test` directly, you must set them yourself:

```shell
TF_ACC_TERRAFORM_PATH="$(which tofu)" \
TF_ACC_PROVIDER_NAMESPACE="jamesprnich" \
TF_ACC_PROVIDER_HOST="registry.opentofu.org" \
go test ./internal/provider/ -v
```

## Schema Versioning

The provider tracks the Railway GraphQL schema version. To check for schema drift:

```shell
./scripts/check-schema.sh
```

## Releasing

See [RELEASING.md](RELEASING.md). Pull requests run build, lint and unit tests. The **Full test suite** workflow (every acceptance test against Railway, plus an upgrade test) is started by a maintainer when a change warrants it, and always before a release: a release is published only after it passes on the exact commit. Every new resource or behaviour change adds an acceptance test.

## Documentation

Registry docs live in `docs/resources/` and `docs/data-sources/`. Examples live in `examples/resources/` and `examples/data-sources/`.

When adding a new resource, create:
- `docs/resources/<name>.md` — registry documentation page
- `examples/resources/railway_<name>/resource.tf` — example configuration
- `examples/resources/railway_<name>/import.sh` — import command example
