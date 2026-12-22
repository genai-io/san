# Session Desk (`san desk`)

[简体中文](desk.zh.md) · [Architecture & internals](../features/session-desk.md)

Session Desk (`san desk`) is a terminal-native multi-session control room and Group orchestrator built on `tui-go` and San's file-based control plane.

## Two Orthogonal Layers

- **Desk (`~/.san/desk/`) — vertical hub-and-spoke**: Connects individual San sessions to a single `san desk` control room. Attached sessions remain isolated from one another by default; they report status, config (`mode`/`model`/`thinking`), and results to Desk, and receive directives, broadcasts, or control commands from Desk.
- **Group (`~/.san/groups/<g>/`) — horizontal peer mesh**: Peer-to-peer collaboration via `/group`. A session attached to Desk can simultaneously belong to a Group, joined manually or orchestrated from Desk via `/link` / `/unlink` or `DeskGroup`.

## Zero-Config Attachment

Interactive `san` sessions auto-register with Desk by default — start `san` normally in any terminal (`tmux`, `rex`, Ghostty, VS Code, etc.) and open `san desk` whenever you want a unified control room. When `san desk` is not running, attached sessions incur zero extra prompt tokens and zero status-bar clutter.

- Default: run `san` normally, then run `san desk`
- Optional custom name: `san --desk-as api`
- Opt-out per session: `san --no-desk` or `/desk off` (keeps any horizontal Group intact)
- Opt-out globally: `SAN_DESK=0` or `"desk": { "autoJoin": false }` in `~/.san/settings.json`
- Stale offline cleanup: offline entries with empty inboxes are pruned automatically after 24h on Desk startup (never deletes session transcripts)
- In-session commands: `/desk` (join or show status), `/desk hold on|off`, `/desk off`, `/name <name> [--role TEXT]`
- Non-interactive runs (`san -p`, subagents, `--no-session` without `--desk`) never auto-join Desk. Empty 0-message sessions leave cleanly on exit without leaving offline ghosts.

## Control Room UI (`san desk`)

`san desk` runs in fullscreen mode with a 2-row top bar (`DeskBar`) leaving ~95% canvas space:

- **Active vs. Offline zones**: Online sessions appear on the left; offline/stopped sessions sit quietly to the right of a muted `│` divider.
- **State icons** (140ms fluid animation when active; zero redraws when all idle):
  - `◎ Desk` — control room hub
  - `●` — online ready (emerald; gentle pulse + bold name on unread report)
  - `◜ ◠ ◝ ◞ ◡ ◟` — working (rotating blue-cyan arc)
  - `◉ ↔ ◎` — awaiting approval (amber radar pulse)
  - `⊘` — last turn failed (red)
  - `◌` — offline / stopped (dim dotted circle)
- **Inline Group pills**: Members sharing the same Group automatically cluster as `[ pomodoro · ● backend ─━●━─ ◜ frontend ]`.
- **Right-edge status**: Shows `◉ N awaiting approval` in amber when any worker needs approval, otherwise subtle `Tab ⇄ · Alt+M`. Narrow terminals fold overflow into a clickable `○ +N` picker.
- **Lock-free read-only page flipping**: Click any member in the top bar, or use `Tab` (empty composer), `Ctrl+Left/Right`, `Alt+[/]`, `Alt+0..9`, or `Alt+M` (picker overlay). Viewing a member reads its persisted `events.jsonl` lock-free; typing on that page sends directly to that member with zero Desk AI tokens.
- **Markdown reports & distinct worker envelopes**: Worker reports via `SendMessage(to: "desk")` render directly in Desk using San's native Markdown engine (zero Desk AI tokens). On the worker side, inbound Desk messages visually distinguish direct directives (`◎ Desk · ...`) from broadcasts (`◉ Desk [broadcast] · ...` / `[broadcast · reply]`).

## Centralized Human-Only Approval Relay

When an attached worker hits a permission gate, the native approval card docks directly at the bottom of `san desk` (labeled with the worker's name and queued count). You can approve (`Allow once`, `Allow session`, `Always allow in project`) or reject without switching terminals — whichever terminal you answer first wins and dismisses the other automatically.

## Shortcuts & Desk AI Tools

Direct shortcuts bypass Desk AI (zero tokens):

- `@<name> <msg>` — send directly to a member
- `@all <msg>` / `/all <msg>` — FYI broadcast to online members (no reply storm)
- `/all? <msg>` — broadcast requesting one report per member, aggregated by short `broadcastID` (`[bc-xxxx]`)
- `/link <group> <m1> <m2>... [--move]` — link members into a horizontal Group
- `/unlink <group> [member]` — unlink a member or disband the Group
- `/name <old> <new> [--role TEXT]` — rename a session and/or set its purpose (or `/name <new>` on a member page)
- `/drop <m1> [m2...]` / `/drop --keep <m1>...` — dismiss sessions from Desk without deleting their history
- `/brief` — instant overview across all members (state, mode, model, thinking effort, group, role)

Natural-language messages on the `Desk` page go to the Desk Chief-of-Staff AI, which exposes **4 Desk-only native tools** (while hiding worker-side `SendMessage` to avoid ambiguity):

| Tool | Purpose | Key Actions / Parameters |
| --- | --- | --- |
| `DeskSession` | Inspect, list models, configure, or remove sessions | `inspect`, `models`, `update` (`new_name`, `role`, `mode`, `model`, `thinking`), `remove` (`keep_only`) |
| `DeskMessage` | Send to 1+ sessions or broadcast to all / a group | `to` (`["api"]`, `["api","web"]`, `["all"]`), `group`, `except`, `reply` (`"none"` \| `"report"`) |
| `DeskGroup` | Orchestrate horizontal peer Groups | `link`, `unlink`, `disband` (`group`, `members`, `move`) |
| `DeskWatch` | One-shot handoff triggers (fires only on clean `ok` outcome) | `add`, `list`, `cancel` (`source`, `target`, `prompt`, `id`) |

## Security Invariants

- **Human-only approvals**: Desk AI has no tool to answer worker approval prompts; approval decisions can only be emitted by human interaction with `san desk`'s docked approval card.
- **Permission escalation gate**: Desk orchestration calls execute smoothly without confirmation spam, except escalating a worker's `mode` to `yolo` (`bypassPermissions`), which hits San's non-judgeable confirmation tier (cannot be waived by Autopilot or session/project allow rules) and obeys the worker's `allowBypass` setting.
- **Control channel isolation**: Messages and broadcasts travel via `~/.san/desk/sessions/<self>/inbox/`, while control commands (`group.join`, `group.leave`, `configure`, `approval.decision`) travel in a separate `~/.san/desk/sessions/<self>/ctrl/` queue and are honored only when `from == "desk"`, never from horizontal `~/.san/groups/`.
- **Untrusted report framing**: Inbound worker reports and `DeskSession(inspect)` transcript tails are wrapped in `<desk-report untrusted="true">` when surfaced to Desk AI.
