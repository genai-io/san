---
package: github.com/genai-io/san/internal/subagent
layer: feature
---

# subagent

Registry of markdown-defined agent personas and the `Executor` that runs
isolated foreground or background `core.Agent` workers for the main session.

## Purpose

While [`runtime`](runtime.md) owns the main conversation, `subagent` owns
delegated worker sessions launched via `Subagent`. Each worker runs an isolated
`core.Agent` loop with its own cwd changes, tool subset, permission mode, and
persisted child session (`ParentLink{Session, CallID}`). Foreground runs return
findings directly as the tool result; background runs execute under a
`task.AgentTask` and report `<subagent-result>` to `main` on completion.

## Contract

```go
package subagent

type Registry struct { /* internal fields */ }

func (r *Registry) ListConfigs() []*AgentConfig
func (r *Registry) Get(name string) (*AgentConfig, bool)
func (r *Registry) IsEnabled(name string) bool
func (r *Registry) SetEnabled(name string, enabled bool, scope setting.Scope) error
func (r *Registry) DisabledAt(scope setting.Scope) map[string]bool
func (r *Registry) AgentCatalog() string
func (r *Registry) Register(config *AgentConfig)
func (r *Registry) InitStores(cwd string) error

func NewExecutor(provider llm.Provider, cwd, parentModelID string, hooks hook.Handler) *Executor
func Initialize(opts Options) error
func Default() *Registry
```

## Internals

- `registry.go` / `loader.go` — loads markdown definitions from `.san/agents/`,
  `.claude/agents/`, and plugins (higher-priority scopes win by name; bodies
  load lazily). `AgentCatalog` exposes only enabled names, descriptions, and
  optional `when-to-use` hints to the main `Subagent` schema.
- `executor.go` / `executor_run.go` / `executor_prompt.go` / `executor_session.go` —
  resolves config/model/tools, runs the worker loop, persists native child
  history, and tracks attempt-scoped continuations.
- `tools.go` / `match.go` — filters the parent's authorized tool ceiling
  (including deferred built-ins and MCP tools) with `allow_tools` / `deny_tools`
  supporting exact names, `Tool(pattern)` rules (definitions), and
  `mcp__<server>__*` server wildcards. Generic workers without `allow_tools`
  omit parent-deferred MCP tools to keep context lean.
- `executor_interaction.go` — forwards TUI permission/question prompts to the
  main UI FIFO with worker attribution; background/headless workers fail closed
  when interactive approval is unavailable.
- `activity_tools.go` — streams compact tool activity to foreground progress
  and background task live views without refusing calls.

## Lifecycle

- **Ownership & isolation**: `SetSessions(store, parent)` binds native child
  recording; `ConfigureOwner` binds the session `task.RunSet`, registry, and
  permission resolver. ACP and headless hosts call `SetMessaging(false)` to
  disable TUI broker routes.
- **Flat delegation**: Both `Subagent` and `Peer` are parent-only in
  `tool.Set` — workers cannot spawn child agents or message horizontal
  Group/Desk peers.
- **Steering & continuation**: While running in TUI, a worker registers its
  task ID with [`mail`](mail.md) (capped at 64 queued messages) so main can
  steer it via `Subagent(action="continue", name=..., prompt=...)`. After normal
  completion or recoverable failure, `continue` reopens the child session via
  `AgentTask.BeginAttemptWithSetup` with the original frozen policy. See
  [task lifecycle and continuation](task.md#continuation-and-failure-handling).
- **Name reuse**: `RunSet.TryCreate*` blocks only concurrently `running`
  same-name agents in the same session; once finished or killed, `start` can
  reuse the name for a fresh isolated session.
- **Results & hooks**: Every exit fires `SubagentStop` with the matching
  `SubagentStart` ID. Partial findings and transcript paths are preserved on
  cancellation/failure; display metadata travels via `toolresult.AgentDetails`
  rather than polluting model text.
- **Concurrency**: `Registry` is RWMutex-protected; multiple executors and
  parallel foreground workers run concurrently with isolated per-run cwd and
  side-effect handoffs.

## Tests

```
internal/subagent/executor_test.go          — foreground/background runs, permissions, tool filtering.
internal/subagent/tools_mcp_glob_test.go    — MCP ceiling, deferred omission, mcp__<server>__* wildcards.
internal/subagent/executor_resume_test.go   — continuation history, policy freezing, attempt fencing.
internal/subagent/executor_inbox_*_test.go  — live steering inbox, closing handoff, provenance, fallback.
tests/integration/agent/                    — end-to-end parallel foreground, UI forwarding, persistence.
```

## See Also

- Code: `internal/subagent/`
- Tools & tasks: [`packages/tool.md`](tool.md), [`packages/task.md`](task.md), [`packages/mail.md`](mail.md)
- Guide: [`guides/writing-a-subagent.md`](../guides/writing-a-subagent.md)
- Layer: `feature`
