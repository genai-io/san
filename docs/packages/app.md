---
package: github.com/genai-io/san/internal/app/tui
layer: app
---

# Application hosts

`internal/app` is a directory, not a Go package. `cmd/san` dispatches interactive runs to `internal/app/tui` and print runs to `internal/app/cli`. The Bubble Tea shell composes the agent loop, conversation view,
user input, mail-routed main-loop notices, system triggers (cron / async
hook / file watcher), and runtime services into a single `tea.Model`.

## Purpose

The TUI owns composition and event routing; feature services own the domain behavior.

## Contract

The contract between the TUI and its sub-models is the
**sub-model `Runtime` interfaces** that each subpackage exposes upward
to the root model. The root implements them through adapter methods.

```go
package tui

// model is the Bubble Tea root model. One per process.
type model struct {
    userInput       input.Model        // Source 1: user keyboard
    mainNotices     chan mainNotice    // Source 2: notices bound for the main loop
    // Source 3: the root handles cron, async hooks and file watcher events directly.
    conv            chat.Model         // agent outbox → conversation view
    env             env                // app-local TUI state
    features        appFeatures           // feature-layer handles
}

// appFeatures holds the concrete feature handles in internal/app/tui/app_features.go.
```

The chat and input sub-models each define their
own narrow `Runtime` interface. Root implements those via adapter methods
on `*model`, never reaching down into root from a sub-model. Source 2
(agent → main) is not an app sub-package: it is the process-wide
[`mail`](mail.md), which the root opens as `mail.Main`.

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

`chat.AgentToUI` carries context-bound requests over one session-owned channel.
`interactions.go` owns a FIFO and one active request across approvals, questions
and secret prompts. A modal never replaces another unanswered request; existing
panels and native-history handoffs finish before the next prompt is shown.
The transport poll continues while the main agent is idle or a modal is open.

Each response must match the active request. Cancellation retires only its
caller; reset and shutdown close the transport logically and reject late delivery.
Worker permission metadata comes from its backend-prepared context, not the
parent's cwd or grants. Only once/reject is offered for worker approvals.
`ask.PreparePermission` and `Permission` handle preparation and resolution
under the [shared contract](../operations/dependency-rules.md#rules). TUI supplies
option labels, grant/audit callbacks and persistence notices.
`interactions_renderer_test.go` drives real modal keys and verifies that worker
tool execution and the next inference receive the decision/answer.

### ACP stdio host

`san acp` enters `acp.Run` (`internal/app/acp`), a separate package that never
imports the CLI print host, TUI root or Bubble Tea. For shared host helpers and their owners, see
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

The host supports text prompts, Read/Write/Edit/Glob/Grep, Bash, Agent, Skill,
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
  or background Bash, and hook-forced approvals deny. Use TaskOutput/TaskStop;
  AgentStop, messaging and continuation are unavailable.
- **Input** (`acp_input.go`): clients advertising
  `initialize.clientCapabilities.elicitation.form` get AskUserQuestion choices
  with optional Other text, plus ordinary line-input replies for foreground Unix
  Bash (including foreground workers), through `elicitation/create`. Background
  work remains noninteractive. Declined, cancelled or malformed replies supply no
  answer; cancellation and disconnect unblock pending input. This is not a terminal
  UI. Secret prompts decline without a form: masked input and out-of-band credential
  flows are unsupported. Never enter secrets in ordinary forms.

Non-text prompts, session listing/resume-without-replay, WebFetch/WebSearch,
Workflow and Cron are not offered. Each session owns its background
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
dispatch path. Side commands and workflow stops can still run mid-turn. Local
commands advance to the next queued item, while overlays pause delivery until
closed. Leading image paths remain messages, and dispatch preserves the unrelated
composer draft. Regression coverage lives in `internal/app/tui/queue_slash_test.go`.

### Image turns

`update_submit.go` resolves file references and pasted attachments on both direct
and queued sends. `input.ImageDisplay` replaces loaded file references at their
original positions with numbered markers and orders pasted and file images
by appearance. The agent-bound message uses `ChatMessage.ToMessage` to keep
that text/image order in the native transcript. Queued edits remove attachments whose tokens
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
`/recap` bypasses the automatic thresholds. See `internal/app/tui/host_recap.go`
and `internal/app/tuilegacy/recap.go`.

## Internals

Files under `internal/app/tui`:

| File | Role |
|---|---|
| `model.go` | Root `model` struct + `Init()`. Behaviour split across siblings. |
| `model_lifecycle.go` | Construction + run-option application + task lifecycle wiring + SessionEnd shutdown. |
| `model_session.go` | Session save/load + per-session task storage + fork. |
| `model_scrollback.go` | Retain recent settled rows above the composer; print older rows into native scrollback via `tea.Println`. |
| `model_agent_events.go` | `chat.UI` callbacks (turn start, tokens, tool results, turn end, stop). |
| `model_compact.go` | Conversation compaction (auto + `/compact`). |
| `model_tool_effects.go` | Side effects from tool calls (cwd, files, agent launches, overflow). |
| `model_workspace.go` | cwd / file change reactions + FileWatcher setup. |
| `model_git_bar.go` | Optional asynchronous Git snapshot polling, cancellation and footer adapter. |
| `model_turn_queue.go` | Notice delivery, turn-end queue drain + prompt injection + stop-hook gate. |
| `model_deps.go` | Deps builders for sub-features (`overlayDeps`, `triggerDeps`, etc.). |
| `model_actions.go` | Identity switch + slash-command dispatch from selector hotkeys. |
| `update.go` | `Update()` dispatch + `routeFeatureUpdate` + `overlaySelectors`. |
| `update_keys.go` | Keyboard handling + active-modal delegation + Ctrl+O double-tap. |
| `model_history.go` | Asynchronous session-history loading and existing message/tool renderers for the transcript viewer. |
| `update_resize.go` | Window resize + scrollback reflow. |
| `update_submit.go` | Submit + provider turn + skill invocation. |
| `update_command.go` | Slash command deps + execution. |
| `update_modal.go` | Operation-mode cycle + question-modal protocol. |
| `update_approval.go` | Permission approval flow + bridge response. |
| `update_input_effects.go` | Stream cancel, tool-call cancel, image paste, quit. |
| `view.go` | `View()` — composes sub-model `View()` strings into terminal layout. |
| `agent.go` | Agent session lifecycle helpers (`sendToAgent`, `ListenForAgentEvents`, `ReconfigureAgentTool`). |
| `app_features.go` | Feature handles and their initial wiring. |
| `env.go` | `env` — app-local TUI state (provider snapshot, permissions, plan, cache). Pure state holder. |
| `hooks.go` | Hook integration glue (LLM completer wiring). |
| `init.go` | Global infrastructure init, plugin/mcp adapter wiring. |
| `run.go` | `Run()` — `tea.Program` entrypoint. |

Sub-model packages:

| Package | Source | Role |
|---|---|---|
| `app/tui/input/` | Source 1 (user keyboard) | Textarea, selectors, approval modals, slash command dispatch. Big surface (37 files, `on_*.go` per component). |
| `app/tui/chat/` | agent outbox | Conversation render state, streaming, message rendering, tool-call rendering, progress trackers. |
| [`mail`](mail.md) | Source 2 (agent → main) | Process-wide message queue (not an app sub-package); root registers `mail.Main`. |
| `app/tui/` | Source 3 (system) | Handles file watcher events, cron dispatch and async hook polling directly. |
| `app/tui/widgets/` | shared | Reusable TUI widgets (panel, listnav, theme, suggest, history). |
| `app/acp/` | ACP stdio | The ACP host: sessions, turns, permissions, extensions, workers; no TUI imports. |
| `app/ask/` | TUI and ACP | Request lifetimes and permission resolution, independent of presentation. |

The normal view fills the terminal height and anchors the composer and status
line to the bottom. Matching neutral rules frame the input area. Short
conversations grow downward from the top, with spare space between the
conversation and the docked activity/input area. Multiline
input grows upward; command and file candidates
appear above its separator. Recent settled output remains in a bounded row
buffer, with older output entering the serialized native print queue. Every
`Update` checks the space left by live output and bottom controls, so settled
rows reach history before being cropped. The buffer keeps unwrapped source
lines; resize rewraps them and prints any overflow. Full-height history inserts
reserve one row above the live tail instead of hiding the conversation. The
frozen frame is captured after selecting that one-row print chunk, preserving
the existing print safety protocol. `terminalOutput` writes the temporary frame
and history insert together, keeping synchronized output open across both when
supported. Its `Read`, `Write`, `Close`, and `Fd` methods preserve Bubble Tea's
terminal-file contract; forwarding only `Fd` prevents terminal-size detection
and leaves normal interactive startup with a zero-size frame. The queue caches
parsed rows and rewraps the remainder only on width
changes. Activity indicators fit within the rows left
by the composer or docked modal; the view and overflow check share that cap.
`/clear` discards retained rows and cancels queued prints. An already-issued
print finishes before the terminal wipe, and stale print messages cannot revive
cleared output. This layout needs no configuration.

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
idle Ctrl+O and `/history` still open the transcript viewer.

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
tracker/workflow indicators spend only the height left after this reservation,
so a long workflow cannot hide every foreground worker. Clipped indicator blocks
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
  saves the focused preference. `gitBar` defaults off; `input.GitBarSavedMsg`
  reloads the effective setting. See [configuration](../guides/configuration.md).
- **Flow:** `model_git_bar.go` reads through `proc.ReadGitStatus` in a bounded
  `tea.Cmd`; `chat.RenderGitBar` draws a plain-text snapshot beneath the normal
  status line. `renderFooter` accounts for its height and composer cursor.
- **Lifecycle:** startup, enabling and cwd changes read immediately, then poll
  after three seconds. Disabling or changing cwd cancels the read; generation
  tags reject stale results and ticks. Service reloads rebind Settings panels
  without closing the popup or changing its tab.
- **Layout/pitfalls:** both toggles fit on initial open at 80×24; short panels
  window around recorded cursor/section rows and pin save errors. Never run Git
  from `View` or synchronously in `Update`, expose remote credentials, or treat
  an unavailable snapshot as clean.

## Lifecycle

- For print mode, `cmd/san` calls `cli.Print`. For interactive runs it calls
  `tui.Run` to build the `tea.Program`:
  `newAppFeatures()` snapshots all `Default()` references, the root model is
  constructed, and `tea.Program.Run()` enters the MVU loop.
- Per turn: user submits → input subpackage → `sendToAgent()` →
  `core.Agent.Append` → agent processes → outbox events → `conv` updates → re-render.
- Before a deliberate foreground-agent stop, the root snapshots the live
  `core.Agent` message chain. A replacement agent is seeded from that snapshot
  rather than the UI rendering model; `/clear` and loading another persisted
  session explicitly discard it.
- On `/plugin install`, `/models`, etc.: `ReloadPluginBackedState()`
  re-initializes the affected services and calls `reloadProjectFeatures`.

## Copilot quota status

`copilot_quota.go` shows account quota in the shared subscription status slot:
`gpt-4.1 · 12.0k/128.0k · Copilot Chat 75% left (28d 19h)`. Available finite
premium quota takes precedence over Chat. Date-only resets display `(Dec 1)`.

Fetching is asynchronous, Copilot-only, and cached for two minutes; no settings
are required. The label hides on narrow terminals. Tests in
`copilot_quota_test.go` cover formatting, refresh, and status integration.
See [Copilot account quota](llm.md#copilot-account-quota) for API semantics.

## Tests

The root package has focused lifecycle/state tests and broader coverage through
`tests/integration/`. Sub-model packages keep their own tests:

```
internal/app/tui/chat/message_test.go              — message rendering.
internal/app/tui/chat/markdown_test.go             — markdown renderer.
internal/app/tui/chat/tracker_view_test.go         — task tracker view.
internal/app/tui/chat/git_bar_test.go              — Git row content, CJK widths and truncation.
internal/app/tui/model_git_bar_test.go             — polling, stale events, settings and footer height.
internal/app/tui/input/config_git_bar_test.go      — Appearance toggle, persistence and short panels.
internal/app/tui/view_test.go                     — fixed composer, multiline input and candidates.
internal/app/tui/view_observability_test.go        — worker identities, modal height, notices and progress.
internal/app/tui/view_worker_budget_test.go        — mixed tools and competing workflow height budgets.
internal/app/tui/model_scrollback_test.go          — recent output retention and resize.
internal/app/tui/model_scrollback_renderer_test.go — native history integrity through the real renderer.
internal/app/tui/agent_restart_test.go             — message-chain integrity across stop/restart.
internal/app/tui/input/on_approval_test.go         — approval flow.
internal/app/tui/input/on_mcp_test.go              — MCP slash command.
internal/app/tui/input/on_plugin_test.go           — plugin slash command.
internal/app/tui/input/on_provider_test.go         — provider selector.
internal/app/tui/input/on_queue_test.go            — input queueing.
internal/app/tui/input/on_textarea_test.go         — textarea behavior.
```

## See Also

- Code: `internal/app/`
- End-to-end data flow (keystroke → agent → render): [`concepts/data-flow.md`](../concepts/data-flow.md)
- Rendering pipeline (View(), Markdown, tool blocks): [`concepts/rendering.md`](../concepts/rendering.md)
- Underlying primitive: [`packages/core.md`](core.md) (`Agent` interface)
- Foreground session wrapper: [`packages/runtime.md`](runtime.md)
- Layer: `app` — top of the stack, may import any feature package.
