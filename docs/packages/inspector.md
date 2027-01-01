---
package: github.com/genai-io/san/internal/app/inspector
layer: app
---

# inspector

Read-only local web UI for native session events. TUI, ACP, print and child
execution use the same `internal/session` backend; the inspector does not own a
second event schema, projector or writer.

## Purpose and entrypoints

`san inspector` resolves the canonical project with `session.OpenStore` and passes
that store to `inspector.New(store *session.Store) *Server`.
`Server.Handler() http.Handler` serves an embedded SPA and a small HTTP/SSE API.
The command binds only to loopback; session contents may contain sensitive model
inputs and outputs, and the local API has no authentication. The handler also
refuses any request whose `Host` is not `127.0.0.1`, `::1` or `localhost`, so a
page that rebinds its domain to loopback (DNS rebinding) cannot read it.

Authoritative logs live under
`~/.san/projects/<project>/sessions/<sid>/events.jsonl`. There is no older-format
reader, cwd-hash partition lookup or fallback to `transcripts/`.

## Flow and API

- `GET /api/sessions`: paginated live sessions, newest file modification first.
  Returns `items` and an optional `next` cursor, with a default limit of 10 and
  maximum of 50. Reads metadata from visible rows only, with a bounded replay
  budget for latest user prompts. Explicit names win; rows with neither show
  **Untitled session**. Unsupported sessions remain discoverable.
- `GET /api/sessions/{id}/records`: JSON containing unchanged committed SDK batches
  and checked tails. A read failure returns the valid prefix, an error and bounded
  explicitly unvalidated diagnostic text; diagnostics are not projected events.
- `GET /api/sessions/{id}/state/{seq}`: validated context after the selected
  event and, at `inference.start`, the exact admitted request. Sequence `0`
  returns the latest committed context and full message history, with `seq` set
  to the last included event. Historical step snapshots omit session-wide history.
  Event sequence is not a line number or byte offset. Invalid projections fail closed.
- `GET /api/sessions/{id}/request/{seq}`: indented JSON of the admitted SDK request,
  before provider encoding. Loaded only when **Raw SDK request** is expanded.
- `GET /api/sessions/{id}/stream`: SSE of committed batches. Unchanged files are
  skipped. On change the SDK validates the log again, and the stream compares
  the prior tail chain before emitting new batches. Corruption or replacement
  closes the stream with a diagnostic. Partial suffixes wait.
- `GET /`: embedded SPA from `ui/assets/`.

`session.Store.Read`, `RequestAt`, `InferenceRequest` and `CommittedBatches`
are the authoritative read APIs. `replay.go` is an HTTP presentation adapter, not
an independent domain replay implementation. Conversation requests reconstruct
catalogues and native context at the admitted prefix; standalone requests load
verified immutable blobs. Unsupported data remains inspectable as raw diagnostic
text, never silently normalized into supported events.

The UI renders event-specific details before requesting a validated snapshot.
Tool details show recorded execution metadata separately from model-facing
results. The details pane and system prompt drawer share the selected snapshot.
**Raw batch** shows committed events; **Raw SDK request** shows the reconstructed
request without grouping reminder text. The **Auto routing** view aggregates
System 1 (`fast`) directives, latency, System 2 (`turn`) route reasons
(`sticky`, `escalate:*`, `router`, `fallback`), Prompt Cache hit ratio, and a
clickable per-inference routing trace directly from native `inference.start`
(`route`) and `inference.finish` events. Request generations and stream identity
fence stale browser responses.

## Lifecycle and configuration

Construction opens no session writer and launches no background work. Each SSE
request polls every 500 ms and stops when canceled. Reconnection starts from the
committed prefix; the browser deduplicates stable batch/event identities.
`http.Server.Shutdown` drains requests. Listing, replay, streaming and diagnostics
do not modify event logs, lock files, attrs or caches.

The CLI's `--addr` defaults to `127.0.0.1:0`; `--no-open` prints the URL instead of
launching a browser. Project identity follows Git common-directory/worktree rules,
not the startup directory's old encoded path.

## Tests and pitfalls

- `server_test.go`, `attrs_test.go`: routes, native state, title precedence and
  read-only behavior.
- `replay_regression_test.go`, `native_families_test.go`: exact request replay,
  unsupported/corrupt data, native message and event-family coverage.
- `stream_test.go`: complete batch visibility, replacement detection and
  diagnostics without splicing unrelated histories.
- `ui/app.test.cjs`: delayed responses/streams, filters and safe links.

Run `go test -race ./internal/app/inspector` and `make test-inspector-ui` for focused
checks. Do not decode raw batch payloads into a competing product projector or
acquire a writer to inspect a running session. Never present bounded unvalidated
text as accepted history or infer a tool's outcome from a missing finish.

See the [user guide](../guides/inspector.md), [session package](session.md) and
[package map](package-map.md).
