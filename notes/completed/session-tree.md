# Session Tree Redesign

Completed on branch `feat/session-tree` from `upstream/main` (`4a4f33cb8`).

## Summary

Unified San's event-sourced, single-writer persistence with Pi's tree-structured
session management primitives while adhering strictly to San's closed
`<object>.<action>` vocabulary and `genai-io` Go naming conventions:

- **Tree event model (`internal/session`)**:
  - Added `Event.Parent` (`1 <= Parent < Seq` for tree nodes; `Parent == 0` for
    root `session.create`, `branch.switch` and detached `inference.finish`).
  - Added 3 explicit tree/context events: `branch.switch`,
    `branch.summarize` and `context.edit` (with `PatchField[ai.Content]`).
  - Extended `ContextCompactPayload` with `TokensBefore` and shared
    `CompactDetails` (`ReadFiles`, `ModifiedFiles`, `SplitTurn`).
  - Added `Attrs.Labels` (`map[uint64]string`) for lock-free node bookmarks.
  - Replaced hot-path JSON deep copies in `Projection` with typed cloning
    (`clone.go`).
  - Implemented `Tree`, `Node`, `BranchTarget`, `SnapshotAt`, `SwitchBranch`,
    `SummarizeBranch`, `EditContext`, active-path-extracting `Fork` (with
    optional `FullTree`), `OpenMemoryStore` and `Store.Export` (`ExportJSONL` /
    `ExportHTML`).
  - Switched project directory naming to readable plaintext
    `~/.san/projects/--<encoded-path>--/`.
- **Compaction and runtime (`internal/core`, `internal/runtime`)**:
  - Added `core.SplitTurnCompaction` for oversized single-turn splits and
    `core.PrepareBranchSummary` (two-pass cumulative file tracking + reverse
    token-budgeted collection).
  - Added `runtime.SwitchBranch` and `runtime.SummarizeBranchRequest`.
- **CLI & TUI (`cmd/san`, `internal/app/cli`, `internal/app/tui`)**:
  - Added `--no-session` ephemeral mode backed by `session.OpenMemoryStore`.
  - Extended `san export` with `--format html|jsonl` and `--full-tree`.
- **Docs**:
  - Updated `docs/features/session-management.md`,
    `docs/features/session-management.zh.md` and `docs/packages/session.md`
    with architecture diagrams and JSONL/Go/CLI examples.
