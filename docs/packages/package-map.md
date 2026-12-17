# Package Map

This map describes current package ownership and the layer each package
belongs to. It should match the code under `cmd/` and `internal/`. Layer
names are defined in `../operations/dependency-rules.md` — update both files together when
the assignment changes.

## Entrypoints

| Path | Layer | Responsibility |
| --- | --- | --- |
| `cmd/san` | `cmd` | Main CLI binary. Parses flags and dispatches to the interactive, print or protocol host. |

## Application Shell

`internal/app` groups host packages; the directory itself is not a Go package.

| Path | Layer | Responsibility |
| --- | --- | --- |
| `internal/app/tui` | `app` | Default `tui-go` interactive host (`Host`, declarative Flex layout, Fullscreen/Inline screen modes). |
| `internal/app/tui/chat` | `app` | Persistent, cached conversation and dock components for `tui`. |
| `internal/app/tui/overlay` | `app` | Anchored modal and picker overlays for `tui`. |
| `internal/app/tuilegacy` | `app` | Legacy Bubble Tea interactive host (opt-in via `--legacy-tui` or `SAN_TUI=legacy`), session restore and event routing. |
| `internal/app/tuilegacy/chat` | `app` | Legacy Bubble Tea conversation rendering state and agent outbox observation. |
| `internal/app/tuilegacy/input` | `app` | Legacy Bubble Tea text input, selectors, approvals, user-input flow. |
| `internal/app/ask` | `app` | User request lifetimes and permission resolution shared by TUI and ACP; no rendering or transport. |
| `internal/app/tuilegacy/widgets` | `app` | Shared terminal widgets, including input history (`widgets/history`) and completions (`widgets/suggest`). |
| `internal/app/acp` | `app` | ACP stdio host: native sessions, turns, permissions, extensions and workers, without the TUI. |
| `internal/app/ext` | `app` | Exposes plugin-provided extensions to hosts. |
| `internal/app/inspector` | `app` | Transcript inspector server, replay, stream, embedded UI. |
| `internal/app/hook` | `app` | Binds hooks to sessions. |
| `internal/app/cli` | `app` | `cli.Print` and `cli.RunAgent` execute one-shot runs. CLI and ACP share provider/model selection in `internal/llm`; `cmd/san` emits startup diagnostics. |

## Core Contracts

| Path | Layer | Responsibility |
| --- | --- | --- |
| `internal/core` | `core` | Shared contracts for messages, tools, agents, sections, and system prompts. |

## Feature Packages

Agent, persistence, and orchestration:

| Path | Layer | Responsibility |
| --- | --- | --- |
| `internal/runtime` | `feature` | Agent construction, permission adapter, and runtime lifecycle. |
| `internal/runtime/reminder` | `feature` | Per-conversation [reminder queue](../packages/reminder.md), input preparation, and shared reminder block format. |
| `internal/runtime/mail` | `feature` | Routes addressed messages and task completions between agents; independent of the agent runtime. |
| `internal/autopilot` | `feature` | Decides when a mission may continue or must hand control back, applies continuation limits, and builds suggestion prompts. The TUI supplies live state and applies decisions: schedule work, pause the mission, or notify the user. |
| `internal/aside` | `feature` | Focused model calls outside the main conversation, with request snapshots and session-owned recording. |
| `internal/reflect/memory` | `feature` | Repository memory updates, change validation, and note storage. |
| `internal/llm` | `feature` | The active connection, the provider registry, the model store, error classification, cost tracking, and the `vendor_*` adapter reaching every vendor through `genai-io/sdk-go`. |
| `internal/tool` | `feature` | Built-in tool schemas, registry, adapters, permission checks, execution. Subpackages hold the tool adapters, named after the capability they expose (`fs`, `agent`, `cron`, `skill`, `web`, `ask`, `group`); `register` blank-imports them all to trigger registration; `perm` and `toolresult` are shared types. |
| `internal/session` | `feature` | Canonical project/session identity, typed events and native messages, request/state/display projections, assets, resume-directory validation, resume, fork and retention. |
| `internal/task` | `feature` | Background task storage and shutdown, bash and agent task execution, output storage. |
| `internal/todo` | `feature` | Agent to-do list state and background worker items. |
| `internal/subagent` | `feature` | Subagent registry, loading, matching, execution, storage, progress tools. |
| `internal/flow` | `feature` | Collaboration blueprints, validation, dependency scheduling, bounded loops/fan-out and checkpoint recovery. Nodes use the existing subagent executor; task detail stays native. |
| `internal/group` | `feature` | Groups of sessions on one machine: member files, per-member inboxes, online status from pid and process start time. |
| `internal/cron` | `feature` | Cron definitions, storage, service, loop. |
| `internal/reflect/recap` | `feature` | Return recap instructions and model-response handling; the TUI owns timing and display. |
| `internal/reflect/skill` | `feature` | Auto Skill review, proposal validation, and agent-owned skill changes. |

Extension surfaces:

| Path | Layer | Responsibility |
| --- | --- | --- |
| `internal/command` | `feature` | Slash command registry, built-ins, Markdown command loading. |
| `internal/skill` | `feature` | Skill registry, loading, lazy loading metadata. |
| `internal/plugin` | `feature` | Plugin compatibility, loading, installation, marketplace, integration. |
| `internal/mcp` | `feature` | MCP config, client, registry, tool catalog synchronization, caller and hook integration. |
| `internal/mcp/transport` | `feature` | MCP transport implementations. |
| `internal/hook` | `feature` | Hook registry, matcher, engine, executors, store. |

Configuration and supporting capabilities:

| Path | Layer | Responsibility |
| --- | --- | --- |
| `internal/setting` | `feature` | Settings loading, merge, permissions, workspace trust policy and state, operation mode, workdir, env. |
| `internal/setting/trust` | `feature` | Collects cross-feature trust findings for entrypoints; asks settings to trust clean workspaces for the session. |
| `internal/persona` | `feature` | Persona registry (system-prompt parts, skills, settings overlay), template, paths. |
| `internal/search` | `feature` | Search provider implementations and factory. |
| `internal/autopilot/judge` | `feature` | Shared [Autopilot policy and context](../guides/autopilot.md#how-decisions-work); tool-free review of permissions, shell prompts and agent questions. |
| `internal/image` | `feature` | Image handling + `core.Image` adapter; provisional — see note in `../operations/dependency-rules.md`. |
| `internal/upgrade` | `feature` | Replaces the running binary with a newer GitHub release by download-beside-and-rename; shared by `san update` and the TUI's background check. |

## Infrastructure Helpers

| Path | Layer | Responsibility |
| --- | --- | --- |
| `internal/infra/log` | `infrastructure` | Logging, request/response logs, development log paths. |
| `internal/infra/secret` | `infrastructure` | Secret storage helpers. |
| `internal/infra/filecache` | `infrastructure` | File restore/cache helpers. |
| `internal/infra/markdown` | `infrastructure` | Markdown frontmatter parsing. |
| `internal/infra/git` | `infrastructure` | Bounded, read-only local Git worktree status and push-destination helpers. |
| `internal/infra/launcher` | `infrastructure` | Cross-platform OS external app launchers (`OpenURL` and `$EDITOR`/`$VISUAL` commands). |
| `internal/infra/process` | `infrastructure` | Cross-platform child process-group, signal, and PID start-time helpers (Unix/Windows). |
| `internal/infra/shell` | `infrastructure` | Local shell discovery and command argument helpers (`bash`, `zsh`, `powershell`). |
| `internal/infra/confdir` | `infrastructure` | Shared `.san` configuration directory naming, and scanning config folders through symlinks. |
| `internal/infra/atomicfile` | `infrastructure` | Temp-file-then-rename file replacement, so a reader never sees a half-written file. |

## Ownership Rule

New behavior should live in the package that owns the capability. Add a new
top-level `internal/` package only when the behavior has a distinct lifecycle,
state model, or dependency boundary that does not fit an existing package.
When adding a package, assign it a layer in this map and confirm the imports
match `../operations/dependency-rules.md`.
