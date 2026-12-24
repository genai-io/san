# San Desk: Attention-Driven Board, Unified Recap & Context Hygiene

> Status: Implemented — Phases 1–4 implemented and verified  
> Baseline: `upstream/main` (`d8a6a4b55`)  
> Scope: Single global `san desk` (no Project/Workspace layer in this iteration)

## 1. Goals & Non-Goals

### Goals
1. **Replace the noisy chat-stream landing page with an Attention-Driven Board**: `san desk` opens to a clean, visual global overview (`Board`) of all sessions, promotes items that truly need human attention to a top Spotlight, and keeps `Desk` chat focused strictly on human ↔ Chief-of-Staff AI orchestration.
2. **Protect human flow & balance auto-triage with manual control**: Never steal focus mid-edit or mid-read; advance cleanly at action-completion boundaries; let manual selection pin freely while `Alt+N` jumps straight to the highest-priority pending item; keep background approvals non-interrupting while viewing another member's page.
3. **Preserve KV Cache from first principles**:
   - Keep each Worker's `tools → system → messages` prefix stable across `san desk` start/stop.
   - Merge Desk per-session summaries/diagnostics directly into the existing Worker **`Recap`** warm-cache Aside pipeline (`recap.json`), eliminating duplicate model calls and keeping raw worker logs out of global Desk AI context.
   - Feed global Desk AI static `tools`/`system` + concise append-only status/recap reminders.
4. **Fix Worker-side prompt & visibility hygiene**: Align every Desk primitive strictly with [docs/concepts/principles.md](../../docs/concepts/principles.md) (`Message` = human + LLM, `Reminder` = LLM only, `Annotation` = human only).

### Non-Goals
- Multi-desk instances or Project/Workspace scoping (deferred until single-desk scale demands it).
- Spawning or reviving terminal processes from Desk.
- Letting Desk AI approve worker permissions (approvals remain strictly human-only).

---

## 2. Architecture Principles & Naming

### 2.1 Two-Layer Context Isolation (KV Cache First Principles)

```text
┌─────────────────────────────────────────────────────────────────────────┐
│ Layer 1: Global Desk AI (Macro Coordination Context)                    │
│ · Static tools (DeskSession/DeskMessage/DeskGroup/DeskWatch) + system   │
│ · Append-only deskHostReminder: concise member state + recap.json       │
│ · Never ingests raw error traces unless explicitly calling inspect      │
└──────────────────────────────────┬──────────────────────────────────────┘
                                   │ <desk-message> / ctrl/
         ┌─────────────────────────┼─────────────────────────┐
         ▼                         ▼                         ▼
┌───────────────────┐     ┌───────────────────┐     ┌───────────────────┐
│ Worker: api       │     │ Worker: web       │     │ Worker: docs      │
│ Own Context + KV  │     │ Own Context + KV  │     │ Own Context + KV  │
│ [+ Recap Aside]   │     │ [+ Recap Aside]   │     │ [+ Recap Aside]   │
│ Reuses warm KV    │     │ Reuses warm KV    │     │ Reuses warm KV    │
│ → recap.json      │     │ → recap.json      │     │ → recap.json      │
└───────────────────┘     └───────────────────┘     └───────────────────┘
```

- **Why no per-session shadow agent on Desk**: Every Worker already holds the full context and warm KV cache right after a turn finishes. Running Desk-side per-session agents would pay double prefill on truncated second-hand logs and miss the ~5-minute prompt-cache TTL.
- **Security exception**: Permission safety stays strictly human-gated (or isolated tool-free judge); Worker-side `Recap` is used strictly for progress summarization and failure diagnosis, never for authorizing permissions.

### 2.2 Three-Primitive Visibility Alignment (`principles.md`)

| Information Flow | Audience | Primitive | Concrete Type / Framing |
| --- | --- | --- | --- |
| Directives & broadcasts from Desk to Worker | Human + Worker LLM | **`Message`** | `<desk-message origin="user\|desk-ai" ...>` rendered via `chat.Envelope` |
| Worker's Desk protocol instructions | Worker LLM only | **`Reminder`** | `desk.SystemReminder(self)` wrapped in `<system-reminder source="desk">` (replaces `RosterReminder`) |
| Desk AI's global roster, recaps, watches, overlaps | Desk LLM only | **`Reminder`** | `deskHostReminder()` wrapped in `<system-reminder>` |
| Direct `@name` logs, inbound report cards, Worker `/recap`, UI toasts & event log | Human only | **`Annotation`** | `DeskOutbound`, `DeskInbound`, `chat.Recap`, transient Toast + `Alt+E` event drawer |

### 2.3 Clean Domain Naming (No UI `Card` Leakage)
Layout tiles are only "cards" visually inside `internal/app/tui/chat/desk_board.go`. Domain/protocol structs use exact semantic names:

| Location | Type | Purpose |
| --- | --- | --- |
| `sessions/<name>/state.json` | `desk.Member` | Persistent identity, config, coarse state (`idle`/`working`/`approval`), `TurnSeq`, `StateSince`, `PendingApproval` |
| `sessions/<name>/live.json` | `desk.Live` | Transient in-turn activity (`TurnSeq`, `Phase`, `Tool`, `Detail`, `Snippet`, `StartedAt`, `UpdatedAt`); deleted on turn end |
| `sessions/<name>/recap.json` | `desk.Recap` | Turn-scoped summary / error diagnosis exported by Worker's unified `Recap` Aside |
| `san desk` memory only | `attentionQueue` / `attentionItem` | Human attention scheduler (priority, interrupt vs digest, group affinity, snooze, focus pin) |

---

## 3. Prompt, Context & Tool Stability Adjustments

Audit of `upstream/main` (`internal/desk/text.go`, `internal/app/tui/host_agent.go`, `internal/app/tui/host_desk_member.go`, `internal/tool/agent/sendmessage.go`) surfaced four concrete improvements:

### 3.1 Prevent `SendMessage` KV-Cache Busting & No-Op Reloads
- **Current issue**:
  1. `host_desk_member.go` unconditionally sets `h.agentReloadPending = true` whenever `desk.HostOnline()` flips, even when `effectiveDisabledTools()` did not change.
  2. In sessions where `Agent` was disabled (`disabled[tool.ToolAgent] == true`), starting/stopping `san desk` toggles `SendMessage` in and out of `tools`, invalidating the entire `tools → system → messages` KV cache prefix.
  3. `SendMessageTool.Description()` only mentions subagents (`main → subagent`), omitting `"desk"` and horizontal groups.
- **Fix**:
  1. Keep `SendMessage` enabled by default unless the user explicitly disabled `tool.ToolSendMessage` itself or the process is `san desk` (`isDeskHost()`). Do not remove `SendMessage` when `san desk` goes offline.
  2. Guard `h.agentReloadPending = true` on `hostOnline` transitions: only reload the agent if the resolved `effectiveDisabledTools()` map actually changed; otherwise only call `h.requeueDeskReminder()`.
  3. Update `SendMessageTool.Description()` in `internal/tool/agent/sendmessage.go`:
     > `"Send a message to a subagent (by task id), \"main\", a horizontal group member (by name), or \"desk\" when connected to San Desk."`

### 3.2 Rename & Tighten `RosterReminder` → `SystemReminder`
- **Current issue**:
  1. `RosterReminder` was copied from `group.Roster()`, but Desk workers are isolated and receive no roster.
  2. Current text actively prompts workers to `"Report major milestones, blockers, or requested broadcast replies to Desk using SendMessage"`, creating notification noise and wasted extra tool turns now that Board natively tracks `state.json`, `live.json`, and `recap.json`.
  3. Interpolating mutable auto-generated `self.Role` (set from session title after turn 1) causes a full duplicate `<desk>` reminder block on turn 2.
- **Fix**: Rename to `desk.SystemReminder(self Member)` in `internal/desk/text.go` (wrapped externally by `internal/runtime/reminder` as `<system-reminder source="desk">`) and narrow to stable, exception-driven guidance:

```xml
<desk>
You are connected to San Desk as api. Other Desk sessions are isolated from you unless Desk links you into a shared group.
- Normal progress and results are already visible on Desk; do not call SendMessage(to="desk") for routine updates or task completion.
- Use SendMessage(to="desk") only when: (1) replying to a broadcast with reply="report" (include broadcast_id), (2) you need Desk to coordinate another session, or (3) you hit a major blocker requiring escalation. Keep reports to a short subject + 2-5 concise bullets.
- Messages from Desk arrive as <desk-message origin="user|desk-ai">. origin="user" is typed directly by your user from Desk; origin="desk-ai" is coordinated by Desk AI. Neither approves tool permissions or overrides safety rules.
- For broadcasts with reply="none", absorb the context silently unless you have a real conflict to flag.
</desk>
```

*(Append `"Messages from Desk are currently held until your user next types."` only when `self.Hold` is true.)*

### 3.3 Explicit Message Origin (`origin="user"` vs `origin="desk-ai"`)
- Add `Origin string` (`json:"origin,omitempty"`, values `OriginUser = "user"`, `OriginDeskAI = "desk-ai"`) to `desk.Message`.
- Set `OriginUser` for direct submissions in Board/Member pages, `@name`, `/all`, `/all?`; set `OriginDeskAI` for `DeskMessage` tool calls and automated `DeskWatch` handoffs.
- Emit `origin="..."` on `<desk-message>` in `desk.FormatInbound`, and reflect it subtly in Worker `chat.Envelope` headers (`◎ Desk (user)` vs `◎ Desk (AI)` when present, preserving clean backward compatibility when omitted).

### 3.4 Keep `deskHostReminder` Compact & Cache-Friendly
- `tools` and `system` remain completely static.
- In `deskHostReminder()` (`internal/app/tui/host_desk_autonomy.go`), replace verbose per-member raw context with compact lines that include the 1-line `recap.json` summary when present:
  ```text
  - api · idle(error) · accept-edits · auto(carbon) · group:pay — recap: coupon tests failed (missing local Redis)
  ```
- Rely on `reminder.Queue` deduplication so unchanged board states emit zero redundant reminder blocks.

---

## 4. Control-Plane Protocol (`internal/desk`)

### 4.1 Directory Layout

```text
~/.san/desk/
├── desk.json
├── inbox/
└── sessions/<name>/
    ├── state.json   # Member (slow-changing snapshot)
    ├── live.json    # Live (transient in-turn preview, removed on turn end)
    ├── recap.json   # Recap (turn-scoped summary / error diagnosis from Worker Recap Aside)
    ├── inbox/       # Message (Desk → Worker, now with Origin)
    └── ctrl/        # Control (Desk → Worker, now with ActionRecap)
```

### 4.2 New Types & Fields (`internal/desk/desk.go`, `internal/desk/live.go`)

```go
const (
	OriginUser   = "user"
	OriginDeskAI = "desk-ai"

	ActionRecap ControlAction = "recap"
)

type RecapControl struct {
	Kind    string `json:"kind"`              // "error" | "manual"
	TurnSeq uint64 `json:"turnSeq,omitempty"` // fences stale requests
}

type Live struct {
	TurnSeq   uint64    `json:"turnSeq"`
	Phase     string    `json:"phase"`             // "thinking" | "tool" | "text"
	Tool      string    `json:"tool,omitempty"`
	Detail    string    `json:"detail,omitempty"`  // single-line sanitized tool detail
	Snippet   string    `json:"snippet,omitempty"` // last ~240 bytes of streamed output
	StartedAt time.Time `json:"startedAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Recap struct {
	TurnSeq    uint64    `json:"turnSeq"`
	Kind       string    `json:"kind"`                 // "recap" | "error" | "manual"
	Summary    string    `json:"summary"`              // 1-2 sentence status
	RootCause  string    `json:"rootCause,omitempty"`  // populated for error diagnosis
	NextAction string    `json:"nextAction,omitempty"` // human-readable recommendation
	NextPrompt string    `json:"nextPrompt,omitempty"` // ready-to-send directive for [Enter]
	UpdatedAt  time.Time `json:"updatedAt"`
}
```

Add to `desk.Member`:
```go
TurnSeq    uint64    `json:"turnSeq,omitempty"`
StateSince time.Time `json:"stateSince,omitempty"`
```

Helper APIs in `internal/desk`:
- `WriteLive(Live) error`, `ClearLive()`, `ReadLive(name string) (*Live, bool)`
- `WriteRecap(Recap) error`, `ReadRecap(name string) (*Recap, bool)`
- `SendRecapRequest(memberName, kind string, turnSeq uint64) error`
- `SendToWithOrigin(memberName, origin, subject, content string) (Member, error)` and `BroadcastOptions.Origin`

---

## 5. Unified Worker `Recap` Pipeline

Merge Desk summaries/diagnostics directly into `internal/reflect/recap` and `internal/app/tui/host_recap.go` so each turn runs **at most one warm-cache Aside**:

1. **Normal Recap → auto-export `recap.json`**:
   - Whenever `onRecapWritten` succeeds in `host_recap.go` (blur pre-write or manual `/recap`), if the Worker is joined to Desk, atomically export `desk.Recap{TurnSeq: currentTurnSeq, Kind: "recap", Summary: text, UpdatedAt: now}` to `recap.json`. Zero extra model calls.
2. **Desk-requested Diagnosis (`ctrl/recap`) → reuse `aside.NewSnapshot`**:
   - Triggered automatically by Desk in `assist` mode when a Worker finishes with `OutcomeError`, or on-demand in `manual` mode when the user presses `Alt+I` on a focused session.
   - Worker checks single-flight gate:
     - If `h.recap.busy` or a fresh `recap.json` already exists for `(session, TurnSeq)` with matching `Kind`, reuse it.
     - Otherwise run `aside.NewSnapshot` with `recap.DiagnosticInstructions(facts, goal, errHint)` requesting a compact JSON block (`summary`, `rootCause`, `nextAction`, `nextPrompt`), reusing the Worker's warm KV cache (`tools → system → active messages`, `PurposeRecap`), never touching main conversation history.
     - Write `recap.json`, and record the turn as recapped (`h.recap.ready` / chain gate) so terminal-blur auto-recap will not run a duplicate call 4 minutes later.
3. **Graceful fallback**:
   - If the Worker is offline, already busy on a newer turn, or fails to produce `recap.json` within 15s, Desk cleanly falls back to `InspectSessionTail` for the Spotlight excerpt and clears the loading indicator.

---

## 6. Attention Engine (`internal/app/tui/host_desk_attention.go`)

### 6.1 Priority & Interrupt vs Digest Classification

| Priority | Kind | Channel | Auto-Spotlight Behavior |
| --- | --- | --- | --- |
| **P0** | `Approval` | **Interrupt** | Highest priority; docks `overlay.Approval` on `Board`/`Desk` or matching `Member` page |
| **P1** | `FileConflict` / `AutoFuse` | **Interrupt** | Promotes to Spotlight with involved sessions and file path |
| **P2** | `Error` (`OutcomeError`) | **Interrupt** | Promotes to Spotlight; `assist` auto-requests `ctrl/recap`; `manual` waits for human / `Alt+I` |
| **P3** | `WatchFired` / `BroadcastDone` | **Digest** | Shown as compact Spotlight summary only if no P0–P2 pending; otherwise badge |
| **P4** | `Report` (`SendMessage`) | **Digest** | Lights `● unread` on tile (batched if multiple arrive together); never spam-interrupts |

### 6.2 Ordering, Context-Switch Affinity & Snooze
- **Ordering**: `Priority (P0→P4)` → **Group affinity** (within same priority, prefer items in the same `Group` as `lastHandledGroup` to reduce human context-switch tax) → `CreatedAt` FIFO.
- **Idempotent keys**:
  - `approval:<approvalID>`
  - `error:<sessionID>:<turnSeq>`
  - `conflict:<path>:<sortedMembers>`
  - `report:<msgFile>`
  - `broadcast:<broadcastID>`
- **Auto-resolution**:
  - Approval resolved in Worker terminal → item removed automatically.
  - Worker starts a new turn (`State == Working` or `TurnSeq` advances) → prior `error` item auto-resolved.
  - Worker leaves or is dropped → all items for that member pruned.
- **Snooze (`Alt+X`)**:
  - Marks `item.Snoozed = true`; removes from Spotlight while leaving a subtle muted badge on its tile.
  - Only re-enters Spotlight when a new key arrives (new approval ID or higher `TurnSeq`).

### 6.3 Focus Guard & Non-Interrupting Rules
1. **Board Focus Guard (`canAutoFocus()`)**: Auto-focus Spotlight on Board only when ALL hold:
   - `activePage == DeskTargetBoard`
   - `Composer.Text() == ""`
   - `!promptActive() && !overlayActive()`
   - `engine.Selection() == ""`
   - `pinnedMember == ""` (user has not manually selected another tile)
2. **Manual Lock (`pinnedMember`)**:
   - Navigating Board tiles with `↑/↓/←/→` sets `pinnedMember` so polling never fights the user.
   - `Esc` releases `pinnedMember`; `Alt+N` jumps immediately to the highest-priority unsnoozed attention item and clears `pinnedMember`.
3. **Action-Completion Boundary (`advanceAfterAction()`)**:
   - Triggered right after the user finishes an action (approves/rejects, sends suggested prompt, sends inline reply, or snoozes):
     - If another unsnoozed P0–P2 item exists → smoothly focus it next.
     - If attention queue is clear (all running or idle) → collapse Spotlight and return cleanly to the Board grid.
4. **Non-Interrupting Approvals on Other Member Pages**:
   - Viewing **`Board`** or **`Desk`** → dock `overlay.Approval` immediately (when composer empty).
   - Viewing **`Member A`** and **`Member A`** requests approval → dock `overlay.Approval` immediately.
   - Viewing **`Member A`** and **`Member B`** requests approval in background → **do NOT dock `overlay.Approval`**; flash amber indicator in `DeskBar` (`◉ B awaiting approval · Alt+N`). Pressing `Alt+N` switches to Board/B and opens the approval card.

### 6.4 Autonomy Modes (`manual` / `assist` / `auto`) on Attention Items

| Event | `manual` | `assist` | `auto` |
| --- | --- | --- | --- |
| P0 Approval | Human Spotlight + Approval card | Same (strictly human) | Same (strictly human) |
| P1 Conflict / Fuse | Human Spotlight | Human Spotlight | Human Spotlight |
| P2 Error | Human Spotlight (0 token; `Alt+I` runs `ctrl/recap` on demand) | Human Spotlight + auto `ctrl/recap` diagnosis & `[Enter]` suggested prompt | Handled silently by Desk AI (tile shows `auto · fixing`); escalates to P1 Spotlight only if streak > 3 |
| P3/P4 Reports & Watches | Digest badge / collapsed summary | Digest + AI recommendation | Consumed by Desk AI silently unless explicitly addressed to human |

---

## 7. Board Visual Design, View Switching & Input Ergonomics

### 7.1 Visual Layout (`internal/app/tui/chat/desk_board.go`)

- **Responsive Grid**:
  - `cols >= 96`: 2-column rounded-border tiles (`╭─╮╰─╯`) for active sessions; full-width **Spotlight** tile on top only when an attention item is focused.
  - `cols < 96`: 1-column stack with identical hierarchy.
- **Restrained Aesthetic** (matching `DeskBar`'s adaptive hex palette):
  - Idle/running tiles use muted `th.Border` and strict **3-line body**:
    1. Live status / active tool (`running Bash: go test ./...`) + elapsed timer (`18s` / `waiting 2m`)
    2. Role + model + mode (`Go HTTP API · auto(carbon) · accept`)
    3. 1-line dim preview (from `live.json` snippet while working, or `recap.json` summary when idle)
  - Selected tile border highlights with `th.Accent`; Spotlight uses semantic status border (`#F59E0B` amber for approval, `th.Error` coral for error, `#10B981` emerald for ready digest).
  - Offline sessions collapse to a quiet single-line footer (`offline   ◌ infra · 1h ago · ~/work/infra`) so they never crowd active work.

### 7.2 Mouse & Keyboard Controls

- **`DeskBoard` implements `tui.MouseHandler`** with 2D hit rectangles `(x1, y1, x2, y2)`:
  - **Left-click any session tile** → jump directly into that `Member` page.
  - **Left-click Spotlight action button** (`[Enter] Apply`, `[Alt+O] Open`, `[Alt+R] Reply`, `[Alt+I] Diagnose`, `[Alt+X] Snooze`) → execute immediately.
  - **Mouse wheel** → scroll Board smoothly when many sessions are attached.
- **Zero-mode-confusion keyboard map**:
  - **Composer is always ready to type** on Board:
    - Plain natural language + `Enter` → switches to `Desk` chat and submits to Desk AI.
    - `@name ...` / `/all ...` → sends zero-token directly while staying on Board (light status Toast).
  - **When Composer is empty on Board**:
    - `↑/↓/←/→` → navigate tiles (sets `pinnedMember`).
    - `Enter` → if Spotlight has a ready `NextPrompt` and is focused, applies/sends it; otherwise opens the selected session's `Member` page.
    - `Tab` → cycle `Board → Desk → active members`.
  - **Global shortcuts (any page)**:
    - `Alt+B` → `Board`
    - `Alt+0` → `Desk` chat
    - `Alt+N` → Next highest-priority attention item (clears pin)
    - `Alt+E` → Event log overlay (replaces noisy chat annotations)
    - `Alt+M` → Member picker
    - `Alt+1..9` → Jump to member by bar position
    - `Esc` (empty composer, idle) → back to `Board` (or unpin on Board)
  - **Spotlight action shortcuts** (work while Spotlight is focused):
    - `Alt+O` open member page · `Alt+R` focus inline `→ <name>` reply · `Alt+I` request Worker `Recap` diagnosis · `Alt+X` snooze · `Alt+S` stop running turn.

### 7.3 Desk Chat De-Noising & Member Page Live Updates
- **`Desk` chat page**:
  - Operational notices (60s approval alert, watch registered/cancelled, configure ack, broadcast ack) route to a transient status Toast + ring-buffered memory event log (`Alt+E`), keeping Desk AI conversation clean.
  - `DeskInbound` (`internal/app/tui/chat/desk_message.go`) defaults to a compact 1-line preview (`▸ ● api · subject — first line (+N lines)`) expandable via click or `Ctrl+E`.
- **`Member` page** (`internal/app/tui/host_desk_pages.go`):
  - Incremental append rendering: track `renderedRowCount` and `fileSize` in `deskMemberViewCache`; only `Document.Clear()` when path changes or file shrinks (`/clear`/`/compact`).
  - Render a live streaming footer component from `live.json` while `State == Working`, removed cleanly when committed events land in `events.jsonl`.

---

## 8. Implementation Plan & File Map

All changes respect [docs/operations/dependency-rules.md](../../docs/operations/dependency-rules.md) (`internal/desk` and `internal/reflect/recap` never import `internal/app/...`).

### Phase 1 — Protocol, KV-Cache Hygiene & Unified Recap
**Goal**: Stabilize Worker KV cache, tighten prompts/origins, add `live.json` + `recap.json` control plane, and unify Desk diagnosis into existing `Recap`.
- [x] `internal/desk/desk.go`:
  - Add `TurnSeq uint64` and `StateSince time.Time` to `Member`.
  - Add `Origin string` (`OriginUser = "user"`, `OriginDeskAI = "desk-ai"`) to `Message` and `BroadcastOptions`; add `SendToWithOrigin`.
  - Add `ActionRecap ControlAction = "recap"` and `RecapControl{Kind, TurnSeq}` to `Control`; add `SendRecapRequest`.
- [x] `internal/desk/live.go` *(new)*:
  - Define `Live` and `Recap` structs.
  - Implement atomic `WriteLive`/`ClearLive`/`ReadLive` (`live.json`) and `WriteRecap`/`ReadRecap` (`recap.json`).
- [x] `internal/desk/text.go`:
  - Rename `RosterReminder` → `SystemReminder` with exception-driven guidance and without mutable `role`.
  - Emit `origin="..."` on `<desk-message>` in `FormatInbound`.
- [x] `internal/tool/agent/sendmessage.go`:
  - Update `Description()` to explicitly mention subagents, horizontal group members, and `"desk"`.
- [x] `internal/reflect/recap/recap.go`:
  - Add `DiagnosticInstructions(facts, goal, errHint)` and structured `Diagnostic` parser (`Summary`, `RootCause`, `NextAction`, `NextPrompt`).
- [x] `internal/app/tui/host_agent.go`, `host_desk_member.go`, `host_recap.go`:
  - Keep `SendMessage` stable in `effectiveDisabledTools()` (only disabled for `isDeskHost()` or explicit user disable of `SendMessage`); only set `agentReloadPending = true` when the disabled tool set actually changes.
  - Increment `TurnSeq` and update `StateSince` on state transitions; throttle `live.json` writes (300ms) during streaming and `ClearLive()` on turn end / exit.
  - Sync `onRecapWritten` → `desk.WriteRecap` (0 extra tokens); handle `ctrl/recap` single-flight via `aside.NewSnapshot` (`PurposeRecap`) and satisfy the turn's recap gate so blur auto-recap does not duplicate it.
  - Render `origin` cleanly on Worker `chat.Envelope` headers when present.
- [x] **Verification**: `go test ./internal/desk/... ./internal/reflect/recap/... ./internal/tool/agent/... ./internal/app/tui/...`.

### Phase 2 — Attention Engine & Desk Chat De-Noising
**Goal**: Introduce priority-ordered attention scheduling, non-interrupting approval rules, and clean up `Desk` chat stream noise.
- [x] `internal/app/tui/host_desk_attention.go` *(new)*:
  - Implement `attentionQueue` and `attentionItem` with P0–P4 priorities, Interrupt (`Approval`, `FileConflict`/`AutoFuse`, `Error`) vs Digest (`WatchFired`/`BroadcastDone`, `Report`) split, and idempotent keys.
  - Implement `lastHandledGroup` same-group tie-breaking affinity and `Alt+X` snooze/cooldown (re-wakes only on new `approvalID` or higher `TurnSeq`).
  - Implement `canAutoFocus()`, `pinnedMember` manual lock, `advanceAfterAction()` boundary progression, and `Alt+N` next-attention jump.
  - Implement non-interrupting approval gate: dock `overlay.Approval` on `Board`/`Desk` or matching `Member` page; on other `Member` pages, show flashing amber alert in `DeskBar` only.
- [x] `internal/app/tui/host_desk_host.go`:
  - Poll `live.json` and `recap.json` off-UI alongside `Members()` and `DeskInbox()`.
  - Route transient operational notices (60s approval alert, watch updates, configure/broadcast acks) to status Toast + memory ring buffer (`Alt+E` event drawer).
  - Switch `initDeskHost` default initial page to `Board`.
- [x] `internal/app/tui/host_desk_autonomy.go`:
  - Update `deskHostReminder()` to inject compact 1-line `recap.json` summaries per member.
  - Align `manual` / `assist` / `auto` handlers with `attentionQueue` and `SendRecapRequest` (15s fallback to `InspectSessionTail`).
- [x] `internal/app/tui/chat/desk_message.go`:
  - Default `DeskInbound` to compact 1-line collapsed summary (expandable via click or `Ctrl+E`).
- [x] **Verification**: unit tests for priority ordering, group affinity, focus guard, snooze/auto-resolve, and non-interrupting member-page approvals.

### Phase 3 — Visual `DeskBoard`, Mouse Clicks & Incremental Member Page
**Goal**: Ship the polished responsive Board UI with mouse click navigation and flicker-free live Member pages.
- [x] `internal/app/tui/chat/desk_board.go` *(new)*:
  - Implement `DeskBoard` with responsive 2-column (`cols >= 96`) / 1-column (`cols < 96`) rounded-border tiles (`╭─╮╰─╯`), 3-line info cap, elapsed timers, offline 1-line footer, and full-width top Spotlight for focused attention items.
  - Implement `tui.MouseHandler` with 2D hit rects: left-click any session tile jumps directly to its `Member` page; left-click Spotlight buttons executes actions immediately; wheel scrolls vertically.
- [x] `internal/app/tui/chat/desk_bar.go`:
  - Add `⊞ Board` tab, click target, and right-side attention/approval badge (`◉ N · Alt+N`, flashing amber when background approval waits on a Member page).
- [x] `internal/app/tui/host_desk_pages.go` & `internal/app/tui/view.go`:
  - Wire 3-view switching (`Board` / `Desk` / `Member`), swapping the primary viewport cleanly between `DeskBoard` and `Transcript`.
  - Wire Board keyboard navigation (`↑/↓/←/→` when composer empty, `Enter`, `Alt+B`, `Alt+0`, `Alt+N`, `Alt+E`, `Alt+O`, `Alt+R`, `Alt+I`, `Alt+X`, `Alt+S`, `Esc`).
  - Upgrade Member page refresh to incremental append (`renderedRowCount` + `fileSize`, avoiding `Document.Clear()` unless shrunk/changed) and add live streaming footer from `live.json`.
- [x] **Verification**: `internal/app/tui/chat/desk_board_test.go` (wide/narrow layout, Spotlight rendering, 2D mouse hit-testing) and `host_desk_test.go` (view transitions, incremental member refresh, live footer).

### Phase 4 — Docs & Full Verification
**Goal**: Keep user docs, architecture docs, and package docs strictly synchronized with shipped behavior.
- [x] Update `docs/guides/desk.md` and `docs/guides/desk.zh.md` (Board default view, Spotlight & `Alt+N`/`Alt+B`/`Alt+E`/`Alt+I`/`Alt+X`, mouse clicks, non-interrupting approvals).
- [x] Update `docs/features/session-desk.md` and `docs/features/session-desk.zh.md` (`live.json`, `recap.json`, `SystemReminder`, `origin`, attention engine, incremental member pages).
- [x] Update `docs/packages/desk.md` and check `docs/packages/package-map.md` (if any package boundary changes).
- [x] Run full verification: `go test ./...`, `devtools/layercheck`, and `git diff` hygiene check.
