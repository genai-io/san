---
package: github.com/genai-io/san/internal/mcp
layer: feature
---

# mcp

Model Context Protocol (MCP) client connecting external `stdio` / HTTP servers,
resolving deferred exposure policy, discovering SEP-2640 skills, and dispatching
tool, resource, and prompt calls.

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
- `mcp.toolLoading`: `"auto"` (default — defers optional built-ins and auto-defers MCP tools above the limits), `"deferred"` (defers optional built-ins and all MCP tools), or `"direct"` (loads all enabled built-in and MCP tools directly unless explicitly deferred; `SAN_MCP_TOOL_LOADING` overrides).
- `mcp.autoDeferTools`: tool-count threshold (default `15`, `0` disables).
- `mcp.autoDeferPercent`: context-window percentage threshold (default `5`, `0` disables; `8000`-token fallback when window is unknown).

`ResolveExposure` locks exposure while the prompt cache is warm and
re-evaluates only on cold-cache boundaries (start, `/clear`, `/resume`,
`/compact`, physical `/model` switch). Deferred tools are served via
`ToolSearch` (discovery) and `ToolCall` (proxy when ON; Promote mode when OFF),
with a compact bare-name directory in `reminder.ProviderDeferredTools`.
Users can also opt into `ToolScript` (San's Code Mode) via `/tools` to
orchestrate MCP and built-in tools concurrently inside a `wazero` + QuickJS
Wasm sandbox while routing every inner `tools.call` through San's permission
gate and hooks.

## Internals & Lifecycle

- `Initialize(Options{CWD, PluginServers})` loads config without connecting;
  worktrees read their own checked-out `.san/mcp.json` without falling back to
  the main checkout, gated by workspace trust.
- `ConnectAll(ctx)` connects enabled servers (expanding `${VAR}` / `${VAR:-default}`
  in `command`, `args`, `env`, `url`, and `headers` at connect time without mutating
  `mcp.json`); `/mcp` opens the standalone MCP management panel (`Servers` | `Add`
  with search, connect/reconnect, disconnect, add/edit with `Env`/`Headers` KV fields,
  and remove) and also accepts `/mcp add`, `/mcp edit`, and `/mcp get`, while `/tools`
  (`Tools` | `Policy`) manages per-tool exposure and loading/execution policy
  (`Tool loading`, `ToolSearch`, and `ToolScript`).
- Oversized `mcp__*` outputs (direct or `ToolCall`-proxied) cap at 24 KB in
  `runtime.ToolOutputPolicy` with a lossless structural JSON preview and
  persisted file path.
- **Skills over MCP (SEP-2640)**: Servers advertising
  `io.modelcontextprotocol/skills` expose skills via `skills/list` / `skills/get`
  and `resources/read` with mandatory byte-size and SHA-256 verification.
  `internal/app/ext.SyncMCPSkills` bridges them into `skill.Registry` as
  lowest-priority `ScopeMCP` entries (`<server>:<name>`), active by default via
  the `ProviderSkillsDirectory` reminder (never mutating the static system
  prompt). Local skills always override remote skills, and user state overrides
  in `/skills` persist across reconnects.
- **CLI inspection & invocation**: `san mcp tools [server]` (`--schema`, `--json`)
  connects and lists live tools, token estimates, SEP-2640 skills, and prompts;
  `san mcp call <server> <tool> [json-args]` (`--stdin`, `--json`) invokes one
  tool directly from the terminal.
- Mutex-protected server map; goroutine-safe per-client routing.

## Tests

```
internal/mcp/policy_test.go                — exposure mode thresholds and pinning.
internal/mcp/skills_test.go                — SEP-2640 skill discovery and integrity enforcement.
internal/mcp/worktree_config_test.go       — worktree config isolation and trust.
internal/mcp/server_set_connecting_test.go — connect/disconnect lifecycle.
```

## See Also

- Code: `internal/mcp/`
- Related: [`packages/tool.md`](tool.md), [`guides/configuration.md`](../guides/configuration.md)
- Layer: `feature`
