# Development

## Common Commands

```bash
make build
make test
make lint
make format
make test-inspector-ui
make ci
```

The inspector UI regression tests use Node's built-in test runner (Node 18+),
with no npm dependencies or browser installation. `make ci` runs them as well as
the Go build, lint, and unit/integration tests with race detection and coverage.
The instrumented tests have a five-minute timeout per package for CI headroom.

Build targets do not rewrite source files. `make format` is the explicit
mutating command; `make release` runs `format-check` and fails when the tree
needs formatting.

## Live Autopilot checks

To evaluate [all four decisions](../guides/autopilot.md#how-decisions-work), set a connected `vendor/model`. This sends synthetic prompts to the provider, may incur charges and never runs tools. The test skips by default.

```bash
SAN_AUTOPILOT_EVAL_MODEL=vendor/model go test ./internal/app/tui -run '^TestAutopilotLiveDecisions$' -count=1 -v
```

## Sandbox-Friendly Test Command

Some environments block writes to the default Go build cache. Use a writable
cache when needed:

```bash
GOCACHE=/private/tmp/san-go-build-cache go test ./...
```

## Formatting

`make format` runs `gofmt` and `goimports`. Install `goimports` with:

```bash
make install-format-tools
```

## Linting

`make lint` runs five checks, and CI runs the same target:

| check | what it catches |
| --- | --- |
| `go vet` | the standard suspicious-construct set |
| `make format-check` | files `gofmt` / `goimports` would rewrite |
| `make lint-go` | the linters configured in `.golangci.yml` |
| `make lint-dead` | functions no binary or test reaches (`deadcode -test`); move test-only helpers into `_test.go` files |
| `make lint-layers` | production or test imports that violate the layer order, plus packages missing from the map |

`make lint-go` and `make lint-dead` install `golangci-lint` and `deadcode` on
first use; `make install-lint-tools` does it ahead of time. The configured linters report defects rather than style,
so the tree is kept at zero findings — see the comment at the top of
`.golangci.yml` for the rule on adding one.

After upgrading Go, run `make install-lint-tools` again. The pinned linter
must support the compiler's export format as well as the Go language version.

Tool installs run through `$(RETRY)` in the Makefile — five attempts with
linear backoff — because transient `proxy.golang.org` / `sum.golang.org`
errors are common enough to fail a build on their own. CI also caches
`~/go/bin` under a key derived from the Makefile, so a cache hit downloads
nothing at all.

## Vulnerability Scanning

```bash
make vulncheck
```

`govulncheck` reports known vulnerabilities the code can actually reach — an
advisory in a package nothing calls is not reported — so a finding is a real
exposure and CI gates on it. Two sources need attention when it goes red:

- **A module.** Bump it; Dependabot opens a grouped `gomod` PR weekly and will
  usually get there first.
- **The Go standard library.** Bump the `go-version` pin in
  `.github/workflows/ci.yml` and `release.yml` to the current patch release of
  that line. Dependabot does not track the toolchain pin.

CI also runs the scan weekly, so an advisory published against a dependency
already in `go.mod` surfaces without waiting for the next pull request.

The standard-library half of the report reflects **your local toolchain**, not
the CI pin, so a contributor on a newer Go than CI can see findings CI does not
(and should still upgrade their own Go — the binary they build really is
affected). To reproduce exactly what CI sees, build the scanner with CI's Go
version:

```bash
GOTOOLCHAIN=go1.27.4 go install golang.org/x/vuln/cmd/govulncheck@v1.7.0
GOTOOLCHAIN=go1.27.4 make vulncheck
```
