---
package: github.com/genai-io/san/internal/task
layer: feature
---

# task

Process-local registry of background shell commands (`BashTask`) and subagent
runs (`AgentTask`) with bounded output capture, attempt history, and
session-scoped ownership.

## Purpose

Backs background `Bash`/`PowerShell` jobs and services, background/foreground
`Agent` lifecycle tracking, the TUI `/tasks` panel, and completion delivery
(`<agent-result>` for subagents, `<shell-result>` for shells).

## Contract

```go
package task

type RunSet struct { /* internal fields */ }

func NewRunSet() *RunSet
func (m *RunSet) CreateBashTask(...) *BashTask
func (m *RunSet) CreateAgentTask(...) *AgentTask
func (m *RunSet) TryCreateAgentTask(...) (*AgentTask, error)
func (m *RunSet) TryCreateForegroundAgentTask(...) (*AgentTask, error)
func (m *RunSet) RegisterTask(t BackgroundTask)
func (m *RunSet) Get(id string) (BackgroundTask, bool)
func (m *RunSet) List() []BackgroundTask
func (m *RunSet) ListRunning() []BackgroundTask
func (m *RunSet) Kill(id string) error
func (m *RunSet) KillAttempt(id string, attempt int) error
func (m *RunSet) Remove(id string)
func (m *RunSet) SetOutputDir(dir string) error

func Initialize(opts Options) error
func Default() *RunSet
```

## Internals

- `run_set.go` — mutex-protected task map with monotonic `CreatedSeq`, session
  ownership (`ParentSessionID`, `OwnerAgentID`), and isolated `outputDir`.
- `bash_task.go` — wraps `*exec.Cmd`, streams stdout/stderr to `<output-dir>/<id>.log`,
  records deadline/signal `FailureInfo`, and kills process groups on stop.
- `agent_task.go` / `agent_attempt.go` — tracks one logical subagent across
  serialized attempts, bounded output/activity snapshots, `LiveView`, and
  immutable prior-attempt history.
- `context.go` — attaches per-session `RunSet` and `SessionID` via context
  (`task.WithRunSet`, `task.FromContext`); hosts such as ACP use isolated sets.

## Lifecycle

- Tasks remain addressable until process exit with bounded in-memory buffers
  and disk-backed logs.
- Every task records `ParentSessionID` so switching sessions never leaks old
  completion notices into another conversation.
- `RunSet.Run` tracks active goroutines so teardown (`Cancel` → `Join`) waits
  for process reaping and output drain before closing resources.

## Continuation and failure handling

The `Agent` tool manages subagents solely by session `name`:

| Call | Behavior |
|---|---|
| `Agent(action="start", name=..., prompt=...)` | Launch a new agent (`action` defaults to `"start"`). Fails if a same-name agent is currently `running` in this session; reusing a finished/killed name starts a fresh isolated instance. |
| `Agent(action="continue", name=..., prompt=...)` | Steer a running agent, or resume an idle/recoverable failed agent in its original session (background). |
| `Agent(action="inspect", name=...)` | Read-only status, steps, output, and transcript path (latest `CreatedSeq`). |
| `Agent(action="list")` | Read-only list of session agents (deduplicated to latest `CreatedSeq` per name). |
| `Agent(action="kill", name=...)` | Permanently terminate an agent (cannot be resumed). |

- Continuation keeps the child session, history, model, tools, and permissions;
  only the attempt increments. After two consecutive failed attempts, recovery
  is blocked until a successful run resets the counter.
- `BeginAttemptWithSetup` serializes admission under the task lock so `Kill`
  cannot race between input acceptance and attempt start.
- Stale completions from superseded attempts are fenced by `(TaskID, Attempt)`
  before display or model wakeup.

## Shell jobs and services

- `Bash` defaults to `execution_mode: "foreground"`. Use `"background_job"` for
  independent finite work (default 120s, max 600s `timeout_ms`) and
  `"background_service"` for long-lived servers (no `timeout_ms`; spontaneous
  exit including exit 0 is a failure; stopped cleanly on app teardown).
- Background shell completions emit `<shell-result task-id="..." status="...">`;
  child-owned shell results route back to their launching subagent rather than
  main.

## Tests

```
internal/task/run_set_test.go        — register/get/list/kill and concurrent name uniqueness.
internal/task/bash_service_test.go   — job/service lifetimes, deadline/signal failure evidence.
internal/task/agent_attempt_test.go  — attempt serialization, recovery budget, stale fencing.
internal/task/session_test.go        — parent/child session ownership isolation.
```

## See Also

- Code: `internal/task/`
- Related: [`packages/subagent.md`](subagent.md), [`packages/tool.md`](tool.md), [`packages/mail.md`](mail.md)
- Layer: `feature`
