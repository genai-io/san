# Desk Pluggable Terminal Drivers (Rex & tmux)

## Goal

Enable `san desk` to supervise external CLI coding agents (`claude`, `codex`, `agy`, `opencode`, `pi`, `aider`, `gemini`, plus manually attached panes) with **zero per-agent intrusion** by integrating with terminal platforms through a pluggable `TerminalBackend` interface—shipping with built-in **Rex** and **tmux** drivers (probed concurrently and usable side by side), while keeping native `san` sessions on the rich `~/.san/desk/` protocol and keeping `san desk` 100% zero-dependency when no terminal platform is running.

## Two-Tier Capability Model

- **Tier 1 — Native `san` (`transport: "" / "native"`)**: Full file-based control plane (`~/.san/desk/sessions/<name>/`), structured approvals, remote `/model` `/mode` `/thinking`, lock-free `events.jsonl` replay, `Peer`, and exact `recentFiles`. When a native `san` runs inside Rex or tmux, it is matched by PID / process tree (never duplicated) and enriched with `TerminalRef` for one-key pane focus.
- **Tier 2 — Terminal-managed (`transport: "terminal"`, Rex & tmux)**:
  - Auto-discover known coding agent foreground processes across local sessions (`desk.terminal.scope = "all" | "current"`), plus manual `/attach` & `/drop` for arbitrary panes.
  - Real-time status via Rex `program_status` (OSC 7501: `idle`, `working`, `done`, `blocked` with `permission`/`question`/`auth`, `error`), `process`, `title`, and `rex events --json` (throttling fallback `ListPanes` to 5s while streaming); on tmux via `list-panes`, single-pass Unix `ps` process-tree inspection, spinner title hints, and a 2s rate-limited visible-viewport screen-tail probe for approval/working detection (use `on="any"` for tmux `SessionHandoff` rules).
  - `SessionInspect(name)` captures live screen tail (`rex capture -b <id> --trim --unwrap` / `tmux capture-pane -p -J`) wrapped in untrusted `<desk-report kind="inspect">` framing.
  - `SessionSend` pushes sanitized input (`rex send` + `send-key enter`; `tmux send-keys -l` / `load-buffer` + `paste-buffer -d -p` + `Enter`).
  - `SessionControl(stop)` sends `ctrl+c` / `C-c`; remote `model`/`mode`/`thinking` fail cleanly with capability errors; `new_name`/`role`/`group`/`ungroup` apply as in-host pane overrides.
  - Focus jump (`f` in session menu, `/focus`, or `Alt+F` on member page) focuses the pane in Rex or tmux while keeping `Ctrl+F` free for in-page transcript search.

## Implemented Files

1. `internal/setting/desk.go`: `DeskTerminalSettings` (`enabled`, `scope`, `agents`) + env overrides (`SAN_DESK_TERMINAL`, `SAN_DESK_TERMINAL_SCOPE`).
2. `internal/desk/desk.go` & `internal/desk/text.go`: `Agent`, `Transport`, `Capabilities`, `Terminal *TerminalRef`, `TerminalAlive` on `Member` + capability & summary helpers.
3. `internal/desk/terminal.go`, `internal/desk/terminal_rex.go`, `internal/desk/terminal_tmux.go`: `TerminalBackend`, `TerminalPane`, multi-backend `TerminalCoordinator`, `RexBackend`, and `TmuxBackend`.
4. `internal/app/tui/host_desk_*.go`, `internal/app/tui/chat/desk_board.go`, `internal/app/tui/chat/tool_desk.go`: Desk host poll + event watch, live screen view, unified Send/Stop/Configure/Remove/Focus dispatch, `/attach` `/focus`, and AI `Session*` tools.
5. Tests & docs: unit/integration tests in `internal/desk`, `internal/setting`, `internal/app/tui`; updated `docs/guides/desk.md`, `docs/guides/desk.zh.md`, `docs/guides/slash-commands.md`, and `docs/packages/desk.md`.

## Future Drivers

Additional terminal platforms (`wezterm`, `kitty`, `iterm2`) can implement `desk.TerminalBackend` and register in `DiscoverTerminalBackends` without touching `internal/app/tui/`.
