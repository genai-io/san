# MCP & Tool Evolution

> Status: Active — P0 shipped in PR #1014 (`feat/deferred-tools-mcp`); P1–P3 and Feature Doc / Blog planned.

## Problem

Eager MCP 1.0 loading causes two forms of context bloat:
1. **Static schema bloat**: 5–10 MCP servers consume 30k–55k tokens before turn 1, causing Context Rot.
2. **Dynamic intermediate bloat**: multi-step tool loops bounce large JSON payloads back through the model.

## Naming & Core Design Decisions (Do Not Lose)

- **Canonical pair**: `ToolSearch` (read-only discovery, `◆ system`) + `ToolCall` (proxy executor, toggleable). Symmetric with `WebSearch`/`WebFetch` and `Agent`/`AgentStop`.
- **Unified 3-state model** (built-in + MCP): `● direct` (MCP pin = `★ direct`), `◐ deferred`, `○ off`.
- **Proxy vs Promote (zero extra config knob)**:
  - `ToolCall` ON → **Proxy mode** (`req.Tools` immutable, maximal prompt-cache hit rate).
  - `ToolCall` OFF → **Promote mode** (`ToolSearch` loads matched tools directly into `req.Tools`).
- **Zero `mcp.json` pollution**: Keep `mcp.json` 100% standard. All San policy lives in `settings.json` (`disabledTools`, `deferredTools`, `mcp.{toolLoading, autoDeferTools, autoDeferPercent}`).
- **Pi-inspired defaults (`internal/setting/tool_defaults.go`)**:
  - Direct (7): `Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, `Agent`
  - Deferred (4): `WebFetch`, `WebSearch`, `SendMessage`, `GenerateImage`; MCP `auto` (`>15` tools or `>5%` context, `8k` fallback)
  - Disabled: `Cron`, `AgentStop`, secondary Windows shell
- **Cache-boundary re-evaluation**: Lock exposure while prompt cache is warm; re-evaluate on cold-cache boundaries (start, `/clear`, `/resume`, `/compact`, physical `/model` switch).
- **Transparent UX**: 2-tab `/tools` ⇄ `/mcp` panel (progressive-disclosure `auto` thresholds), `ToolSearch`/`ToolCall` visible only when deferred is active (with Proxy/Promote notes), calibrated `EstimateToolSchemaTokens` shared with `/context`.
- **Fail-closed security**: `GateDeferredTarget` blocks unavailable targets before hooks/prompts; `HookedPermission`, `PostTool`, `ToolOutputPolicy`, and UI unwrap `ToolCall` to canonical target names. `ParentToolSource` keeps deferred built-ins available to subagents.
- **`san` vs `sdk-go`**: Protocol/sandbox primitives go in `sdk-go`; policy, permissions, hooks, and UI stay in `san`.

## Coding Agent Comparison (Feature Doc & Blog Reference)

| Agent | Evolution | Context Strategy | Key Trade-off |
| --- | --- | --- | --- |
| **Claude Code** | Eager MCP → `MCPSearch` → `ToolSearch` (+ built-ins) → experimental Code Mode + Skills over MCP | Native `defer_loading` + `ToolSearch`, JS Code Mode | Deepest Anthropic integration; native `defer_loading` tied to vendor API. |
| **Pi** | Minimal 4-tool core (*"No MCP"*) → Pi 1.0 Native MCP + QuickJS `Codemode` | Minimal surface + default JS sandbox orchestration | Top context hygiene & composability; developer/JS-centric workflow. |
| **Codex CLI** | Compact core + MCP + `SKILL.md` → Responses `tool_search` + `defer_loading: true` | Server-side `tool_search` + skill tool deps | Strong Responses integration; reports of silent completion without per-tool pinning. |
| **San** | Eager MCP + #1012 Resources/Prompts → **P0 Unified Deferred (`ToolSearch`/`ToolCall` Proxy + Promote, Pi defaults, cache-boundary re-eval)** → P1 Isolation → P2 WASM Code Mode | Multi-provider cache-stable Proxy + 1-toggle Promote + `★ direct` pinning + token ledger | Provider-agnostic (OpenAI/Anthropic/Gemini/Copilot), solves silent completion via pinning & bare-name directory. |

## Roadmap

| Phase | Status | Focus |
| --- | --- | --- |
| **P0** | Shipped (PR #1014) | Unified `ToolSearch`/`ToolCall` (Proxy + Promote), Pi defaults, cache-boundary re-eval, `/tools` ⇄ `/mcp` & `/context`, ACP/headless parity |
| **P1** | Planned | Subagent MCP isolation (decouple ceiling from parent prompt), lazy stdio connect, tighter MCP `ToolOutputPolicy` (~24–30k + JSON preview) |
| **P2** | Planned | Sandboxed JS Code Mode (`wazero` + QuickJS in `sdk-go`, `mcp.toolLoading: "codemode"`, permission-gated `tools.*` bridge) |
| **P3** | Planned | Skills over MCP (SEP-2640), `_meta` capability negotiation, `san mcp tools/call` CLI |

## Planned Docs & Blog

- **Feature Doc**: `docs/features/deferred-tools.md` + `docs/features.md` / `docs/features.zh.md` updates.
- **Blog (EN + ZH in `docs/blogs/`)**: *How Coding Agents Evolved Past MCP 1.0 Context Bloat (Claude Code vs Pi vs Codex vs San)* — static vs dynamic bloat, industry convergence, San's first-principles P0 design, and P1/P2 outlook.
