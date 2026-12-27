# MCP & Tool Evolution

> Status: P0 merged (PR #1014) · P1 open (PR #1015) · P2–P3 & Blog planned.

## Core Design Decisions

- **Deferred loading (`ToolSearch` + `ToolCall`)**:
  - Unified 3-state model (built-in + MCP): `● direct` (MCP pin `★ direct`), `◐ deferred`, `○ off`.
  - Zero extra mode knob: `ToolCall` ON = **Proxy mode** (cache-stable `req.Tools`); `ToolCall` OFF = **Promote mode** (`ToolSearch` loads schemas directly).
  - Zero `mcp.json` changes — all policy lives in `settings.json` (`disabledTools`, `deferredTools`, `mcp.{toolLoading, autoDeferTools, autoDeferPercent}`).
  - Cache-boundary re-evaluation only (start, `/clear`, `/resume`, `/compact`, physical `/model` switch); 2-tab `/tools` ⇄ `/mcp` panel + `/context` token ledger.
- **Pi-inspired defaults (`internal/setting/tool_defaults.go`)**:
  - Direct (7): `Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, `Agent`.
  - Deferred (4): `WebFetch`, `WebSearch`, `SendMessage`, `GenerateImage`; MCP `auto` (`>15` tools or `>5%` context).
  - Disabled: `Cron`, secondary Windows shell.
- **Atomic `Agent` lifecycle (5 actions, unique `name` only)**:
  - `start` (default) | `continue` (steer running / resume idle) | `inspect` (read-only) | `list` (read-only) | `kill` (permanent). Zero `agent_id` / `AgentStop` / `TaskOutput` coupling.
  - Only concurrently `running` same-name agents collide; finished/killed names can be reused by `start` for a fresh isolated instance (`CreatedSeq` picks latest).
  - `SendMessage` is strictly cross-session (Group peers & San Desk) and parent-only.
  - Orthogonal envelopes: `*-result` (`<agent-result>`, `<shell-result>`, `<hook-result>`), `*-message` (`<agent-message>`, `<group-message>`, `<desk-message>`), `*-event` (`<desk-event>`).
- **Subagent MCP ceiling & output protection**:
  - Generic workers omit parent-deferred MCPs; `allow_tools` / `deny_tools` accept `mcp__<server>__*` wildcards.
  - `ToolOutputPolicy` caps `mcp__*` (direct & `ToolCall`) at 24 KB with lossless structural JSON preview + persisted file path.
- **`san` vs `sdk-go`**: Protocol/sandbox primitives in `sdk-go`; policy, permissions, hooks, and UI in `san`.

## Coding Agent Comparison (Blog Reference)

| Agent | Strategy | Trade-off |
| --- | --- | --- |
| **Claude Code** | `ToolSearch` + native `defer_loading` + experimental JS Code Mode | Deepest Anthropic integration; `defer_loading` tied to vendor API. |
| **Pi** | Minimal 4-tool core + Pi 1.0 Native MCP + QuickJS `Codemode` | Top context hygiene & composability; JS-centric workflow. |
| **Codex CLI** | Compact core + Responses `tool_search` + `defer_loading` | Strong Responses integration; lacks per-tool pinning. |
| **San** | Provider-agnostic `ToolSearch`/`ToolCall` (Proxy + Promote) + `★ direct` pinning + Pi defaults + atomic `Agent` | Works across OpenAI/Anthropic/Gemini/Copilot with warm prompt cache. |

## Roadmap

| Phase | Status | Scope |
| --- | --- | --- |
| **P0** | Merged (#1014) | `ToolSearch`/`ToolCall`, Pi defaults, cache-boundary re-eval, `/tools` ⇄ `/mcp`, ACP/headless parity |
| **P1** | Open (#1015) | 5-action `Agent`, `<agent-result>`/`<shell-result>`/`<hook-result>`, Group/Desk-only `SendMessage`, `mcp__<server>__*` ceiling, 24 KB MCP JSON preview |
| **P2** | Planned | Sandboxed JS Code Mode (`wazero` + QuickJS in `sdk-go`, `mcp.toolLoading: "codemode"`) |
| **P3** | Planned | Skills over MCP (SEP-2640), `_meta` capability negotiation, `san mcp tools/call` CLI |
| **Follow-ups** | Planned | Feature doc (`docs/features/deferred-tools.md`) + EN/ZH blog (`docs/blogs/`); Session UX: expandable subagent tree in `Store.Export` & `/tree`/Inspector via `ParentLink{Session, CallID}` |
