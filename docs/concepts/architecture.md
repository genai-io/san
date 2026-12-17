# Architecture

San is a single-binary terminal AI coding assistant. The runtime is an
event-driven agent loop running inside a Bubble Tea TUI shell, with extension
surfaces for skills, plugins, MCP servers, hooks, slash commands, and
subagents.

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

The interactive TUI (`internal/app/tui`) runs on `github.com/genai-io/tui-go`
(`tui.App` + declarative `tui.Node` component tree). Three input sources feed
the agent's message queue; background pumps marshal agent outbox events back
onto the UI goroutine via `engine.Update(...)`.

```
   Source 1 (User)         Source 2 (Agents)        Source 3 (System)
   submit                  agentDone                cronTick
   slash command           sendMsg                  asyncHook callback
   modal response          selfInject               file watcher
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
                                 v
                          TUI observation
                   (virtualized transcript, permission queue,
                    token tracker, status line)
```

- Source 1 routes through `internal/app/tui/input/`.
- Source 2 (agents → main) routes through `internal/runtime/mail/` (the shared message queue).
- Source 3 is handled directly by `internal/app/tui/`, which polls cron and async hooks.
- Output side renders through `internal/app/tui/chat/`.

The detailed walkthrough (sub-model conventions, runtime adapters, cmd
chains, directory structure of `internal/app/`) lives in
[`packages/app.md`](../packages/app.md). For the step-by-step trace from a
keystroke (or cron fire, or hub event) through the agent and back to
the terminal, see [`concepts/data-flow.md`](data-flow.md).
For how rendered output is composed (View() layout, Markdown pipeline,
tool blocks, scrollback vs repaint zone), see
[`concepts/rendering.md`](rendering.md).

## Layer Model

Code is divided into five layers with a single allowed dependency direction:

```
cmd  →  app  →  feature  →  core  →  infrastructure
```

| Layer | Members |
| --- | --- |
| `cmd` | `cmd/*` |
| `app` | Packages beneath `internal/app` (no root package) |
| `feature` | Business-domain packages (runtime, hook, skill, plugin, mcp, llm, tool, task, subagent, session, command, cron, persona, search, worktree, setting, runtime/mail, runtime/reminder, aside, reflect/{memory,skill,recap}, image, upgrade) |
| `core` | `internal/core` |
| `infrastructure` | `internal/infra/{atomicfile,confdir,filecache,log,markdown,proc,secret}` |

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
