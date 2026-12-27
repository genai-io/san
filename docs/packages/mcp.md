---
package: github.com/genai-io/san/internal/mcp
layer: feature
---

# mcp

Model Context Protocol (MCP) client connecting external `stdio` / HTTP servers,
resolving deferred exposure policy, and dispatching tool, resource, and prompt
calls.

## Purpose

Connects San to external MCP servers configured in `<project>/.san/mcp.json`
(or `.claude/mcp_servers.json` / user config / plugins), exposes their tools as
`core.ToolSchema`, and routes invocations through `ServerSet.CallTool`.

## Contract

`mcp.ServerSet` tracks configured servers by name (enabled, disabled, or
disconnected). `List`, `Connect`, `Disconnect`, `ToolSchemas`, and `CallTool`
manage live connections and dispatch. `mcp.Default()` returns the shared set;
`mcp.NewSession(...)` creates a session-owned set.

### Deferred Tool Loading & Exposure Policy

`mcp.json` stays 100% standard. San exposure policy lives in `settings.json`:

- `deferredTools`: per-tool overrides for built-in and MCP tools (`true` defers; `false` pins MCP tools `★ direct`).
- `mcp.toolLoading`: `"auto"` (default), `"deferred"`, or `"direct"` (`SAN_MCP_TOOL_LOADING` overrides).
- `mcp.autoDeferTools`: tool-count threshold (default `15`, `0` disables).
- `mcp.autoDeferPercent`: context-window percentage threshold (default `5`, `0` disables; `8000`-token fallback when window is unknown).

`ResolveExposure` locks exposure while the prompt cache is warm and
re-evaluates only on cold-cache boundaries (start, `/clear`, `/resume`,
`/compact`, physical `/model` switch). Deferred tools are served via
`ToolSearch` (discovery) and `ToolCall` (proxy when ON; Promote mode when OFF),
with a compact bare-name directory in `reminder.ProviderDeferredTools`.
Users can also opt into `ToolScript` (San's Code Mode — comparable to
`codemode` in Pi / Claude Code) via `/tools` to orchestrate MCP and built-in
tools concurrently inside a `wazero` + QuickJS Wasm sandbox while routing every
inner `tools.call` through San's permission gate and hooks.

## Internals & Lifecycle

- `Initialize(Options{CWD, PluginServers})` loads config without connecting;
  worktrees read their own checked-out `.san/mcp.json` without falling back to
  the main checkout, gated by workspace trust.
- `ConnectAll(ctx)` connects enabled servers; `/mcp` (tab 2 of `/tools`)
  manages servers and exposure policy live.
- Oversized `mcp__*` outputs (direct or `ToolCall`-proxied) cap at 24 KB in
  `runtime.ToolOutputPolicy` with a lossless structural JSON preview and
  persisted file path.
- Mutex-protected server map; goroutine-safe per-client routing.

## Tests

```
internal/mcp/policy_test.go                — exposure mode thresholds and pinning.
internal/mcp/worktree_config_test.go       — worktree config isolation and trust.
internal/mcp/server_set_connecting_test.go — connect/disconnect lifecycle.
```

## See Also

- Code: `internal/mcp/`
- Related: [`packages/tool.md`](tool.md), [`guides/configuration.md`](../guides/configuration.md)
- Layer: `feature`
