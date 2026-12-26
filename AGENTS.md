# baseveo-rest

Baseveo Go service: REST API over a Postgres schema, run with the caller's role. API and configuration in `README.md`.

## Commands

- `make test`: unit tests (`go test -race ./...`), without a database
- `make test-integration`: tests on a real Postgres; requires `BASEVEO_REST_TEST_DATABASE_URL` pointing to a throwaway database, as a superuser
- `make lint`: golangci-lint v2, `integration` files included
- `make check`: lint, unit tests and build, to run before handing in a change
- End-to-end (`.github/workflows/e2e.yml`): pull requests and manual runs use the shared source stack workflow pinned in this repository.
- CI (`.github/workflows/check.yml`, on every push to `main` and every pull request): lint, `make test build`, then `make test-integration` on a throwaway Postgres 18
- DCO (`.github/workflows/dco.yml`, on every pull request): fails if a commit is not signed off by its own author; rules in `CONTRIBUTING.md` of `Baseveo/.github`
- Security (`.github/workflows/security.yml`, on every push to `main`, every pull request and every Monday): govulncheck, gitleaks on the whole history and zizmor on the workflows, through the workflow shared in `Baseveo/.github` and pinned to one of its commits; false positives of gitleaks go in `.gitleaksignore`
- Release (`.github/workflows/release.yml`, on every `v*.*.*` tag): amd64 and arm64 image pushed to `ghcr.io/baseveo/baseveo-rest`

## Structure

- `internal/query`: request parameters and body into parameterized SQL (`build.go` for tables, `call.go` for `/rpc`), without database access; structured errors in `errors.go`
- `internal/openapi`: the OpenAPI 3.1 document of `GET /`, with only the tables and functions the caller's role may use
- `internal/tables`: HTTP API, caller identity, `Database` interface and errors
- `internal/postgres`: reading the catalog (tables, and callable functions in `functions.go`), running with `SET LOCAL ROLE`, translating Postgres errors and name suggestions (`errors.go`), embedded migrations (`migrations/`)
- `internal/health`: `GET /healthz`, with the version the service was built as; `GET /readyz` comes from baseveo-go's `readiness`
- `internal/config`: environment variables

## Security rules not to break

- No request text goes into the SQL: identifiers come from the catalog (and are quoted), values are always bound parameters.
- Each request runs in its own transaction with `SET LOCAL ROLE` and `set_config(..., true)`: nothing leaks from one request to another through the pool.
- The role comes from a closed list (`anon`, `authenticated`, `service_role`); `authenticated` requires a user ID.
- `PATCH` and `DELETE` require a filter.
- A Postgres error's `detail` only goes to `service_role` or for a `RAISE EXCEPTION` (`P0001`): it quotes row values that RLS may hide from the caller (`writeDatabaseError`).

## Conventions

- Imports grouped as stdlib, external, then `github.com/baseveo`.
- Table-driven unit tests with testify; those in `internal/query` compare the exact SQL and arguments.
- A new migration is a new `NNNN_name.sql` file; never change a migration that has already shipped.
- The migration runner (`migrate`), running with the caller's role (`callerrole`), the closest known name to a mistyped one (`suggest`) and Postgres condition names (`pgcondition`) come from `github.com/baseveo/baseveo-go`, vendored in `vendor/`: after a new baseveo-go tag, `go get github.com/baseveo/baseveo-go@<tag> && go mod tidy && go mod vendor`.
- Every route except `GET /healthz` and `GET /readyz` registers on the `api` mux, wrapped by `gatewayauth` (baseveo-go): nothing else on the root mux, otherwise the route accepts identity headers from anyone.
