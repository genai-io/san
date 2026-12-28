# Desk Pluggable Terminal Driver (`rex` MVP)

## Goal

Enable `san desk` to supervise external CLI coding agents (`claude`, `codex`, `agy`, `opencode`, `pi`, `aider`, `gemini`, plus manually attached panes) with **zero per-agent intrusion** by integrating with terminal platforms through a pluggable `TerminalBackend` interface—starting with `rex`, while keeping native `san` sessions on the rich `~/.san/desk/` protocol and keeping `san desk` 100% zero-dependency when no terminal platform is running.

## Two-Tier Capability Model

- **Tier 1 — Native `san` (`transport: "" / "native"`)**: Full file-based control plane (`~/.san/desk/sessions/<name>/`), structured approvals, remote `/model` `/mode` `/thinking`, lock-free `events.jsonl` replay, `Peer`, and exact `recentFiles`. When a native `san` runs inside `rex`, it is matched by PID (never duplicated) and enriched with `TerminalRef` for one-key pane focus.
- **Tier 2 — Terminal-managed (`transport: "terminal"`, `rex` first)**:
  - Auto-discover known coding agent foreground processes across all local `rex` sessions by default (`desk.terminal.scope = "all" | "current"`), plus manual `/attach` & `/drop` for arbitrary panes.
  - Real-time status via Rex `program_status` (OSC 7501: `idle`, `working`, `done`, `blocked` with `permission`/`question`/`auth`, `error`), `process` (`foreground.pid/name/cwd`), `title`, and `rex events --all --json`.
  - `SessionInspect(name)` captures live screen tail (`rex capture -b <id> --trim --unwrap`) wrapped in untrusted `<desk-report kind="inspect">` framing.
  - `SessionSend` pushes text via stdin to `rex send -b <id>` + `rex send-key -b <id> enter` (checking `modes` for `bracketed_paste`).
  - `SessionControl(stop)` sends `ctrl+c` via `rex send-key -b <id> ctrl+c`; remote `model`/`mode`/`thinking` fail cleanly with capability errors; `new_name`/`role`/`group`/`ungroup` apply as in-host pane overrides.
  - Focus jump (`f` in session menu, `/focus`, or `Ctrl+F` on member page) focuses the pane in Rex (`rex focus -s <sid> <bid>`).

## Implementation Plan

1. `internal/setting/desk.go`: Add `DeskTerminalSettings` (`enabled`, `scope`, `agents`) + env overrides (`SAN_DESK_TERMINAL`, `SAN_DESK_TERMINAL_SCOPE`).
2. `internal/desk/desk.go` & `internal/desk/text.go`: Add `Agent`, `Transport`, `Capabilities`, `Terminal *TerminalRef`, `TerminalAlive` on `Member` + capability & summary helpers.
3. `internal/desk/terminal.go` & `internal/desk/terminal_rex.go`: Define `TerminalBackend`, `TerminalPane`, `TerminalCoordinator` (discovery, PID dedup, native enrichment, stable slugs, attach/detach, overrides), and `RexBackend`.
4. `internal/app/tui/host_desk_*.go`: Wire `TerminalCoordinator` into Desk host poll + debounced `WatchEvents`, member detail live screen view, unified Send/Stop/Configure/Remove/Focus dispatch, `/attach` `/focus` commands, and AI `Session*` tools.
5. Tests & docs: Race-tested unit tests in `internal/desk`, `internal/setting`, `internal/app/tui`; update `docs/guides/desk.md`, `docs/guides/desk.zh.md`, `docs/packages/desk.md`, `docs/guides/configuration.md`.
