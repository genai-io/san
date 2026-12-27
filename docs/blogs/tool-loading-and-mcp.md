# Tool Scaling Is a Cache Problem

[简体中文](tool-loading-and-mcp.zh.md) · Part 2: [Stop Using the LLM as a JSON Pipe](toolscript-code-mode.md)

Attach four everyday MCP servers to any coding agent—GitHub, Linear, Sentry, and a code index—and look at the very first API request before a single line of code is written.

Fifty external tools plus a full built-in catalog can quietly place 16,000 tokens into `req.Tools` on turn 1. Most teams see that number first and treat tool scaling as a **context-length problem**: *"Too many schemas; let's load fewer of them."*

That diagnosis is only half right. The cost that actually hurts in real, multi-turn coding sessions is **prefix instability**.

## The silent cache cliff

Modern LLM APIs make long coding sessions affordable by caching the immutable prefix of a request—system prompt, tool definitions, and prior turns. Tool definitions sit right at the front of that prefix. Mutate `req.Tools` on turn 4, and everything that follows misses the cache.

Yet with MCP, `req.Tools` naturally wants to change at the worst possible moments:

```text
Typical eager MCP integration
  Turn 1: [System] [11 built-ins + 30 MCP tools] [User 1]           ──▶ cache write
  Turn 2: (4th MCP server finishes handshake, +15 tools injected)
          [System] [11 built-ins + 45 MCP tools] [User 1..2]        ──▶ CACHE MISS (re-bill everything)
  Turn 5: (agent searches & dynamically loads 2 more schemas)
          [System] [11 built-ins + 47 MCP tools] [User 1..5]        ──▶ CACHE MISS again
```

Loading too many tools upfront wastes tokens once on turn 1. Mutating `req.Tools` mid-session multiplies that waste across turns 2 through 30.

## How leading coding agents approach tool scaling

Across the current coding-agent ecosystem, several thoughtful designs have emerged—each optimizing for a different point in the trade-off space:

| Agent | Tool-loading strategy | Trade-off |
| --- | --- | --- |
| **Claude Code** | `ToolSearch` + Anthropic's native `defer_loading` API flag | Deepest native integration on Claude models; `defer_loading` is tied to vendor API support. |
| **Pi** | Radical 4-tool minimal core + progressive disclosure & native MCP | Sets the bar for context hygiene and composability; leans heavily on a JS-centric extension model. |
| **Codex CLI** | Compact core + OpenAI Responses `tool_search` & `defer_loading` | Strong Responses API integration; tied to Responses semantics and lacks per-tool pinning. |
| **OpenCode** | Multi-provider toolset with per-agent / per-server enablement toggles | Broad provider support and simple mental model; toggling tools manually still shifts `req.Tools` rather than cache-locking deferred calls. |
| **San** | Minimal 7-tool core + provider-agnostic `ToolSearch`/`ToolCall` (Proxy & Promote) + cold-start lock + `★ direct` pinning | Works identically across Anthropic, OpenAI, Gemini, and compatible gateways with warm prompt caches; adds one lookup hop on first use of a deferred tool. |

Those prior designs taught us two clear lessons: **Pi** proved how far a tiny default core goes, while **Claude Code** and **Codex CLI** proved that on-demand `ToolSearch` beats manual toggling. The missing piece for a multi-provider terminal agent was achieving the same cache-stable progressive disclosure *without* depending on any single vendor's wire flag—and *without* adding proprietary fields to `mcp.json`.

## How we solved it in San

When we ran into this wall while tracing real sessions in **[San](../../README.md)**—our terminal-native, multi-provider coding agent—we designed our tool-loading and MCP architecture around two reinforcing rules: **shrink the default prefix to a minimal core**, and **freeze it while the prompt cache is warm**.

### Start with seven tools, not fifty

Instead of treating built-ins and MCP servers as separate worlds, San models every tool with one unified three-state lifecycle—`direct`, `deferred`, or `off`—and opens every session with a deliberately small core:

- Only seven everyday tools load `direct` on turn 1 (`Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, `Subagent`).
- Optional built-ins (`WebFetch`, `WebSearch`, `Peer`, `GenerateImage`) start `deferred`, costing `0` schema tokens until needed.
- MCP servers default to `auto`: small toolsets load directly with zero ceremony; once enabled MCP tools cross `15` tools or `5%` of the model's context window, San defers them automatically.

All policy lives in `settings.json`, leaving `mcp.json` 100% standard. Global modes (`auto`, `deferred`, `direct`) govern both optional built-ins and MCP tools consistently, while per-tool overrides always win—so a high-frequency MCP tool can still be pinned `★ direct` even inside a deferred session.

### Proxy by default, Promote by choice

Once a tool is deferred, the model discovers its schema on demand via `ToolSearch`. The real architectural fork comes right after discovery: *how should the model invoke it?*

Appending the newly discovered schema into `req.Tools` (**Promote mode**) lets the model call the native function name on the next turn—at the cost of invalidating the prompt cache prefix. Pairing `ToolSearch` with one fixed `ToolCall` proxy (**Proxy mode**) keeps the schema inside the conversation turn while `req.Tools` stays byte-for-byte identical:

```text
San locked exposure (Proxy mode, default)
  Turn 1: [System] [7 core + ToolSearch + ToolCall] [Reminder: bare names] [User 1] ──▶ cache write
  Turn 2: (4th MCP server connects in background -> stays deferred behind ToolSearch)
          [System] [7 core + ToolSearch + ToolCall] [User 1..2]                     ──▶ CACHE HIT
  Turn 5: Model calls ToolSearch("github pr") -> ToolCall("mcp__github__list_prs")
          [System] [7 core + ToolSearch + ToolCall] [User 1..5]                     ──▶ CACHE HIT
```

San defaults to **Proxy** for cross-provider cache stability while keeping **Promote** one toggle away. To close the last loophole, San **locks** effective tool exposure at cold start: if an MCP server is still connecting when turn 1 begins under `auto`, San locks MCP exposure to `deferred` upfront rather than letting a late handshake poison the cache. Mid-session edits persist immediately and take effect on the next genuine cache boundary—`/compact`, a physical model switch, `/clear`, or a new session.

### Containing the rest of MCP's blast radius

Once `req.Tools` stays lean and frozen, three secondary scaling issues appear in production:

1. **Oversized responses.** One noisy MCP call can still dump 120 KB of JSON into the conversation. San caps `mcp__*` outputs (direct or proxied) at `24 KB`, replacing the tail with a lossless structural JSON preview and a file path on disk so the model can inspect only what it needs.
2. **Subagent inheritance.** Delegating a focused code search to a subagent shouldn't drag 40 parent MCP tools along with it. Generic subagents omit parent-deferred MCP servers by default; specialized subagents opt in explicitly via `mcp__<server>__*` patterns.
3. **Remote skills (SEP-2640).** Servers advertising `io.modelcontextprotocol/skills` can ship reusable team workflows alongside tools. San bridges remote skills at the *lowest* priority via the dynamic skills directory reminder—so local skills always win and the static system prompt never mutates—and enforces fail-closed byte-size and SHA-256 verification before any remote `SKILL.md` or bundled reference reaches the model.

## What this trade-off costs—and why it's worth it

Proxy mode isn't free. Calling a deferred tool takes one extra `ToolSearch` lookup the first time it's used in a session, and invoking it through `ToolCall(name, arguments)` is slightly more indirect than calling a top-level function signature.

In practice, that trade-off pays for itself almost immediately. Most coding turns never touch 90% of connected MCP servers; paying a tiny one-time lookup on the rare turn that *does* need Linear or Sentry is vastly cheaper than paying 15,000 schema tokens on every turn—or invalidating a 60,000-token prompt cache halfway through debugging. And whenever a workflow genuinely leans on one MCP tool every turn, pinning it `★ direct` removes even that one-time hop.

**The takeaway:** tool scaling isn't just a context-length problem—it's a prefix-stability problem. Keep the default prefix tiny, freeze it while the cache is warm, and let discovery happen inside the conversation rather than mutating the request header.

## References

- Anthropic — [Introducing advanced tool use on the Claude Developer Platform](https://www.anthropic.com/news/advanced-tool-use) (`ToolSearch` and `defer_loading`)
- Model Context Protocol — [MCP Specification](https://modelcontextprotocol.io/) (including SEP-2640 Skills over MCP)
- Pi — [badlogic/pi-mono](https://github.com/badlogic/pi-mono)
- OpenAI Codex CLI — [openai/codex](https://github.com/openai/codex)
- OpenCode — [anomalyco/opencode](https://github.com/anomalyco/opencode)
- San — [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md) · Next in series: [Stop Using the LLM as a JSON Pipe](toolscript-code-mode.md)
