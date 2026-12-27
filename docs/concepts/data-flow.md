# Data Flow: Input → Agent → Render

> 中文版本：[`data-flow.zh.md`](data-flow.zh.md)
>
> Companion: [`rendering.md`](rendering.md) — how the rendered output
> is composed (`tui-go` declarative layout, virtualized `tui.List`, Markdown pipeline, tool blocks).

How a keystroke (or a cron fire, or a background completion) travels through
`tui.Host` and becomes either a slash-command result or an agent response on
screen.

## Cast

The interactive TUI runs on [`github.com/genai-io/tui-go`](https://github.com/genai-io/tui-go) —
a lightweight, line-based differential terminal UI engine designed for streaming
AI agent CLIs. Three primitives drive all control flow:

- **`tui.App`** (`h.engine`) — single-owner terminal event loop and line-diff
  renderer. All UI component mutations happen on this goroutine.
- **`engine.Update(func() { ... })`** — thread-safe closure queue that marshals
  background goroutine events (agent outbox, tool progress, permissions, cron,
  async hooks, git polling, quota refresh) onto the UI goroutine, coalescing
  frame renders under `tui.App`'s frame throttle.
- **Containers + cached `tui.Node` leaves** — upper containers (`Box`, `Stack`,
  `ScrollView`, `List`) own layout and virtualization; leaf `tui.Component`
  structs (`chat.UserMessage`, `chat.AssistantMessage`, `chat.ToolCall`,
  `chat.Annotation`, `chat.Composer`, `chat.Tracker`, `chat.WaitIndicator`,
  `chat.StatusBar`, `chat.GitBar`, and `overlay.*`) embed `tui.Node`. Mutating a
  leaf calls `Changed()` (also notifying any parent `List` in `O(1)`); unchanged
  leaves hit `Node.Cache` keyed by `(width, theme.Version)`.

```
   ┌────────────────────────────────────────────────────────────────┐
   │  Inputs                                                        │
   │                                                                │
   │   keyboard        slash command       cron        async hook   │
   │     │                  │               │              │        │
   │     ▼                  ▼               ▼              ▼        │
   │  Composer.OnSubmit → handleSlashCommand  inject*      drain*   │
   │     │                  │               │              │        │
   │     └──────────────────┼───────────────┴──────────────┘        │
   │                        ▼                                       │
   │          Host.dispatchTurnWithDisplay / SyntheticTurn          │
   │                        │                                       │
   │                        ▼ runtime.SendInput → core.Agent.Append │
   └────────────────────────┼───────────────────────────────────────┘
                            │
   ┌────────────────────────┼───────────────────────────────────────┐
   │  Agent loop            ▼                                       │
   │           ┌───────────────────────┐                            │
   │           │ Queue → LLM → Tool    │   ← runs in goroutine      │
   │           │      ↘     ↙          │                            │
   │           │       Outbox          │ → core.Event stream        │
   │           └───────────────────────┘                            │
   └────────────────────────┼───────────────────────────────────────┘
                            │
   ┌────────────────────────┼───────────────────────────────────────┐
   │  Render                ▼                                       │
   │       outbox pump goroutine → engine.Update(func() { ... })    │
   │                        │                                       │
   │                        ▼                                       │
   │       Host.applyOutboxEvent → mutate active chat.* node        │
   │                        │                                       │
   │                        ▼                                       │
   │       tui.App line-diff renderer (DEC 2026 synchronized write) │
   └────────────────────────────────────────────────────────────────┘
```

## Path A — Text input

User types `hello`, presses **Enter**.

1. **`tui.App` key dispatch**: `tui-go` routes keys top-down through its focus
   and overlay stack:
   - Active centered overlay (`overlay.ModelPicker`, `overlay.Settings`,
     `overlay.ListPanel`, etc.) has first priority; `Esc` or `Ctrl+C` dismisses
     it without clearing the composer draft.
   - Active docked prompt in `View.Prompt` (`overlay.Approval`,
     `overlay.Question`, `overlay.Secret`) owns input while displayed.
   - Global host shortcuts in `Host.handleGlobalKey` (`Ctrl+C`, `Ctrl+T` thinking
     effort, `Ctrl+O` tool expand/collapse, `Shift+Tab` mode cycle, `Alt+T` task
     tracker toggle, `Esc` stream cancel).
   - Focused `chat.Composer` receives remaining keystrokes, updates completions
     (`chat.Suggestions`), and invokes `OnSubmit` on `Enter`.

2. **`Host.Submit(raw)` (`host_turn.go`)**:
   - Checks exit commands and prompt-submission hooks (`UserPromptSubmit`),
     which may block or rewrite the prompt.
   - Records the prompt to persistent input history (`history.go`,
     `~/.san/history`).
   - If a turn, compaction, or branch summary is active
     (`h.streaming || h.compacting || h.branchSummarizing`),
     ordinary messages are queued into `h.pendingQueue` (alongside any pasted
     image attachments) and shown in `chat.QueuePreview` above the dock. While
     queued, prompts remain editable (`↑`) and clearable (`Ctrl+U`). Ordinary
     user prompts inject mid-turn at the next step boundary (after a tool batch
     finishes, before the next inference); slash commands wait for the turn
     boundary. Side commands (`/btw`, `/recap`, `/desk`) still execute immediately.
   - Otherwise, dispatches slash commands (Path B), shell `!` escapes, or sends
     a user turn via `dispatchTurnWithDisplay`:
     - Resolves pasted and file-referenced images (`host_images.go`).
     - Appends a `chat.UserMessage` node to `View.Document` (`*tui.List`) —
       the visual transcript.
     - Calls `ensureRuntime()` (creating/seeding `runtime.Runtime` if not
       yet active) and `runtime.SendInput(...)` → `core.Agent.Append` (non-blocking).
     - Starts `WaitIndicator` immediately so the user sees liveness before the
       first token arrives.

## Path B — Slash command

User types `/clear`, presses **Enter**.

- `Host.Submit` recognizes the leading `/` and routes to `Host.handleSlashCommand`
  (`host_commands.go`).
- Local commands mutate host/session state directly (e.g., `/clear` stops the
  active runtime, shuts down the previous session's hook engine, calls
  `resetSessionScopedState()` to isolate `sessionPerms`, `fileViews`,
  `fileCache`, and any in-flight compaction or branch summary, creates a fresh
  draft session, resets `View.Document`, and appends a `chat.Annotation`).
- Interactive panels (`/models`, `/resume`, `/settings`, `/reflect`, `/tasks`,
  `/memory`, `/tree`, `/mcp`, `/plugin`, `/skills`, `/agents`, `/persona`,
  `/autopilot`) mount an `overlay.*` node via `engine.ShowOverlay(...)`.
- Prompt-backed commands (custom Markdown commands, `/init`, `/loop`)
  expand their prompt and rejoin Path A via `dispatchTurnWithDisplay(...)`.

## Path C — Background triggers & mail

Three producers can fire while no user is typing:

| Producer | Where it runs | Delivery path |
| --- | --- | --- |
| Cron tick | Background ticker in `host_cron_group.go` | Queued when busy; injected as a new turn at turn boundary |
| Async hook result | Hook runner goroutine (`host_background.go`) | `<hook-result>` context + optional continuation prompt |
| Subagent / background shell completion | `task` lifecycle handler → `mail.Send(mail.Main, ...)` | Forwarded to `Host` via `engine.Update`; display notice renders immediately, `<subagent-result>` (subagent) or `<shell-result>` (Bash/PowerShell) enters agent inbox |
| Desk/Peer inbox & file watcher | Background watchers (`host_desk_member.go`, `host_background.go`) | Delivered onto UI goroutine via `engine.Update` |

### Drain at step & turn boundaries

Between steps of a streaming turn (`core.Config.OnStep` → `Host.drainMidTurnQueue`),
leading non-slash prompts in `h.pendingQueue` are injected directly into the
upcoming inference so user steering takes effect immediately after the current
tool batch finishes.

When a turn finishes (`core.TurnEnded` → `finishStreaming` in `host_turn.go`), or
after compaction or branch summarization completes, `drainIdleQueues()` picks the
next pending item in priority order:

1. Queued user prompts (`h.pendingQueue`) — user input always wins (and also
   drains when the user interrupts a turn, compaction, or branch summary).
2. Deferred cron prompts.
3. Deferred async hook continuations.

### Message visibility contract

Three distinct primitives separate what the human sees from what the model sees:

| Primitive | Audience | Examples |
| --- | --- | --- |
| `*-result` / `*-message` / `<desk-event>` (`chat.Envelope`) | **LLM + human** | `<subagent-result>` (subagent completion), `<shell-result>` (shell completion), `<hook-result>` (async hook), `<subagent-message>`, `<peer-message>`, `<desk-message>` (`⊞`), and Desk wakeup `<desk-event>` (`◉`) (injected into model history, rendered in TUI) |
| `Annotation` (`session.Annotation` / `chat.Annotation`) | **Human only** | Session-fact annotations persisted for replay (`/btw`, `/recap`, Memory recall, Desk cards) and transient UI feedback (never sent to the LLM) |
| `Reminder` (`<system-reminder>`) | **LLM only** | Runtime nudges and host context injected via `internal/runtime/reminder` (hidden from the TUI transcript) |

### Subagent completion → main agent

```
   Subagent goroutine             UI goroutine (tui.App)          Main Agent goroutine
   ──────────────────             ──────────────────────          ────────────────────
   ① task finishes
       ▼
   ② task lifecycle handler → mail.Send("main")
       ▼
   ③ engine.Update(func()) ─────► ④ Host.deliverMainMail(owner, msg)
                                       ├─ append chat.Envelope / chat.Annotation immediately
                                       ├─ idle: start new turn with <subagent-result>
                                       └─ running: runtime.SendInput(content)
                                       ▼
                                    ⑤ core.Agent.Append ─────────► ⑥ running: enters at
                                                                      next step boundary
                                                                     idle: wakes Run loop
```

## Path D — Agent → render

When `ensureRuntime()` starts the agent, `Host` launches a lightweight outbox
pump goroutine (`startOutboxPump` in `host_turn.go`) that reads `core.Event`
values from the agent's `Outbox` channel and dispatches batches onto the UI
goroutine with `engine.Update(func() { ... })`.

```
agent goroutine (core.Agent.Run)
   │
   ▼ core.Event on Outbox channel
outbox pump goroutine (host_turn.go)
   │
   ▼ engine.Update(func() { h.applyOutboxEvent(ev) })
UI goroutine (host_turn.go)
   ├─ InferenceStart   → create & append chat.AssistantMessage to View.Document
   ├─ InferenceUpdate  → append text/thinking delta to activeAssistant (O(1) invalidate)
   ├─ InferenceEnd     → finalize text, update token/cost metrics, attach tool calls
   ├─ ToolStart        → create & append chat.ToolCall node (running state)
   ├─ ToolUpdate       → update streaming Bash output / Agent activity in place
   ├─ ToolEnd          → attach result / diff / status to ToolCall node, run tool effects
   ├─ Compacted        → run PostCompact, refresh memory/status, drainIdleQueues
   └─ TurnEnded        → clear WaitIndicator, persist usage, run idle hooks, drainIdleQueues
```

Because every message and tool call is a persistent `tui.Node` inside the
virtualized `View.Document` (`*tui.List`), streaming only mutates and
invalidates the active tail node. Earlier messages stay cached and untouched.
There is no two-surface "repaint zone vs immutable scrollback" split during a
session: resizing the terminal, switching themes, toggling thinking visibility,
or expanding/collapsing tool outputs re-renders existing nodes in place.

## Path E — Cancel mid-stream and resume

When the user presses **Esc** (or **Ctrl+C** with an empty draft) while a turn
is streaming:

1. `Host` calls `runtime.Cancel()`, which sets `interruptPending` and cancels
   the active `turnHandle` context — unwinding the HTTP stream and any running
   tools without tearing down the agent goroutine.
2. On the UI goroutine, `Host` dismisses any docked interaction prompt, marks
   unfinished `chat.ToolCall` nodes cancelled, marks the active assistant node
   interrupted, and clears `WaitIndicator`.
3. The agent emits `core.TurnEnded` with `StopReason: core.StopCanceled`
   (skipping idle / `Stop` hooks) and returns to its idle `waitForInput` state.
4. The next user message calls `runtime.SendInput` (`core.Agent.Append`) on the
   same live agent, preserving server-side prompt cache prefixes. Orphaned
   `tool_use` blocks are stripped automatically by the provider converters before
   the next inference.

## Human-in-the-loop interactions

Tool approvals, `AskUserQuestion`, and secret prompts share `internal/app/ask`
between TUI and ACP:

1. A tool or worker goroutine calls into `Host`'s permission/question callback
   (`host_permissions.go`), which prepares the request via `ask.PreparePermission`
   and enqueues it into `Host`'s FIFO interaction queue via `engine.Update`.
2. `Host` mounts the active prompt (`overlay.Approval`, `overlay.Question`, or
   `overlay.Secret`) into `View.Prompt` (`*tui.BoxView`) directly above the
   status bar, keeping the conversation transcript and `chat.Tracker` visible
   above it.
3. When the user confirms or denies (or cancels via `Esc`), `Host` resolves the
   `ask` channel, clears `Prompt` (automatically returning focus to
   `chat.Composer`), and advances the FIFO to the next queued request if any.

## File pointers

| Step | File |
| --- | --- |
| Host lifecycle, keys, `tui.App` wiring | [`internal/app/tui/host.go`](../../internal/app/tui/host.go) |
| Declarative view tree | [`internal/app/tui/view.go`](../../internal/app/tui/view.go) |
| Submit, outbox pump, streaming events, queues | [`internal/app/tui/host_turn.go`](../../internal/app/tui/host_turn.go) |
| Agent wiring, mail delivery, tool effects | [`internal/app/tui/host_agent.go`](../../internal/app/tui/host_agent.go) |
| Human interactions (`ask` FIFO + `Prompt`) | [`internal/app/tui/host_permissions.go`](../../internal/app/tui/host_permissions.go) |
| Slash commands & shell escapes | [`internal/app/tui/host_commands.go`](../../internal/app/tui/host_commands.go) |
| Session save/load, `/clear`, `/resume`, `/fork` | [`internal/app/tui/host_session.go`](../../internal/app/tui/host_session.go) |
| Background tasks, async hooks, git bar | [`internal/app/tui/host_background.go`](../../internal/app/tui/host_background.go) |
| Cron & group mail | [`internal/app/tui/host_cron_group.go`](../../internal/app/tui/host_cron_group.go) |
| Runtime `Cancel` / lifecycle | [`internal/runtime/runtime.go`](../../internal/runtime/runtime.go) |
| Core `Run` loop & turn cancellation | [`internal/core/run.go`](../../internal/core/run.go) |
