---
package: github.com/genai-io/san/internal/runtime
layer: feature
---

# runtime

Owns the **foreground agent execution lifecycle** — construction, start, stop, and
TUI-facing send/permission/outbox plumbing for the single foreground agent.

## Purpose

`internal/app/tui` runs exactly one foreground agent at a time. This
package is the seam between that TUI shell and the underlying agent loop in
[`packages/core.md`](core.md). The shell starts a run, hands user input
to it, observes its outbox, and routes permission requests back to the user.

Subagents (parallel background agents) are owned separately by
[`packages/subagent.md`](subagent.md); cron and async triggers feed into the
same `Send` path used by user input.

## Contract

Foreground agent lifecycle. `Runtime` owns exactly one run generation plus its
permission gate. The package exposes the concrete `*Runtime`; no producer-side
service interface is required.

```go
package runtime

type Runtime struct { /* internal fields */ }

func (s *Runtime) Start(params BuildParams, messages []core.Message) error
func (s *Runtime) Resume(params BuildParams) (session.Unfinished, error)
func (s *Runtime) Stop(ctx context.Context) error
func (s *Runtime) Cancel() *core.TurnFinalization
func (s *Runtime) Reset(ctx context.Context) error
func (s *Runtime) Messages() []core.Message
func (s *Runtime) SetMessages(messages []core.Message)
func (s *Runtime) Active() bool
func (s *Runtime) Send(msg core.Message) error
func (s *Runtime) Compact(result core.Compaction) (bool, error)
func (s *Runtime) Outbox() <-chan core.Event
func (s *Runtime) PermissionGate() *PermissionGate

// Package-level access
func Initialize(opts Options)
func Default() *Runtime
```


## Internals

- `runtime.go` tracks one `run` (`core.Agent`, cancel, done) plus its
  `PermissionGate`. A generation is not cleared until `Run` returns, so a
  stop and restart cannot overlap.
  The native message chain survives both deliberate stops and unexpected exits;
  resume can seed it before the first run. `Reset` clears it after shutdown.
- `headless.go` owns single-exchange execution for headless callers. It uses
  the same builder but calls `ThinkAct` directly; it does not start or stop a
  foreground `Runtime`. `input.go` owns inputs not yet delivered to that runtime.
- `build.go` translates `BuildParams` (model, identity, skills, tools,
  permission mode, cwd, ...) into a `core.Config` for `core.NewAgent`. Root gates
  stamp the tool-call ID before hooks, judge and human approval run, matching
  subagent gates (tool execution wrappers alone run too late to identify approval).
  `FileViews` binds the conversation's observed file versions to tool and
  permission contexts for read-before-write checks; it is distinct from the
  compaction `FileCache`. Hosts retain it across runtime restarts.
  `ToolResponse(callID, response)` hands native tool-specific hook
  payloads to the host synchronously before ToolEnd. Hosts provide concurrency-safe
  storage and consume each response during PostTool; ACP owns a map per session
  because call IDs can collide across sessions. Nil keeps the TUI defaults for
  both dependencies. These are runtime wiring, not `MainSession` persistence.
  `Skills`/`Plugins` bind host-owned registries to tool/gate contexts and subprocess
  environments; nil uses TUI defaults. Hosts manage their hooks and MCP lifetimes.
  `BashDirHelp` is only a schema sentence override, with empty preserving TUI help.
  ACP supplies command-local directory wording; actual directory behavior remains
  with `CWD`/`CWDFunc` and the host's handling (or ignoring) of directory handoffs.
- `main_session.go` pairs only the opened `Session` and full-result `Store`.
  `MainSession.Validate` rejects missing/closed owners and mismatched stores without
  mutating services. Native session APIs provide recording; `ToolOutputPolicy` captures
  the validated store and session ID. `internal/app.buildAgentParams` explicitly
  binds recording, permission policy, hook/skill audits and live review/recall to
  `BuildParams`, the sole runtime configuration. Stop extension work before rebinding
  its session callbacks; the builder does not own extension lifetimes.
- `tool_output.go` owns the main-agent output policy: text above 100,000 bytes is
  persisted under the captured session owner, with a UTF-8-safe 10,000-byte preview
  (tail for shell tools, head otherwise) and the absolute on-disk path so the model
  can inspect full output with `Read`. Failed persistence explicitly says the full
  content was not saved. Result metadata is preserved; recall is attached after paging.
  These native components are not an ACP endpoint or a complete headless host:
  callers still drain events, handle human permissions, manage recall/background work,
  record application state and stop/close their resources. Successful runtime stop
  does not prove persistence; inspect the recorder and honor turn finalization.
- `permission.go` owns the gate: a thread-safe channel pair that turns
  asynchronous permission asks into synchronous TUI approval modals.
- `permission_policy.go` supplies `PermissionPolicy.Decide`, `Judge` and
  `CanApproveByHook`. It enforces safety guards, a 30-second judge budget, human
  escalation and exact session grants. Optional `JudgeSnapshot.Recording` defers
  grants and observations until the final gate commits the verdict with judge
  accounting; persistence errors abort instead of prompting. The original session
  owner stays fixed; default wiring remains legacy.
- Runtime owns live native messages; the opened Session owns persistence and its
  writer lease. Stopping Runtime retains history. The Session remains open until
  it is explicitly closed; see [session](session.md).

## Lifecycle

- Construction: `Initialize(Options{})` runs at app startup, registering the
  singleton.
- Per-run: `Start(params, messages)` builds a `core.Agent` and launches
  its `Run` goroutine. The agent's outbox is the only return channel.
- Typed resume (opt-in): `Resume(params)` validates the opened owner and execution
  directory, rebuilds current catalogues with cause `resume`, and seeds exact active
  messages. It returns unfinished work without replaying tools or restoring grants.
  The host still resolves settings/trust and presents those unfinished records.
  `BuildParams.Recording` installs native admissions, final permission recording and
  the same recorder for observations and shutdown input retention.
- Termination: `Stop(ctx)` cancels and waits for the exact run generation.
  The caller owns the deadline; the TUI allows two seconds. A deadline error
  retains the run and history, and prevents replacement or successful teardown.
  `Reset(ctx)` clears history only after successful shutdown, using the same context.
  `Active()` changes only after the run goroutine exits. A run's error reaches
  the app as `core.AgentStopped`.
- Turn cancellation: `Cancel()` immediately cancels and captures one exchange,
  keeping the runtime active for later input.
  Its receipt offers `ExecutionDone()` for execution-only completion and `Wait(ctx)`
  for execution plus consumer cleanup and essential message/inference/state writes.
  Neither prevents successor execution. Nil means no unfinished exchange was captured:
  `ExecutionDone()` is already closed, while `Wait(ctx)` returns an error.
  The between-turn interrupt latch is unchanged.
  `ErrTurnCompleted` denotes a natural completion race, not a save failure. TUI input
  waits asynchronously for cleanup; manual stop holds queued/background work.
  Queue-selection Enter explicitly resumes the queue head after cleanup, even with
  held harness input; direct pending user input takes precedence. Edits, deletion,
  or session replacement invalidate that deferred intent.
  No guarantee covers audit details, normal-turn hooks, rendering, or fsync.
- Normal completion: `EndTurn` records state before queued input or AutoPilot.
  `StopCheck` runs the hook; `StopDecision.Finish` records before finishing or
  continuing. Failed recording stops that boundary; unchanged state is not rewritten.
  TUI owns cleanup and stale-result checks. Cancellation/failure paths and receipt
  guarantees are unchanged; recording errors do not create a global input hold.
- Compaction: `CompactRequest.Run` owns manual PreCompact context and summarization
  on the caller's context and selected client. `RecordManualCompaction` records an
  inactive conversation's native summary/boundary before the caller replaces its
  chain; live replacement still belongs to the SDK loop. `PostCompact` schedules
  the hook, refreshes memory, resets reminders and restores recent files only for
  manual compaction. TUI retains provider adaptation, admission, projection and
  queue release. Accepted manual compaction invalidates pending Stop decisions,
  even if summarization later fails; overlapping manual requests are rejected.
  The app's `pendingCompaction` owns a cancellable request context and captures
  the opened recording owner, session ID and runtime outbox. Results carry that
  exact context identity and are checked before any UI, history or queue effect.
  `CompactRequest.Recording` and `BuildParams.Recording` optionally bind typed
  completion scopes. Core finishes the exact native summary before replacing context;
  persistence failures stop dispatch instead of taking the ordinary provider-error
  fail-open path. Manual results also fence the typed writer and captured native input.
  Runtime stop/reset/start, session replacement and user cancellation retire the
  request; Escape/empty Ctrl+C keep their existing overlay/draft precedence and
  hold queued input until explicit continuation. Automatic compaction remains
  runtime-owned. Cancellation reaches PreCompact and the summary HTTP request;
  it does not guarantee remote vendor cancellation or billing rollback.
- Headless execution: `RunHeadless` builds the same prompt, tools, and permission
  gate, then calls `ThinkAct` directly with outbox delivery disabled. Text and
  recording still use synchronous observers, so long streams cannot fill an
  unconsumed outbox.
- Sending: `Send` accepts ordinary native messages. `SendInput` can carry a
  completion or a child source with its original receiving session. It commits the
  prepared message before native queue insertion. Rejected recorded results retire
  without replay; ordinary user input stays queued for retry.

## Admission boundaries

`core.Config` exposes optional `InferenceAdmission`, `ToolAdmission`, and
`OutputAdmission` callbacks using native `sdkagent` payloads. They are separate
from permission `Gate` and telemetry `OnEvent`: inference admission sees the
prepared request before dispatch; tool admission sees allowed, rewritten calls
before execution; output admission sees post-filter output with its stable message
ID before history insertion and `MessageAdded`. Callback errors terminate the
exchange without retry or recovery. Already-started tools are not rolled back,
and stream fragments/start/end notifications may precede admission; telemetry is
not proof of dispatch or committed output.

Nil callbacks preserve the SDK's default path and costs. These are core-only
extension points, not foreground runtime or persistence wiring. They do not cover
input acceptance, history replacement/replay, or compaction boundaries.

## Tests

```
internal/app/tui/main_session_test.go — TUI composition, native permission/hook/skill audits,
                                   allow/deny paging and host callback preservation.
internal/runtime/main_session_test.go — production main-session/runtime tool turns, allow/deny, hook audits,
                              transcript-before-terminal ordering, live recall and cancelled review.
internal/runtime/tool_output_test.go — threshold, UTF-8 preview, metadata and persistence failure.
internal/runtime/permission_policy_test.go — rule/judge/hook composition, exact grants,
                                          audit ordering and cancelled verdicts.
internal/runtime/permission_memory_test.go — memory containment and deny precedence.
internal/runtime/compaction_test.go — hook/summary context, failures, replay and reminder reset.
internal/app/tui/compact_stop_test.go — delayed Stop decisions across manual compaction.
internal/app/tui/compact_lifetime_test.go — HTTP/hook cancellation, stale request fencing,
                                        writer replacement and input precedence.
internal/runtime/completion_test.go — recording/successor order and Stop-hook policy.
internal/app/tui/completion_test.go — native state-record counts, successor ordering,
                                  changed post-hook state and recording failures.
internal/app/tui/stop_hook_fence_test.go — delayed outcomes and exact lifetime fencing.
internal/runtime/runtime_test.go — lifecycle serialization, message identity,
                                 and unexpected runner exits.
internal/runtime/runtime_interrupt_test.go — inactive cancellation receipt.
internal/runtime/runtime_interrupt_http_test.go — actual HTTP abort and execution unwind.
internal/core/admission_test.go — post-hook admission before dispatch/publication,
                                  fatal failures, stable message IDs and nil defaults.
internal/core/turn_finalization_test.go — receipt identity, completion and errors.
internal/app/tui/turn_finalization_test.go — consumer acknowledgment and state-write errors.
internal/core/run_interrupt_test.go — repeated cancellation and successor safety.
internal/app/tui/session_resume_test.go — native error retry, inactive compaction,
                                      and image-preserving model switches.
internal/runtime/headless_stream_test.go — headless streams exceeding the default
                                       outbox capacity, with and without text
                                       callbacks, preserving event observers.
```

A unit test for `BuildParams → core.Config` translation is missing and
worth adding (logged in `notes/tech-debt.md`).

## See Also

- Code: `internal/runtime/`
- Underlying primitive: [`packages/core.md`](core.md) (the `Agent`
  interface and the inbox/outbox event model)
- Background agents: [`packages/subagent.md`](subagent.md)
- Permission model: [`concepts/permission-model.md`](../concepts/permission-model.md)
- Layer: `feature` (see [`operations/dependency-rules.md`](../operations/dependency-rules.md))
