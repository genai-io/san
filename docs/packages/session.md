---
package: github.com/genai-io/san/internal/session
layer: feature
---

# session

Owns canonical project/session identity, durable append-only event trees,
active-path projections, assets, export and retention. TUI, print, ACP, hooks,
utility completions, subagents and the inspector share this one backend.

## Entrypoints and ownership

- `OpenStore(ctx, startDir)` resolves the project on disk.
  `OpenMemoryStore(projectID, workspace, cwd)` returns an ephemeral in-memory
  store with identical single-writer and projection semantics (backs
  `san --no-session` and fast tests).
- `Store.Create`, `Open` and `Fork` return a `*Session` holding an exclusive
  writer lease. Close every opened session before closing its store.
- `Store.Read(ctx, id)` and `Store.ReadTree(ctx, id)` return immutable
  projections and trees without acquiring a writer. `Get`, `List`, `Events`,
  `Attrs`, `ContextRequest`, `InferenceRequest`, `CommittedBatches` and
  `Export` are writer-free.
- `Session.Append` is the atomic event write boundary. `SwitchBranch`,
  `CompactBranch` and `UpdateContext` manage in-session branching and
  branch-local context patches. `Head`, `Tree`, `Snapshot` and `ProjectAt`
  expose committed state.
- `StartInference` persists the effective request before dispatch;
  `Inference.Finish` commits accepted results and accounting together (and
  commits as a detached `Parent == 0` meta event if the user switched branches
  while a background call was in flight).
- `Recorder` and `Completion` adapt core inference, tool, permission, hook and
  utility-call admissions without redirecting across displayed sessions.

## Tree model and event families

Events are identified by monotonic `Seq` (starting at 1) and form an acyclic
tree via `Parent` (`1 <= Parent < Seq`):

- **Root (`Seq == 1, Parent == 0`)**: `session.create`.
- **Session-wide meta events (`Parent == 0, Seq > 1`)**: `branch.update`
  (persists active `Head`) and detached `inference.finish` (closes accounting
  on another branch without moving `Head`).
- **Tree node events (`1 <= Parent < Seq`)**: `session.update`,
  `branch.compact`, `message.append`, `context.compact`, `context.update`,
  `inference.start`, `inference.finish`, `permission.decide`, `tool.finish`,
  `instructions.update`, `toolset.update`, `skills.update`, `hook.finish`,
  `annotation.add`.

All 16 families use San's closed 8-action vocabulary (`create`, `update`,
`append`, `compact`, `start`, `finish`, `decide`, `add`).

- `Projection` folds strictly along the active path `1 -> ... -> Head`,
  applying the latest `context.compact` (`Through`, `TokensBefore`,
  `CompactDetails`), keeping `branch.compact` summaries, and applying
  branch-local `context.update` patches (`ClearField` omits, `SetField`
  replaces model-visible content while preserving raw `Messages()` and
  `ChatRows()`).
- `Projection.TotalUsage()` tracks cumulative token accounting across all
  branches. `ProjectAt(seq)` walks only the O(depth) ancestor path
  `1 -> ... -> seq`, enabling exact historical request reconstruction on any
  branch.
- `Tree` exposes `Head`, `Root`, `Node`, `Children`, `Leaves`, `BranchCount`,
  `Path`, `CommonAncestor`, `Abandoned`, `Label`, `TotalUsage`, `Projection`,
  `ProjectAt` and `ResolveTarget` (mapping user messages to `(Parent, text)`
  for editor pre-fill).

## Storage, attributes and retention

```text
~/.san/projects/--<encoded-path>--/
  project.json
  sessions/<sid>/
    events.jsonl                 sdk-go committed batches of typed events
    events.jsonl.lock            exclusive writer lease
    attrs.json                   user intent: title, archived_at, pinned, labels
    blobs/<sha256>               immutable standalone request copies
    blobs/images/                pasted image assets
    blobs/tool-result/<call-id>  complete paged tool output
  cache/<sid>.json               disposable overview (includes head, branches)
  trash/<sid>/                   whole deleted session directory
```

- `Attrs` holds user intent (`Title`, `ArchivedAt`, `Pinned`, `Labels`) under
  short metadata coordination without needing the writer lock.
- `Fork` extracts only the clean active ancestor path `1 -> ... -> Seq` by
  default (`FullTree: false`), renumbering `seq`/`parent`, remapping local
  references and `Attrs.Labels`, anchoring out-of-path `branch.compact.from`
  at the path's LCA, copying only referenced blobs, and detaching live group
  hints and unfinished background workers. `ForkOptions{FullTree: true}`
  clones the entire tree prefix unchanged.
- `Store.Export` writes portable `ExportJSONL` (active branch or full tree)
  and standalone `ExportHTML` without acquiring the writer lock.
- `Delete`, `Restore` and `Clean` manage whole-directory trash (7-day purge
  window), pin protection, dry-run retention and unreferenced blob GC.

## Files and tests

Grouped by primary concept:

- `store.go` / `store_memory.go` / `session.go` / `draft.go` — disk and
  in-memory stores, writer handles and lazy draft publication.
- `event_model.go` / `event_validation.go` / `event_projector.go` /
  `event_storage.go` / `event_log.go` / `event_query.go` / `clone.go` — typed
  events, validation, active-path projection, typed cloning and sdk-go batches.
- `tree.go` / `branch.go` — `Tree`, `Node`, `BranchTarget`, `SwitchBranch`,
  `CompactBranch`, `UpdateContext`.
- `inference.go` / `recorder.go` / `completion.go` / `input.go` — model call
  admission, request reconstruction, tool/permission/hook recording and queued
  input.
- `fork.go` / `export.go` / `attrs.go` / `overview.go` / `list.go` /
  `lifecycle.go` / `clean.go` / `blob.go` / `display*.go` / `project.go` —
  path-extracting fork, portable export, user attrs/labels, caching, listing,
  trash/retention, assets and display rows.

Run `go test -race ./internal/session` for focused validation. See
[Session management and tree-structured persistence](../features/session-management.md)
for diagrams, event examples and workflows.
