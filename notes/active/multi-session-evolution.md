# Multi-Session Collaboration Unification

> Status: Implemented on `feat/peer-unified-multisession` (replacing `SendMessage`, `/group`, `internal/group`, and `DeskGroup`).

## Core Principle

Keep only **two** collaboration primitives across San:
- **In-session**: `Subagent` (`start` | `continue` | `inspect` | `list` | `kill`).
- **Cross-session**: `Peer` (`list` | `inspect` | `send`) over the single `~/.san/desk/` local session registry, with optional `san desk` control room (`DeskSession`, `DeskMessage`, `DeskWatch`).

## Delivered Architecture

1. **Single `~/.san/desk/` substrate**: Every interactive session auto-registers under `~/.san/desk/sessions/<name>/{state.json,live.json,recap.json,inbox/,ctrl/}` with its Git `RepoRoot` (resolving worktrees via `commondir`) and auto-prunes stale offline entries on `Join`.
2. **Scoped & liveness-aware `Peer` tool**: Parent-only, default `deferred`. `list`/`inspect`/`send` scope strictly to **online sessions in the same Git repo/worktree or shared `group` tag** (`/desk group <tag>` or `DeskSession(update, group=...)`); tabs idle >30m fold into a compact 1-line summary; offline sessions and unrelated repos are hidden. Unattended peer exchanges pause after 5 consecutive unattended turns until the user types.
3. **Optional `san desk` overlay**: Spans all repos on the same registry with 3 tools (`DeskSession`, `DeskMessage`, `DeskWatch`) for cross-repo orchestration, approvals, broadcasts, and watches.
