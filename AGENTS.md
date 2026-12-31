# San Agent Guide

Keep this file to repository-wide rules and pointers. Inspect the checkout for
its current structure; use the package map for ownership. Put local conventions
in the nearest `AGENTS.md` and private notes in `AGENTS.local.md` (git-ignored).

## Where to look

- [Docs and feature index](docs/index.md)
- [Package ownership](docs/packages/package-map.md)
- [Build, test, lint, and format](docs/operations/development.md)

## Before changing code

- Read the [dependency rules](docs/operations/dependency-rules.md) and
  [design principles](docs/concepts/principles.md) before editing internal packages.
- Follow [Effective Go](https://go.dev/doc/effective_go#names) and [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments): keep names short, consistent, and free of package stutter.
- Keep San-specific policy and UI here; put reusable agent primitives in
  [sdk-go](https://github.com/genai-io/sdk-go). Do not duplicate SDK behavior.
- Update relevant docs alongside architecture or workflow changes. Keep docs and
  comments concise; explain behavior and constraints, not directory listings or
  implementation history. See [file naming](docs/operations/file-naming.md) and
  [feature overview](docs/features.md).
- Keep active plans in `notes/active/` and completed plans in `notes/completed/`.
