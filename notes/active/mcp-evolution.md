# MCP & Tool Evolution

> Status: P0 merged (PR #1014) · P1 merged (PR #1015) · P1.5 (`Peer` multi-session unification) in progress · P2–P3 & Blog planned.

## Core Design Decisions

- **Deferred loading (`ToolSearch` + `ToolCall`)**:
  - Unified 3-state model (built-in + MCP): `● direct` (MCP pin `★ direct`), `◐ deferred`, `○ off`.
  - Zero extra mode knob: `ToolCall` ON = **Proxy mode** (cache-stable `req.Tools`); `ToolCall` OFF = **Promote mode** (`ToolSearch` loads schemas directly).
  - Zero `mcp.json` changes — all policy lives in `settings.json` (`disabledTools`, `deferredTools`, `mcp.{toolLoading, autoDeferTools, autoDeferPercent}`).
  - Cache-boundary re-evaluation only (start, `/clear`, `/resume`, `/compact`, physical `/model` switch); 2-tab `/tools` ⇄ `/mcp` panel + `/context` token ledger.
- **Pi-inspired defaults (`internal/setting/tool_defaults.go`)**:
  - Direct (7): `Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, `Subagent`.
  - Deferred (4): `WebFetch`, `WebSearch`, `Peer`, `GenerateImage`; MCP `auto` (`>15` tools or `>5%` context).
  - Disabled: `Cron`, secondary Windows shell.
- **Two collaboration primitives only**:
  - **In-session (`Subagent`)**: 5 actions (`start` | `continue` | `inspect` | `list` | `kill`) keyed by session `name` only (zero `agent_id` / `AgentStop` / `TaskOutput`). Only concurrently running same-name subagents collide; finished/killed names can be reused cleanly (`CreatedSeq` picks latest).
  - **Cross-session (`Peer`)**: 3 actions (`list` | `inspect` | `send`), parent-only, default `deferred`, scoped strictly to online sessions in the same Git repo/worktree or shared `group` tag (idle >30m folded). Replaces `SendMessage`, `/group`, `internal/group`, and `DeskGroup` on `~/.san/desk/` (`<peer-message>`). `san desk` exposes 4 crisp `<Domain><Verb>` tools (`SessionInspect`, `SessionSend`, `SessionControl`, `SessionHandoff`).
  - Orthogonal envelopes: `*-result` (`<subagent-result>`, `<shell-result>`, `<hook-result>`), `*-message` (`<subagent-message>`, `<peer-message>`, `<desk-message>`), `*-event` (`<desk-event>`).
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
| **San** | Provider-agnostic `ToolSearch`/`ToolCall` (Proxy + Promote) + `★ direct` pinning + Pi defaults + atomic `Subagent` & `Peer` | Works across OpenAI/Anthropic/Gemini/Copilot with warm prompt cache. |

## Roadmap

| Phase | Status | Scope |
| --- | --- | --- |
| **P0** | Merged (#1014) | `ToolSearch`/`ToolCall`, Pi defaults, cache-boundary re-eval, `/tools` ⇄ `/mcp`, ACP/headless parity |
| **P1** | Merged (#1015) | 5-action `Agent`, `<agent-result>`/`<shell-result>`/`<hook-result>`, `mcp__<server>__*` ceiling, 24 KB MCP JSON preview |
| **P1.5** | Merged (#1016) + #1018 | Unified `Peer` (`list`/`inspect`/`send`) scoped to repo/worktree or `group` tag, rename `Agent` → `Subagent`, 4 crisp Desk tools (`SessionInspect`/`SessionSend`/`SessionControl`/`SessionHandoff`), retire `SendMessage`/`/group`/`DeskGroup` & stale docs |
| **P2** | Planned | Sandboxed JS Code Mode (`wazero` + QuickJS in `sdk-go`, `mcp.toolLoading: "codemode"`) |
| **P3** | Planned | Skills over MCP (SEP-2640), `_meta` capability negotiation, `san mcp tools/call` CLI |
| **Follow-ups** | Planned | Feature doc (`docs/features/deferred-tools.md`) + EN/ZH blog (`docs/blogs/`); Session Tree subagent export/drill-down |
