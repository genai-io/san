# Multi-Session Collaboration Unification

> Status: Implemented on `feat/peer-unified-multisession` (replacing `SendMessage`, `/group`, `internal/group`, and `DeskGroup`).

## Core Principle

Keep only **two** collaboration primitives across San:
- **In-session**: `Subagent` (`start` | `continue` | `inspect` | `list` | `kill`).
- **Cross-session**: `Peer` (`list` | `inspect` | `send`) over the single `~/.san/desk/` local session registry, with optional `san desk` control room (`DeskSession`, `DeskMessage`, `DeskWatch`).

## Delivered Architecture

1. **Single `~/.san/desk/` substrate**: Every interactive session auto-registers under `~/.san/desk/sessions/<name>/{state.json,live.json,recap.json,inbox/,ctrl/}` with zero join ritual.
2. **Minimal `Peer` tool**: Parent-only, default `deferred`. `list` and `inspect` are read-only (auto-permitted); `send` delivers `<peer-message>` directly to local peers or reports to `"desk"`. Unattended peer exchanges pause after 5 consecutive unattended turns until the user types.
3. **Optional `san desk` overlay**: Uses the same registry with 3 tools (`DeskSession`, `DeskMessage`, `DeskWatch`); `DeskSession(update, group=...)` sets a lightweight `group` tag for broadcast filtering.
