# Coding standards

## Go

- `context.Context` is the first parameter of anything that blocks. Every external call has a deadline.
- Wrap errors with the operation: `fmt.Errorf("load route snapshot: %w", err)`. Log an error once, where it is handled.
- Domain errors carry a stable code and are mapped to HTTP or gRPC status in one place.
- Interfaces are declared by their consumer and only when there is a second implementation or a test needs one.
- No package-level mutable state. Dependencies are passed to constructors.
- Every goroutine has an owner that can stop it and wait for it.
- Inject a clock wherever deadlines or backoff matter. Use `testing/synctest` where it fits.
- No `init` side effects, and no `panic` outside program start.
- New dependencies need a sentence of justification in the pull request.

## SQL

- All queries go through sqlc. No SQL is built by concatenating strings.
- Transactions are short and never held during network calls.
- State transitions include the expected state, for example `UPDATE … WHERE id = $1 AND status = 'running'`, and check the affected row count.

## Logging

- `slog` with constant messages and typed attributes.
- `error` needs attention, `warn` is unexpected but handled, `info` records state changes, `debug` is off in production.
- Never log secrets, tokens, request bodies or build output.

## TypeScript

- `strict` mode and no `any`. API types are generated, never handwritten.
- Interactive elements are keyboard accessible, and status is never shown by colour alone.
- Every view handles loading, empty, error and offline states.

## Changes

- Small pull requests that include tests and documentation.
- Contract changes are made in `openapi.yaml` or `agent.proto` first.
- Conventional commit messages.
- Changes to the agent, `authz`, `secrets` or installers need a reviewer who has read the threat model.

## CI gates

Formatting, `go vet`, linting, race-enabled tests, generated-code check, migration check, API compatibility check, vulnerability scans, web type check, tests and build.

`.github/workflows/ci.yml` runs them with these tools:

- Linting: `golangci-lint` (`.golangci.yml`) and ESLint.
- API compatibility: `oasdiff` for `openapi.yaml` and `buf breaking` for `agent.proto`, against the base commit.
- Vulnerability scans: `govulncheck` for Go and `bun audit` for the dashboard.
- Secret scanning: `gitleaks` over the whole history. False positives go in `.gitleaksignore`.

There is no image scan yet, because the repository builds no container image. Add it together with the first Dockerfile.
