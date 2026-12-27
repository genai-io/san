---
package: github.com/genai-io/san/internal/app/tui
layer: app
---

# Application hosts

`internal/app` is a directory, not a Go package. `cmd/san` dispatches interactive runs to `internal/app/tui`, print runs to `internal/app/cli`, and stdio protocol runs to `internal/app/acp`. The interactive shell runs on `github.com/genai-io/tui-go` (`tui.App` + `tui.Node` component tree), composing the agent loop, virtualized conversation transcript, bottom dock, overlays, mail-routed notices, and system triggers (cron, async hooks, file watcher) inside a single `tui.Host`.

## Purpose

The TUI owns composition, event routing, and declarative terminal rendering; feature services own the domain behavior.

## Contract

`tui.Host` (`internal/app/tui/host.go`) is the interactive host. Background goroutines (agent streams, tool progress, permissions, cron, hooks, file watcher, git polling) dispatch state updates onto the `tui-go` UI thread via `app.Post(...)`. Persistent UI components live in `internal/app/tui/chat` and modal/picker overlays live in `internal/app/tui/overlay`; both implement `tui.Node` and embed `tui.Cache` without importing feature business logic.

```go
package tui

// Host coordinates the tui-go App, layout tree, runtime session, and feature handles.
type Host struct {
    app        *tui.App
    view       *View           // Root VStack: Transcript (tui.List) + Dock (Queue/Tracker/Wait/Composer/Status/Git)
    runtime    *runtime.Runtime
    features   *appFeatures    // feature-layer handles
    // ...
}
```

Source 2 (agent → main) is the process-wide [`mail`](mail.md), which `Host` opens as `mail.Main`.

### Tool transcript

Compact tool rows put short results next to the call: read counts, web search
result counts, fetched output sizes, skill load status, and file-change summaries.
A short diagnostic can appear inline only if it fits without displacing the
target. Otherwise, the conversation shows up to three diagnostic rows and marks
any omission. Edit and Write still show inline, numbered diffs.

A successful background handoff is marked `Background` on its launch row; it
is not a live status. Commands remain visible, using a command block when they
cannot fit on the same row. The task tracker shows current activity and elapsed
time; completion notices show the final outcome. History retains tool results
and launch IDs, and expanded and judged calls keep their separate evidence.

### Extension reload

See the [reload contract](../concepts/extension-model.md#reload-contract) for
triggers, state ownership and failure behavior.

### Human interactions

`host_permissions.go` owns the FIFO interaction queue and active request across approvals, questions, and secret prompts, bridging background runtime/worker requests onto the UI thread via `app.Post` and presenting bottom-anchored overlays (`overlay.Approval`, `overlay.Question`, `overlay.Secret`). A modal never replaces another unanswered request.

Each response must match the active request. Cancellation retires only its
caller; reset and shutdown cancel pending requests and reject late delivery.
Worker permission metadata comes from its backend-prepared context, not the
parent's cwd or grants. Only once/reject is offered for worker approvals.
`ask.PreparePermission` and `Permission` handle preparation and resolution
under the [shared contract](../operations/dependency-rules.md#rules). TUI supplies
option labels, grant/audit callbacks and persistence notices.

### ACP stdio host

`san acp` enters `acp.Run` (`internal/app/acp`), a separate package that never
imports the CLI print host, TUI root, or `tui-go`. For shared host helpers and their owners, see
[Package Map](package-map.md#application-shell). Stdout is
reserved for SDK ACP frames; diagnostics use stderr. The SDK owns initialization,
request admission, session cancellation, transport limits and response barriers.
`acp.go` composes independent native sessions, settings policies, hooks, reminders
and result stores. `acp_turn.go` consumes native runtime events and translates
streaming text and tool progress. `acp_permission.go` offers only allow-once and
reject-once; unknown, cancelled and failed responses never authorize a tool.
Native deny rules and hook-approval eligibility remain authoritative.

San configures the SDK's `Limits.WriteTimeout` to 30 seconds per active frame
(excluding queue wait), ample for a local editor draining bounded 64 KiB tool
previews. This is not a per-turn deadline. A stalled update, permission request
or response shuts down the whole connection, cancels every session and joins
callbacks before closing native resources; failed delivery remains uncertain.
The CLI owns duplicates of stdin/stdout; the inherited originals must not be
used concurrently. Unix requires pipes or sockets, enables nonblocking I/O before
registering with Go's poller and verifies deadline support. `O_NONBLOCK` is shared
with the original descriptors and deliberately not restored while I/O may be
active. Windows accepts pipes: overlapped handles require Go deadline support;
synchronous inherited pipes use locked OS threads and `CancelSynchronousIo`.
Close retries cancellation across the syscall-entry race and joins the operation
before releasing its handle; there are no detached I/O pumps. Consoles and regular
files are not ACP transports. Tests cover full OS pipes, healthy framing, EOF,
interrupted I/O and short-budget host shutdown; native Windows CI runs the Windows
adapter tests (cross-compilation alone does not validate cancellation). External
editors and live vendors have not been validated.

Each ACP session owns its file-observation store across prompts. Tool contexts
carry that store; native TUI/subagent callers retain their existing default.
Native HookResponse handoffs use an owner-local consuming store, not SDK display
Details or process-global call IDs. Write/Edit therefore fire FileChanged and
populate that session's compaction file cache exactly once per handoff. Shell cwd
is fixed per session: `cd` affects only the current command, never another call.
On disconnect, the host joins runtimes, runs SessionEnd, then cancels and joins
all detached hooks (including completion audit callbacks) before closing the
transcript. In-process function hooks must honor cancellation; shutdown waits
for their cleanup rather than closing a writer under them. Regression coverage:
`acp_native_test.go`, `fs/file_view_owner_test.go`, and `hook/shutdown_test.go`.

The configured provider supplies the initial model and the session's model choices.
Each absolute session cwd loads its own trusted settings and instruction files.
In `acpSession`, `nativeSession` pairs the native transcript session and result store;
`runtimeBuildParams` retains runtime construction inputs across rebuilds.
`permissions` owns session grants and mode; its `ForDirectory` method builds
native policies with directory-scoped rules sharing that same permission state.
UserPromptSubmit, pre/post-tool hooks, automatic compaction context restoration,
Stop continuations and SessionEnd use native helpers. Terminal handling records
session state and acknowledges the native receipt before admitting a successor;
disconnect joins callbacks and runtimes before closing transcript writers.

The host supports text prompts, Read/Write/Edit/Glob/Grep, Bash, Subagent, Skill,
and TaskOutput/TaskStop, subject to disabled tools and native permission rules.

- **Extensions** (`acp_extensions.go`, `acp_commands.go`): each session loads its
  own skills, plugins, agent definitions and native/client MCP servers under
  native workspace trust. Client MCP config is not saved; conflicting native
  names fail. Extension setup precedes creation of a new transcript. Stdio
  servers use the session cwd; each prompt uses the latest cached MCP schemas.
  Only prompt commands execute, including plugin commands; TUI management
  commands fail. SDK sends the initial catalog after `session/new` responds,
  before prompt output; unchanged catalogs are not resent.
- **Load** (`acp_session.go`): `session/load` restores the native conversation
  under its writer lease and replays text/tool history. Image and opaque reasoning
  blocks are retained but not rendered. Unsupported saved providers/models fail;
  saved bypass/autopilot modes never grant those permissions.
- **Configuration** (`acp_config.go`): `session/set_mode` offers normal and
  auto-accept, preserving explicit deny/ask rules. `session/set_config_option`
  selects models within the configured provider; `session/set_model` and
  cross-provider switching are unsupported. SessionPermissions alone owns the mode;
  protocol responses and transcript patches read it directly. Changes persist before
  taking effect.
  Active prompts or background work (including cleanup) return `Session busy`
  without changing live or saved state.
- **Background work**: Bash accepts `background_job` (native deadlines) and
  `background_service` (no execution deadline). Prompt cancellation leaves launched
  tasks running. TaskOutput polls session-local status/output; TaskStop cancels
  through the normal permission gate. There are no completion pushes or automatic
  wakeups. Output is bounded in memory and not restored on load; only polled output
  enters the transcript. Disconnect cancels all tasks and waits for process reaping
  and output draining before closing hooks, MCP clients and transcripts.
- **Subagents** (`acp_agents.go`): foreground workers are prompt-bound and can
  request approval. Background workers are headless and deny unresolved approvals;
  child settings cannot override parent denies. Workers cannot launch nested agents
  or background Bash, and hook-forced approvals deny. Use `Subagent(action="inspect", name=...)`,
  `Subagent(action="list")`, and `Subagent(action="kill", name=...)` to observe and terminate workers;
  `action="continue"` steering and continuation are unavailable in ACP.
- **Input** (`acp_input.go`): clients advertising
  `initialize.clientCapabilities.elicitation.form` get AskUserQuestion choices
  with optional Other text, plus ordinary line-input replies for foreground Unix
  Bash (including foreground workers), through `elicitation/create`. Background
  work remains noninteractive. Declined, cancelled or malformed replies supply no
  answer; cancellation and disconnect unblock pending input. This is not a terminal
  UI. Secret prompts decline without a form: masked input and out-of-band credential
  flows are unsupported. Never enter secrets in ordinary forms.

Non-text prompts, session listing/resume-without-replay, WebFetch/WebSearch,
and Cron are not offered. Each session owns its background
task tracker, stored under `~/.san/tasks/<session-id>/`. ACP is not a
replacement for the TUI.

Optional endpoints use the SDK version pinned in `go.mod`.

Run `go test -race ./internal/app/acp` for protocol, permission,
load/configuration, extension, input and background-lifecycle coverage. Tests use
scripted providers and local MCP/subprocess fixtures, not editor or live-vendor
acceptance.

### Known Violations

- **`appFeatures` snapshots 16 singletons via `Default()` at construction.**
  The whole codebase's singleton problem manifests here. The right shape
  is for `cmd/san` to construct each service explicitly and pass it in,
  inverting the current pull-from-`Default()` model.
- **Two `Default()` shapes coexist:** most services panic if not
  initialized; `Hook` uses `DefaultIfInit()` (nil-tolerant). Two contracts
  for one job — converge once construction moves to `cmd/`.
- **`reloadProjectFeatures` re-snapshots 6 of the 16 services.** Implies
  those services are *replaced* on plugin reload (their `Initialize`
  builds a new instance and stores it in their singleton). Construction
  injection would let reload edit the `appFeatures` struct in place
  instead.

### Queued input

At step boundaries, ordinary queued messages enter the agent inbox; slash
commands wait until the turn ends and use the normal prompt-admission and command
dispatch path. Side commands can still run mid-turn. Local
commands advance to the next queued item, while overlays pause delivery until
closed. Leading image paths remain messages, and dispatch preserves the unrelated
composer draft. Regression coverage lives in `internal/app/tui/host_orchestration_test.go`.

### Image turns

`host_images.go` resolves file references and pasted attachments on both direct
and queued sends. `ImageDisplay` replaces loaded file references at their
original positions with numbered markers and orders pasted and file images
by appearance. Queued edits remove attachments whose tokens
were deleted, and a canceled stream restores queued token IDs without replacing
an unrelated draft's pending attachments.

`describeImages` appends source paths to the **model text** for vision and
text-only models, while keeping the UI's display text separate. Pasted pictures
are written under the session's `blobs/image/<session-id>/`, so paths remain
readable after resume or compaction; text-only requests filter out native image
blocks without changing stored history. `core.BuildCompactionText` replaces
image blocks with numbered `[Image #N]` markers at their original positions,
even for older turns without a source path or user text.
If the session blob cannot be written, the message does not claim that a
clipboard filename is a readable path. `internal/image` accepts at most 32 MiB of compressed input and 20 million
pixels. Oversized payloads or images over 2000 px on either axis are resized
or re-encoded to at most 5 MiB of binary image data; unchanged smaller images
retain their original bytes. File references retain their original source path,
even if the attached payload is resized. For an oversized animated GIF, only
the first frame survives normalization.

### Return recaps

The TUI schedules preparation while the terminal is unfocused using the
[Recap settings in `/reflect`](../concepts/aside.md#recap). `internal/reflect/recap`
builds the instructions and handles the model response. Showing an automatic
recap requires both the away time and the configured number of completed user
turns (defaults: five minutes and three turns). The same turn threshold applies
before and after the first recap. The session records the turn count and the last
displayed recap, so resuming does not recap the same work. If no recap is due at
blur, no timer starts; turn end still checks for new work completed while away
and schedules the write-ahead for the rest of the cache window.
`/recap` bypasses the automatic thresholds. See `internal/app/tui/host_recap.go`.

## Internals

Files under `internal/app/tui`:

| File | Role |
|---|---|
| `host.go` | `Host` struct, `Run()` entrypoint (`tui.App`), lifecycle, and keybindings. |
| `view.go` | Declarative `tui.VStack` view assembling the virtualized `tui.List` transcript and bottom dock. |
| `host_turn.go` | Prompt submission, turn queue draining, streaming event handling, and compaction. |
| `host_agent.go` | Agent construction, permission wiring, tool side effects, and workspace watchers. |
| `host_permissions.go` | FIFO human-interaction queue (`ask.PreparePermission`, approvals, questions, secrets). |
| `host_commands.go` | Slash command dispatch, shell (`!`) execution, and overlay launchers. |
| `host_session.go` | Session save/load, `/clear`, `/resume`, `/fork`, and transcript reconstruction. |
| `host_background.go` | Background task tracking, worker completions, and git status bar polling. |
| `host_autopilot.go` | Autopilot judge integration and mission continuation handling. |
| `host_cron_group.go` | Cron job triggers and multi-session group inbox handling. |
| `host_recap.go` | Away-time return recap scheduling and display. |
| `host_quota.go` | Asynchronous Copilot / ChatGPT subscription quota display in the status bar. |
| `host_images.go` | Clipboard image paste and file image attachment resolution. |
| `host_features.go` | Feature handle snapshots and extension reload wiring. |
| `host_panel_*.go` | Overlay bindings for models, settings, autopilot, and list pickers. |
| `history.go` / `input.go` | Persistent prompt history (`~/.san/history`) and slash/file mention parsing. |

Subpackages under `internal/app`:

| Package | Role |
|---|---|
| `app/tui/chat/` | Persistent, cached `tui.Node` components (welcome, messages, native Markdown, tool calls, notices, composer, status bar, task tracker, git bar). |
| `app/tui/overlay/` | Anchored modal and picker overlays (`Approval`, `Question`, `Secret`, `ModelPicker`, `SessionPicker`, `Settings`, `ListPanel`, `Autopilot`). |
| [`mail`](mail.md) | Process-wide message queue (not an app sub-package); `Host` registers `mail.Main`. |
| `app/acp/` | The ACP stdio host: sessions, turns, permissions, extensions, workers; no TUI imports. |
| `app/ask/` | Request lifetimes and permission resolution shared by TUI and ACP, independent of presentation. |

The interactive screen uses `tui-go`'s declarative layout (`tui.VStack`) in
either fullscreen mode (default, with `ExitDumpTranscript` flushing the rendered
transcript to the primary screen on exit) or inline mode (`--tui-mode inline`).
The transcript is a virtualized `tui.List` that measures and renders only visible
items at the current terminal width; resize, theme switches, and tool-output
expand/collapse invalidate affected nodes in place without relying on immutable
scrollback commits. Matching neutral rules frame the bottom-docked composer and
status line. Multiline input grows upward; command and file completions appear
above the composer divider. `/clear` resets the transcript list and session-scoped
state cleanly.

The live welcome banner uses the first message's leading newline for spacing,
matching its settled rendering. Adding another blank row to the live banner
moves the first user message upward when the first inference commits it.

Submitting an idle turn immediately shows the response spinner while waiting
for the first inference event. This waiting state is display-only; the agent's
`InferenceStart` creates the actual assistant message. Input during the wait is
queued, and cancellation or a failed send clears the spinner.
During inference and between steps, `✦ On it · 17s` can appear on its own row
above the composer's top divider, never in the live transcript. It is a fallback: visible
queued prompts or task indicators make the generic label unnecessary. Genuine
silence after 30 seconds shows `Waiting for model` only when Tasks is not shown.
Actual retries show their attempt number even alongside Tasks. Queued prompts stay
above Tasks and the divider. They have no heading; `+N more` counts only hidden
messages, inline on short screens. Approval and question panels suppress the
foreground status. Tool-input progress tracks liveness internally without
displaying byte counts or fake phases.
`InferenceEnd` retires generation progress before pending tools run. Failed
attempts stay in inference diagnostics rather than adding red conversation notices.
Compaction uses the same breathing footer row: `✦ Summarizing conversation · 12s`.
For automatic compaction, `Response resumes automatically` appears if it fits.
When compaction succeeds, the live status gives way to an unindented
`Conversation compacted` notice in the main conversation. A stopped
failed turn explicitly marks its output as incomplete. This status is display-only
and never enters native history or the model conversation. Regression coverage
includes `tui/chat/inference_progress_test.go`, `model_inference_lifecycle_test.go`,
`view_inference_placement_test.go`, and `view_footer_history_test.go`.
`Session.Send` is nonblocking and runs before the submit handler returns, so an
Esc cannot be followed by a delayed command sending the cancelled request.

The footer keeps the model, reasoning effort, usage, and temporary status
messages, separated by ` · `:
`gpt-5 (high) · 32.0k/128.0k · ChatGPT 5h 75% left (2h 35m) / week 50% left (3d)`.
Reset countdowns use readable days/hours or hours/minutes, with at most two units.
It does not add a persistent history shortcut hint when a turn ends;
idle Ctrl+O still opens the transcript viewer.

While a tool-call batch is pending, the conversation tail docks above the
activity/input area, with spare rows above it. Long shell commands use the shared
lossless inset command block beneath their header. When the
description is empty, the header uses a shortened command preview; short
commands that fit stay on the header. This reduces the transient content xterm
can push into native history during a narrowing and shortening resize. Tool
headers reserve width for running detail, optional agent hints appear only when
they fit, and expanded tool content wraps explicitly to the terminal width.
Wrapping command bodies and string parameters preserves spaces, including
spaces inside quoted arguments. Bash's configured output preview rolls over the
last N actual output lines while running. The `$` prompt, faint `│` output guide,
and closing `└` align with the tool-name text, using only the two-column outer
inset without extra marker padding. Command and output text share the next
content column, and omission markers belong inside that guide: `│ … (28)`
means 28 whole output lines were omitted. Counts come from exact SDK progress
metadata, never a rounded counter or the byte-capped tail alone. When the total
is unknown or only part of a long row was cut, show `│ …` without guessing a
count. The omission row is outside the N-line budget. Settled successes close
with `└` on their last output row; running output stays open, and failures close
on `└ failed · reason`. There is no extra line-count footer. Trailing blanks are
real output lines, and expanded output/logs retain the full evidence.

Completed Agent blocks show the configured tail of worker prose; routing metadata
such as Task ID does not count toward preview rows. Expansion keeps the full result.
Older records use the legacy preview.
Agent headings use `name: description` without an executor prefix. Completion
notices keep that name and launch color, mute the description, and reserve space
for an inline semantic status. Repeated name prefixes and routine task IDs are
omitted; expanded notifications retain task IDs and full output.
Expanded shell calls use the same `$` command block; other expanded parameters
keep continuation lines aligned with their values.

When foreground workers overflow the live tail, `chat.RenderActiveWorkers`
reserves their identity rows and compact rows for ordinary pending tool siblings
before sharing recent details. The latest notice also keeps a row. Background
tracker indicators spend only the height left after this reservation,
so a long task list cannot hide every foreground worker. Clipped indicator blocks
keep their leading newline; they never merge onto a tool's identity row. Space
shortages show explicit tool/worker or detail omission counts. The composer and
docked modal retain priority over all activity.

Worker activity travels through per-call bounded buffers in `AgentToUI` and is
applied as one poll batch. Model/mode/usage metadata is retained separately from
recent tools; metadata is the worker's, not a fallback from the parent. Background
progress shares the existing tracker row instead of adding a second row.
Shell progress uses SDK `Report`/`ToolUpdate.Partial.Details` with `BashDetails`
for exact line counts, byte-tail truncation, and recent output. It replaces the
pending call's display snapshot without restarting its timer, adding transcript
content, or accepting late reports for completed/foreign calls. Agent activity
continues using the separate bounded bridge.

The task tracker above the input shows at most eight task rows and one overflow
summary. Its `≣ Tasks` heading keeps plan progress but leaves liveness to the
breathing task dots instead of repeating a running count. The heading icon
and task markers share a column; their labels align beside it. The whole block
uses the same one-column left gutter as queued prompts when space permits.
Background rows lead with a status icon and work description, without repeated
executor-kind labels. Dim elapsed time follows a middle dot. Long descriptions
truncate to leave room for elapsed time or an
exception status. Finished tasks leave the tracker when their completion notice
appears. Notices and completed tool results settle without waiting for running
tools, which remain below them. A hollow `○` marks work not executing, including
pending, stalled, and awaiting approval. Executing rows use a breathing `●`
with the same leading column. On light backgrounds the dimmest frame stays
visible without changing the cadence.
Inference output uses a stable message ID; each retry gets a new one.
Completion notices and output records remain available. Resumed completed
records whose workers are absent have no live notice to wait for. Announced
failed, stopped, killed, and interrupted workers become a right-aligned hint
on the `≣ Tasks` heading, such as `/tasks · 2 failed · 2 stopped`. Without
current task rows, the hint stays on the composer status row (omitted in docked
prompts). Killed workers count as stopped; interruptions have their own label.
Narrow terminals keep just `/tasks` if it fits without displacing the heading
or foreground activity. The heading hint never takes a separate row, and
successful completions need no summary. Until the notice appears, terminal rows
retain their status and final reason. All results remain in the task viewer's
History (`h`).
Plan items keep their IDs and `Tasks` progress heading, and a finished plan hides
when the main agent becomes idle. In-progress items take priority, followed by
failed or interrupted items, pending items, and completed plan items. Within
each group the newest items stay visible, while displayed rows retain their
original order. Overflow counts distinguish in-progress, failed/stopped,
pending, and completed plan items; rendering leaves task records intact.

### Optional Git information bar

- **Configuration:** `/settings` → Appearance → STATUS BAR groups Context usage
  and Git information in compact Off / On controls. Left / Right previews; Enter
  saves the focused preference. `gitBar` defaults off. See [configuration](../guides/configuration.md).
- **Flow:** `host_background.go` reads through `internal/infra/git.ReadStatus` in a
  bounded background goroutine and updates `chat.GitBar` via `app.Post`.
- **Lifecycle:** startup, enabling and cwd changes read immediately, then poll
  after three seconds. Disabling or changing cwd cancels the read; generation
  tags reject stale results and ticks.
- **Layout/pitfalls:** both toggles fit on initial open at 80×24; short panels
  scroll around focused rows and pin save errors. Never run Git synchronously on
  the UI thread, expose remote credentials, or treat an unavailable snapshot as
  clean.

## Lifecycle

- For print mode, `cmd/san` calls `cli.Print`. For interactive runs it calls
  `tui.Run` to construct `Host` (`newAppFeatures()` snapshots feature handles),
  build the `tui.App` layout tree, and enter the `tui-go` event loop.
- Per turn: user submits → `Host.submitText()` → `core.Agent.Append` →
  background runtime emits events → `app.Post(...)` updates `chat` nodes →
  `tui-go` diffs and flushes changed lines.
- Before a deliberate foreground-agent stop, `Host` snapshots the live
  `core.Agent` message chain. A replacement agent is seeded from that snapshot
  rather than the UI rendering model; `/clear` and loading another persisted
  session explicitly discard it.
- On `/plugin install`, `/models`, etc.: `ReloadPluginBackedState()`
  re-initializes the affected services and refreshes `Host` feature handles.

## Copilot quota status

`host_quota.go` shows account quota in the shared subscription status slot:
`gpt-4.1 · 12.0k/128.0k · Copilot Chat 75% left (28d 19h)`. Available finite
premium quota takes precedence over Chat. Date-only resets display `(Dec 1)`.

Fetching is asynchronous, Copilot-only, and cached for two minutes; no settings
are required. The label hides on narrow terminals. Tests in
`host_quota_test.go` cover formatting, refresh, and status integration.
See [Copilot account quota](llm.md#copilot-account-quota) for API semantics.

## Tests

The TUI packages use `tui-go/term.Headless` and unit tests alongside cross-package
coverage in `tests/integration/`:

```
internal/app/tui/host_test.go                  — headless E2E lifecycle, commands, overlays, modes.
internal/app/tui/host_orchestration_test.go    — mode clamps, session isolation, compaction, hooks, keys.
internal/app/tui/host_agent_test.go            — streaming turns, tools, stop/restart message-chain integrity.
internal/app/tui/host_resume_test.go           — session resume and usage restoration.
internal/app/tui/host_quota_test.go            — Copilot quota formatting, refresh, and status bar.
internal/app/tui/host_recap_test.go            — away-time recap scheduling and display.
internal/app/tui/dock_layout_test.go           — bottom dock height budgets and layout.
internal/app/tui/chat/message_test.go          — message and Markdown rendering.
internal/app/tui/chat/tool_test.go             — native ToolCall, diff, shell, memory, and agent blocks.
internal/app/tui/chat/tracker_test.go          — task tracker and plan progress display.
internal/app/tui/chat/statusbar_test.go        — footer metrics, priority clipping, and Git bar.
internal/app/tui/overlay/autopilot_test.go     — autopilot overlay controls.
internal/app/tui/overlay/list_panel_test.go    — list picker navigation and filtering.
internal/app/tui/overlay/session_picker_test.go — session picker rendering and selection.
```

## See Also

- Code: `internal/app/`
- End-to-end data flow (keystroke → agent → render): [`concepts/data-flow.md`](../concepts/data-flow.md)
- Rendering pipeline (View(), Markdown, tool blocks): [`concepts/rendering.md`](../concepts/rendering.md)
- Underlying primitive: [`packages/core.md`](core.md) (`Agent` interface)
- Foreground session wrapper: [`packages/runtime.md`](runtime.md)
- Layer: `app` — top of the stack, may import any feature package.
