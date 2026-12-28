# Session desk — architecture and internals

[简体中文](session-desk.zh.md) · [User guide](../guides/desk.md)

This document explains how Session desk (`san desk`) works under the hood: its two-layer model, on-disk layout, message/control queues, remote approval relay, lock-free transcript flipping, and security invariants. For commands, shortcuts, and day-to-day usage, see the [Session desk guide](../guides/desk.md).

## Two Orthogonal Layers

Desk and Group solve different coordination shapes and stay completely decoupled:

```text
                       ┌───────────────────────┐
                       │   san desk (host)     │  vertical hub-and-spoke
                       │  DeskBar · AI · Cards │  (~/.san/desk/)
                       └─────┬───────────┬─────┘
                   inbox/ctrl│           │inbox/ctrl
                 ┌───────────▼──┐     ┌──▼───────────┐
                 │  api session │◄───►│ web session  │  horizontal peer mesh
                 └──────────────┘     └──────────────┘  (~/.san/desk/sessions/)
```

- **Desk (`~/.san/desk/`)** is a vertical hub-and-spoke control plane. Interactive `san` sessions auto-register on startup and remain isolated from one another by default.
- **Peer messaging (`~/.san/desk/sessions/<name>/inbox/`)** runs over the exact same registry via `Peer(list|inspect|send)` scoped to online sessions in the same Git repo/worktree or shared `group` tag (`SessionControl(action="group", ...)` / `/desk group <tag>`).

## On-Disk Layout

Every session owns one self-contained directory under `sessions/<name>/`, isolated from the control-room host files at the top level:

```text
~/.san/desk/
├── desk.json                   # host lock: { pid, procStart }
├── inbox/                      # worker -> desk reports ([]Message)
└── sessions/
    └── <name>/
        ├── state.json          # worker state snapshot (Member + TurnSeq + StateSince + PendingApproval)
        ├── live.json           # transient in-turn progress (Live, 300ms throttled, removed on turn end)
        ├── recap.json          # turn-scoped summary / diagnostic exported by Worker Recap Aside
        ├── inbox/              # desk -> worker messages & broadcasts ([]Message, with origin)
        └── ctrl/               # desk -> worker control commands ([]Control, incl. recap)
```

- **No shared writes**: workers write only their own `state.json` (via atomic temp-file + rename); senders write new timestamp-and-sequence-named files (`<unixNano>-<seq>-<from>.json`) into the target queue. Directories are `0700`, files `0600`.
- **Single-directory rename & cleanup**: claiming a name uses atomic `os.Mkdir`, renaming uses `os.Rename(oldDir, newDir)`, and leaving/removing removes `sessions/<name>/`.
- **Online detection without heartbeats**: both `desk.json` and `state.json` record `pid` and OS `procStart` (`internal/infra/process.StartTime`), preventing false positives on PID reuse.

### `state.json` (Member snapshot)

Written by the worker whenever state, group, mode, model, session path, outcome, or pending approval changes:

```json
{
  "name": "backend",
  "role": "Go HTTP API",
  "sessionID": "20261222-abc123",
  "sessionPath": "/Users/me/.san/sessions/.../20261222-abc123/events.jsonl",
  "pid": 48210,
  "procStart": "1797935012000",
  "cwd": "~/work/app",
  "state": "approval",
  "lastOutcome": "ok",
  "statusText": "approval · Bash",
  "group": "pomodoro",
  "mode": "normal",
  "model": "gemini-4-carbon (high)",
  "pendingApproval": {
    "id": "apr-7f2a",
    "toolName": "Bash",
    "command": "go test ./...",
    "workingDirectory": "/Users/me/work/app",
    "allowRules": ["Bash(go test:*)"]
  }
}
```

### Message vs. Control Separation

Chat messages and system commands travel in separate queues with distinct structs:

- **`inbox/*.json` (`Message`)** — reaches the model (carrying `origin`: `"user"` or `"desk-ai"`):
  ```json
  {
    "from": "desk",
    "origin": "user",
    "subject": "schema freeze",
    "content": "Hold migrations until 18:00.",
    "broadcast": { "id": "bc-a1b2c3d4", "requireReply": false },
    "sentAt": "2026-12-22T14:00:00Z"
  }
  ```
  `broadcast` is omitted for direct messages; when present on a worker report in `~/.san/desk/inbox/`, `broadcast.id` correlates replies for `/all?` aggregation.

- **`ctrl/*.json` (`Control`)** — executed by worker code, never enters the LLM context:
  ```json
  { "from": "desk", "action": "group.join", "group": { "group": "pomodoro", "move": false }, "sentAt": "..." }
  { "from": "desk", "action": "configure", "configure": { "mode": "accept-edits", "model": "auto" }, "sentAt": "..." }
  { "from": "desk", "action": "approval.decision", "approval": { "id": "apr-7f2a", "decision": "allow_once" }, "sentAt": "..." }
  { "from": "desk", "action": "recap", "recap": { "kind": "error", "turnSeq": 4 }, "sentAt": "..." }
  ```

Because `/desk hold on` only pauses `inbox/`, control commands (`ctrl/`) continue to execute immediately.

## Flows

### Direct Message, Broadcast, and Report

```mermaid
sequenceDiagram
    participant D as san desk
    participant FS as ~/.san/desk
    participant W as Worker TUI
    participant M as Worker Model
    D->>FS: SendTo / Broadcast<br/>writes sessions/api/inbox/<ts>-desk.json
    W->>FS: 1s poll reads inbox/ & ctrl/
    W->>FS: atomic os.Remove claims file
    alt hold == false
        W->>M: inject <desk-message> (starts turn or mid-turn)
    else hold == true
        W-->>W: notice on screen; attach on user's next input
    end
    M->>FS: Peer(action="send", to="desk", broadcast_id)<br/>writes inbox/<ts>-api.json
    D->>FS: 1s poll reads desk inbox/
    D-->>D: render DeskInbound (Markdown) & track broadcast replies
```

### Centralized Human-Only Approval Relay

```mermaid
sequenceDiagram
    participant W as Worker TUI
    participant FS as ~/.san/desk
    participant D as san desk
    participant H as Human
    W->>FS: publishDeskApproval → state.json (pendingApproval)
    D->>FS: 1s poll sees pendingApproval
    D-->>H: dock native Approval card (labeled with worker name)
    H->>D: press Enter (Allow once / session / project / Reject)
    D->>FS: SendApprovalDecision → sessions/<w>/ctrl/<ts>-desk.json
    W->>FS: 1s poll claims ctrl/ file
    W-->>W: validate from=="desk", approval.id, OnceOnly, AllowRules
    W->>FS: resolve prompt & clear pendingApproval in state.json
    D->>FS: next poll dismisses card (also auto-dismisses if answered locally)
```

## Polling, Lock-Free Flipping, and Lifecycle

- **Worker polling (`host_desk_member.go`)**: starts only in `Host.Run`, runs every 1s off the UI goroutine, and carries a monotonic `pollGen` plus `(memberName, sessionID)` so stale ticks after rename or session switch are discarded. Files are atomically claimed via `os.Remove` before execution to prevent double delivery.
- **Host polling, attention engine & animation (`host_desk_host.go`, `host_desk_attention.go`)**: polls `desk.Members()`, `live.json`, `recap.json`, and `desk.DeskInbox()` every 1s off-UI. The attention engine ranks pending items (`P0 Approval > P1 Conflict/Fuse > P2 Error > P3 Watch/Broadcast > P4 Report`) with same-Group affinity, `Alt+N` jumping, and non-interrupting approval alerts while reading another member's page. The 140ms animation loop advances `DeskBar`, the active member `DeskLiveFooter`, and status-bar wakeup indicators, gated by an `atomic.Bool` so idle desks wake 0 times.
- **Unified warm-cache Worker Recap (`host_recap.go`, `internal/reflect/recap`)**: workers export completed `Recap` summaries to `recap.json` with zero extra calls, and handle Desk `ctrl/recap` error/manual diagnosis requests through the same `aside.NewSnapshot` warm-KV-cache single-flight path. `Peer` remains stable (deferred by default) across Desk online/offline transitions to preserve worker prompt caches.
- **Conversation-native home & incremental live member pages**: the `⊞ Desk` home opens onto a zero-overhead `DeskLanding` hint and switches naturally into the conversation stream where `SessionInspect`, `SessionSend`, `SessionControl`, and `SessionHandoff` fold by default into compact single-line action summaries (batching consecutive calls into `DeskToolGroup`) and expand on click or `Ctrl+E` into interactive semantic-colored cards (click any card to jump to that member). Viewing a member reads `events.jsonl` asynchronously via `session.ReadDir` with `memberLoadGen`, incrementally appending new committed rows without clearing scroll state or selections, and renders `live.json` in a live footer while working; transient operational notices route cleanly to status Toasts.
- **Session lifecycle**:
  - Exiting a session with persisted messages calls `desk.Release()` (marks offline, clears `pendingApproval` and `state`); exiting an empty 0-message session calls `desk.Leave()` (no offline ghost).
  - `/clear` and `/fork` release/leave the outgoing session and re-attach cleanly; `/resume` reclaims offline ownership by `sessionID` (rejecting duplicate online ownership with `ErrOnlineElsewhere`).
  - `/compact` re-emits the `<desk>` reminder via `runtime.BuildParams.DeskReminder`.
  - On `san desk` startup, `PruneStale(24h)` deletes offline `sessions/<name>/` directories whose `state.json` is older than 24h and whose `inbox/` and `ctrl/` are both empty. Session transcripts under `~/.san/projects/` are never touched.
  - Desk's own conversation history is stored in a dedicated named store (`~/.san/projects/desk/sessions/` via `session.OpenNamedStore`), isolated from repository session stores and resumable from any directory via `san desk -c` / `san desk -r [id]` or `/resume`.
  - Desk runs under a dedicated `runtimeProfile` (`internal/app/tui/host_profile.go`) that disables single-repo features (ghost prompt suggestions, automatic away-recap, project auto-memory/auto-skill, Autopilot `/goal` missions, bottom `GitBar`, `/mode` inline toggle, and `@file` suggestions) across runtime hooks, slash suggestions, and Command Palette.

## Model Visibility and Overhead

| Surface | Worker (Desk offline) | Worker (Desk online or `--desk`) | `san desk` Host |
|---|---|---|---|
| System prompt | unchanged | unchanged | dedicated Chief-of-Staff identity + Desk coordination/security rules |
| `<system-reminder source="desk">` | none (0 tokens) | concise once-emitted Desk protocol (~60 tokens) | stable active roster + autonomy mode + file overlaps + active handoffs |
| Tools | `Peer` deferred unchanged | `Peer` (`to: "desk"` or `@peer`) | minimal 7-tool set (`SessionInspect`, `SessionSend`, `SessionControl`, `SessionHandoff`, `Read`, `Bash`/`PowerShell`, `AskUserQuestion`) |
| Status bar / top bar | none | `⊞ <name>` in `StatusBar` | 2-row `DeskBar` + bottom-left `⏵ assistant` / `⏵⏵ autonomous` (silent in `manual`) |

### Desk Message & Event Primitives

| Tag | Direction | UI Glyph | Role |
|---|---|---|---|
| `<desk-message>` | Desk → Worker | `⊞` | Directive or broadcast delivered into a Worker's turn (`origin="user\|desk-ai"`, optional `reply="report\|none"`). |
| `<desk-event>` | Desk host → Desk AI | `◉` | Control-room background wakeup (`error`, `turn_done`, `conflict`, `watch`, `broadcast_complete`, `report`), gated by `manual`/`assist`/`auto`. |
| `<desk-report untrusted="true">` | Worker → Desk (data) | `● <name>` | Untrusted external payload for worker reports (`DeskInbound` / `SessionInspect()`) and `SessionInspect(name=...)` tails. |

## Security Invariants

- **Human-only approvals**: Desk AI has no tool to answer approval prompts. Worker-side `ActionApprovalDecision` enforces `from == "desk"`, exact `approval.id`, and the prompt's `OnceOnly` / `AllowRules` bounds (matching `docs/operations/dependency-rules.md` Rule 4).
- **Non-waivable `yolo` escalation**: `SessionControl(action="update", mode="yolo")` is classified in `setting.UnrecoverableReason` (`ConfirmationTier`), so Autopilot judges, session grants, and project allow rules cannot waive it; the worker additionally fails closed when `settings == nil || !AllowBypass()`.
- **Untrusted framing & escaping**: worker reports (`FormatReport`) and `SessionInspect(name=...)` tails (`FormatInspect`) are wrapped in `<desk-report untrusted="true">` with case-insensitive XML tag escaping (`desk-report`, `desk-message`, `system-reminder`, `desk`).
- **TUI & terminal sanitization**: `DeskBar`, `DeskInbound`, `DeskOutbound`, `Envelope`, `Composer`, `StatusBar`, `compactToolLabel`, and OSC title writes strip ANSI escape sequences and control characters; Desk stays completely terminal-agnostic without coupling to any terminal multiplexer.

## Implementation Map

| Path | Responsibility |
|---|---|
| `internal/desk/` | Disk layout (`sessions/<name>/`: `state.json`, `live.json`, `recap.json`), atomic claim/rename/update/prune, `Message` & `Control` queues, `SystemReminder`/`FormatInbound`/`FormatReport`/`FormatInspect`, lock-free `InspectSessionTail`. |
| `internal/setting/` | `DeskSettings` (`autoJoin`, `SAN_DESK`), `RunOptions.DeskMode`, `ParseOperationMode`, `Session*` permission rules & `ConfirmationTier`. |
| `internal/tool/agent/peer.go` | `Peer` (`list` \| `inspect` \| `send`) routing to peer inboxes or `~/.san/desk/inbox/`. |
| `internal/app/tui/chat/` | `DeskBar`, `DeskLanding` (zero-overhead home hint), inline Desk tool cards (`tool_desk.go` for `SessionInspect`/`SessionSend`/`SessionControl`/`SessionHandoff`), `DeskLiveFooter`, `DeskInbound`, `DeskOutbound`, Desk `Envelope` (`origin` badges), `Composer` target prefix, `StatusBar` badge. |
| `internal/app/tui/host_desk_member.go` | Worker auto-join, `/desk` commands, 1s poll + `pollGen`, `ctrl/` execution, `live.json` streaming throttle, `recap.json` export, remote configure, approval publish/clear, lifecycle hooks. |
| `internal/app/tui/host_desk_{host,attention,autonomy,pages,commands}.go` | `san desk` control room loop, attention triage queue, autonomy guardrails & watches, `Desk`/`Member` page switching, incremental member pages, broadcasts, and Desk commands. |
| `internal/app/tui/host_desk_tools.go` | Native `SessionInspect`, `SessionSend`, `SessionControl`, and `SessionHandoff` tool implementations. |
| `cmd/san/desk.go`, `cmd/san/main.go` | `san desk` subcommand and `--desk` / `--desk-as` / `--no-desk` flags. |
