# Why we stopped loading every tool upfront: San's tool loading and MCP strategy

[简体中文](tool-loading-and-mcp.zh.md) · Next in series: [Why San added ToolScript (Code Mode)](toolscript-code-mode.md)

Early on, adding a new tool or connecting an MCP server felt free: register its schema, pass it in `req.Tools`, and let the model decide whether to call it. That assumption breaks quickly once a workspace grows past a handful of tools.

Connect three or four everyday MCP servers—GitHub, Linear, Sentry, a code-graph or database helper—and two distinct problems show up before the agent solves a single line of code:

1. **The upfront schema tax.** Fifty external tools plus a full built-in catalog easily consume 12,000–20,000 tokens of `req.Tools` on *every* turn, even when the task only needs `Read`, `Edit`, and `Bash`. Tool selection quality degrades alongside token cost.
2. **The prompt cache cliff.** Even worse than static size is *mutation*. If a slow MCP server finishes its handshake on turn 2, or a tool definition changes mid-conversation, the provider's prompt cache prefix is invalidated and the entire prior context has to be re-billed from scratch.

## Why the obvious workarounds fall short

Before designing San's loading architecture, we looked at three common shortcuts and why each one breaks down:

- **Manually toggling tools before each task.** High friction; users either turn tools off and forget they exist, or leave everything enabled and silently pay the token tax.
- **Depending on a vendor-specific `defer_loading` API.** Ties the agent loop to one provider's wire protocol. San runs across Anthropic, OpenAI, Gemini, and OpenAI-compatible backends—context hygiene has to work everywhere.
- **Extending `mcp.json` with San-specific flags.** Breaks interoperability with standard MCP configs shared across teams and tools.

## San's strategy: four deliberate bets

### 1. Minimal core by default, unified three-state control

Instead of treating built-in tools and MCP tools as separate worlds, San models every tool with the same three states—**`direct`**, **`deferred`**, and **`off`**—and starts from a minimal core:

- **7 core built-ins load `direct`**: `Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, and `Subagent`.
- **Optional built-ins (`WebFetch`, `WebSearch`, `Peer`, `GenerateImage`) start `deferred`**: `0` schema tokens in `req.Tools` until needed.
- **MCP servers default to `auto`**: direct when small, automatically deferred once enabled MCP tools exceed `15` tools or `5%` of the active model's context window.

Every global mode (`auto` / `deferred` / `direct`) governs both optional built-ins and MCP tools consistently, while any individual tool can still be overridden (for example, pinning one hot MCP tool as `★ direct` even in deferred mode). All policy lives in `settings.json`, leaving `mcp.json` 100% standard.

```text
Eager loading (45 MCP + 11 built-in)
  ~16,400 schema tokens in req.Tools every turn · late connect breaks prompt cache

San default ("auto")
  7 core built-ins (~3,100 tok) + 0 schema tokens for deferred tools
  Bare names advertised in a compact reminder · discovered on demand via ToolSearch
```

### 2. Proxy by default for cache stability; Promote when you want direct calls

Discovering a deferred tool via `ToolSearch` leaves a critical design choice: *how should the model invoke it once found?*

- **Proxy mode (`ToolSearch` + `ToolCall`, default):** `ToolSearch` returns the matched schema inside its tool result, and `ToolCall` executes it. Because `req.Tools` never changes between turns, prompt caches stay warm across every provider.
- **Promote mode (`ToolSearch` only):** Disable `ToolCall` and `ToolSearch` injects matched schemas directly into `req.Tools` for direct invocation on the next turn.

Making **Proxy** the default prioritizes cache stability and provider independence, while **Promote** stays one switch away for workflows that prefer direct tool calls.

### 3. Lock exposure while the prompt cache is warm

Even with deferred loading, hot-reloading `req.Tools` mid-session would still bust the cache. San evaluates effective exposure at session cold start and **locks** it for the lifetime of the warm cache:

- Mid-session policy changes are saved immediately and queued as pending until the next natural cache boundary (`/compact`, physical model switch, `/clear`, or a new session).
- If MCP servers are still connecting when turn 1 begins under `auto`, San locks MCP exposure to `deferred` upfront so late-connecting servers never inject schemas mid-conversation.

### 4. Scale MCP safely beyond tool schemas

Solving schema loading alone isn't enough when MCP servers also return huge payloads, spawn subagents, or distribute skills:

- **Output protection & subagent ceiling:** Oversized MCP responses (direct or proxied) cap at `24 KB` with a lossless structural JSON preview and a saved file path on disk. Generic subagents omit parent-deferred MCP servers by default so delegated workers stay lean unless explicitly granted `mcp__<server>__*` access.
- **Skills over MCP (SEP-2640) with fail-closed integrity:** Servers advertising `io.modelcontextprotocol/skills` contribute remote skills at the *lowest* priority via the skills directory reminder—local user/project skills always win, and the static system prompt never mutates. Fetching remote `SKILL.md` or bundled resources enforces mandatory byte-size and SHA-256 verification before any content reaches the model.
- **Clear separation of concerns:** Tool exposure & execution policy live in one place, MCP server lifecycle & capability inspection in another, and skill enablement in a third—no tangled settings and no workspace-trust bypasses on untrusted project configs.

---

For full configuration options, panel details, and CLI commands, see the [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md). To see how San tackles the *second* half of context bloat—large intermediate tool results—continue to [From single tool calls to sandboxed orchestration: why San added ToolScript (Code Mode)](toolscript-code-mode.md).
