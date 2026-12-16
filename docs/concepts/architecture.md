# Architecture

San is a single-binary terminal AI coding assistant. The runtime is an
event-driven agent loop hosted inside a `tui-go` interactive terminal shell
(plus headless CLI print and ACP stdio hosts), with extension surfaces for
skills, plugins, MCP servers, hooks, slash commands, and subagents.

This page is the system-level overview. For per-package design see
[`packages/`](../packages/). For dependency rules and package-layer assignments
see [`operations/dependency-rules.md`](../operations/dependency-rules.md) and
[`packages/package-map.md`](../packages/package-map.md).

## Overview diagram

![San — pluggable models, search backends, personas, skills and extensions, and a self-evolving agent](../../assets/san.png)

For a grouped capability list, see the [feature overview](../features.md).

## Primitives

1. **Agent** — an LLM-in-a-loop: messages in through `Append`, events out on an `Outbox` channel. Contracts
   in `internal/core`; construction in `internal/runtime`. Agents communicate
   only through messages, no shared mutable state.
2. **Tools** — built-in capabilities the agent can call. Registered in
   `internal/tool` and gated by `internal/setting` permissions.
3. **Extensions** — skill, plugin, MCP server, hook, slash command, subagent.
   Four extension primitives; *plugin* is one *source* among many — see
   [`concepts/extension-model.md`](extension-model.md).
4. **Sessions** — canonical project identity, typed event persistence, resume,
   fork and native projections (`internal/session`), replayable read-only in the
   inspector (`internal/app/inspector`). The
   [session management design](../features/session-management.md)
   defines Project → Session → Events, with workspace as a session attribute and
   file-backed committed JSONL batches. All hosts use this backend; older
   transcript files are neither read nor converted.
5. **Providers** — every LLM vendor through one adapter
   (`internal/llm/vendor*.go`, over `genai-io/sdk-go`) and search backends
   (`internal/search/{exa,tavily,brave,serper}`).

## Runtime Model

The interactive shell runs on [`github.com/genai-io/tui-go`](https://github.com/genai-io/tui-go)
(`tui.App` + persistent `tui.Node` component tree). `tui.Host` owns all UI state
on the single `tui-go` UI goroutine; background goroutines (agent streams, tool
progress, permissions, cron, hooks, file watcher, git polling) marshal state
changes back onto the UI goroutine via `engine.Update(func() { ... })`.

```
   Source 1 (User)         Source 2 (Agents)        Source 3 (System)
   Composer submit         task completion          cron tick
   slash command           SendMessage              async hook callback
   overlay / prompt        self-learn notice        file watcher / group mail
            \                    |                       /
             \___________________|______________________/
                                 |
                           Host.Submit()
                                 v
                  ┌────────────────────────────┐
                  │           Agent            │
                  │  Append  →  Run  →  Outbox │
                  │   LLM  ↔  Tool  ↔  LLM ... │
                  └──────────────┬─────────────┘
                                 |
                    engine.Update(func() { ... })
                                 v
                    Persistent tui.Node tree
                  (Transcript tui.List, bottom Dock,
                   Box prompts, anchored Overlays)
```

- Source 1 (keyboard, composer, overlays) routes through `internal/app/tui/` (`host.go`, `host_commands.go`, `chat.Composer`, `overlay/*`).
- Source 2 (agents → main) routes through `internal/runtime/mail/` (the shared message queue, opened by `Host` as `mail.Main`).
- Source 3 (cron, async hooks, file watcher, group inbox) runs in background goroutines owned by `Host` and delivers updates via `engine.Update`.
- Human-in-the-loop approvals, questions, and secret prompts share `internal/app/ask/` with the ACP host and render via `Layout.PromptSlot` (`*tui.BoxView`) or anchored overlays.
- Output renders through persistent, cached `tui.Node` components in `internal/app/tui/chat/` and `internal/app/tui/overlay/`.

The detailed package contract lives in [`packages/app.md`](../packages/app.md).
For the step-by-step trace from a keystroke (or background trigger) through the
agent and back to the terminal, see [`concepts/data-flow.md`](data-flow.md).
For how the `tui-go` component tree, virtualized transcript, Markdown pipeline,
and tool blocks render frames, see [`concepts/rendering.md`](rendering.md).

## Layer Model

Code is divided into five layers with a single allowed dependency direction:

```
cmd  →  app  →  feature  →  core  →  infrastructure
```

| Layer | Members |
| --- | --- |
| `cmd` | `cmd/*` |
| `app` | Packages beneath `internal/app` (no root package) |
| `feature` | Business-domain packages (`runtime`, `runtime/mail`, `runtime/reminder`, `autopilot`, `autopilot/judge`, `aside`, `reflect/{memory,skill,recap}`, `group`, `llm`, `tool`, `session`, `task`, `todo`, `subagent`, `flow`, `cron`, `command`, `skill`, `plugin`, `mcp`, `hook`, `setting`, `setting/trust`, `persona`, `search`, `image`, `upgrade`) |
| `core` | `internal/core` |
| `infrastructure` | `internal/infra/{atomicfile,confdir,filecache,git,launcher,log,markdown,process,secret,shell}` |

Full membership list and allowed-edge rules live in
[`operations/dependency-rules.md`](../operations/dependency-rules.md) and
[`packages/package-map.md`](../packages/package-map.md). Both files are the
source of truth — update them together when a package moves or a new package
is added.

## Where to Read Next

| Want to understand… | Read |
|---|---|
| One specific package | [`packages/<name>.md`](../packages/) |
| A cross-cutting concept (extension model, prompt slots, permissions) | [`concepts/`](./) |
| A fact (slash command list, config field, env var, token limits) | [`features.md`](../features.md) |
| Why a decision was made | [Decision records](../features.md) |
| A design not yet built | [Proposals](../features.md) |
| How to accomplish a task | [`guides/`](../guides/) |
| Build, test, release the repo | [`operations/`](../operations/) |

## Change Rule

When a change alters package responsibility, dependency direction, runtime
flow, or extension behavior, update the corresponding document in the same
pull request.

- Adding or moving a top-level package: update
  [`packages/package-map.md`](../packages/package-map.md) and
  [`operations/dependency-rules.md`](../operations/dependency-rules.md).
- Changing a package's public interface: update
  [`packages/<name>.md`](../packages/) Contract section.
- Adding a new cross-cutting concept: write a
  [`concepts/`](./) page; do not bury it inside one package doc.
