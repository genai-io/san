# Tool scaling is a prefix-stability problem

[简体中文](tool-loading-and-mcp.zh.md) · Part 2: [Stop using the LLM as a JSON pipe](toolscript-code-mode.md)

Open a coding agent in a real repository with four MCP servers attached—GitHub, Linear, Sentry, and a code index—and look at the very first API request before you type a single line of code.

Fifty external tools plus a full built-in catalog can quietly place 16,000 tokens into `req.Tools` on turn 1. Most people notice that number first and treat tool scaling as a **context-length problem**: *"Too many schemas; let's load fewer of them."*

That diagnosis is only half right. The cost that actually hurts in long coding sessions is **prefix instability**.

## The silent cache cliff

Modern LLM providers bill long sessions cheaply because they cache the immutable prefix of a request—system prompt, tool definitions, and prior turns. Tool definitions sit right at the front of that prefix. Touch `req.Tools` on turn 4, and everything after it misses the cache.

With MCP servers, `req.Tools` wants to change constantly:

```text
Naive MCP integration
  Turn 1: [System] [11 built-ins + 30 MCP tools] [User 1]           ──▶ cache write
  Turn 2: (4th MCP server finishes handshake, +15 tools injected)
          [System] [11 built-ins + 45 MCP tools] [User 1..2]        ──▶ CACHE MISS (re-bill everything)
  Turn 5: (user searches & dynamically loads 2 more schemas)
          [System] [11 built-ins + 47 MCP tools] [User 1..5]        ──▶ CACHE MISS again
```

Once we traced real sessions in San's inspector, the pattern was unmistakable. Loading too many tools upfront wasted tokens on turn 1, but mutating `req.Tools` mid-session multiplied that waste across turns 2 through 30.

## Why the obvious answers didn't fit San

We considered three common shortcuts and rejected each for a specific reason.

**Manual toggling** shifts the burden onto the developer. In practice, people either turn tools off and forget they exist, or leave everything enabled and silently pay the tax.

**Vendor-specific `defer_loading` flags** work nicely when an agent only targets one API. San runs across Anthropic, OpenAI, Gemini, and OpenAI-compatible gateways; our context hygiene cannot depend on a single vendor's wire format.

**Custom fields in `mcp.json`** would let us annotate every server inline, but it would fork a file teams share across editors and tools. Standard `mcp.json` had to stay untouched.

## The strategy: shrink the prefix, then freeze it

Our solution rests on two ideas that reinforce each other: **start from a minimal core**, and **never mutate the tool prefix while a prompt cache is warm**.

### Start with seven tools, not fifty

We stopped treating built-in tools and MCP tools as separate worlds. Every tool in San now shares one three-state lifecycle—`direct`, `deferred`, or `off`—and every session starts from a deliberately small core:

- Only seven everyday tools load `direct` on turn 1 (`Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, `Subagent`).
- Optional built-ins (`WebFetch`, `WebSearch`, `Peer`, `GenerateImage`) start `deferred`, costing `0` schema tokens until needed.
- MCP servers default to `auto`: if a workspace only connects a handful of small tools, San exposes them directly with zero ceremony; once enabled MCP tools cross `15` tools or `5%` of the model's context window, San defers them automatically.

Everything lives in `settings.json`, never in `mcp.json`. Any global mode (`auto`, `deferred`, `direct`) applies coherently across both optional built-ins and MCP tools, while per-tool overrides always win—so you can pin one high-frequency MCP tool as `★ direct` even inside a deferred session.

### Proxy by default, Promote by choice

Once a tool is deferred, the model discovers its schema on demand through `ToolSearch`. The subtle architectural fork happens right after discovery: *how should the model call it?*

If `ToolSearch` appends the newly discovered schema into `req.Tools` (**Promote mode**), the model gets to call the tool natively on the next turn—at the price of invalidating the prompt cache prefix.

If instead San pairs `ToolSearch` with a single fixed `ToolCall` tool (**Proxy mode**), the discovered schema stays inside the conversation turn and `ToolCall` routes the execution:

```text
San locked exposure (Proxy mode, default)
  Turn 1: [System] [7 core + ToolSearch + ToolCall] [Reminder: bare names] [User 1] ──▶ cache write
  Turn 2: (4th MCP server connects in background -> stays deferred behind ToolSearch)
          [System] [7 core + ToolSearch + ToolCall] [User 1..2]                     ──▶ CACHE HIT
  Turn 5: Model calls ToolSearch("github pr") -> ToolCall("mcp__github__list_prs")
          [System] [7 core + ToolSearch + ToolCall] [User 1..5]                     ──▶ CACHE HIT
```

We made **Proxy** the default and kept **Promote** as a first-class switch. And to close the last loophole, San **locks** effective tool exposure at cold start: if an MCP server is still connecting when turn 1 fires in `auto` mode, San locks MCP exposure to `deferred` upfront rather than letting a late handshake poison the cache. Any policy edits made mid-session are persisted immediately and only take effect on the next genuine cache boundary—`/compact`, a physical model switch, `/clear`, or a new session.

### Extending MCP without inheriting its blast radius

Once MCP servers stop bloating `req.Tools`, three secondary failure modes surface in production:

1. **Oversized responses.** One noisy MCP call can still dump 120 KB of JSON into the conversation. San caps `mcp__*` outputs (direct or proxied) at `24 KB`, replacing the tail with a lossless structural JSON preview and a file path on disk so the model can inspect only what it needs.
2. **Subagent inheritance.** Delegating a focused code search to a subagent shouldn't drag 40 parent MCP tools along with it. Generic subagents omit parent-deferred MCP servers by default; specialized subagents opt in explicitly with `mcp__<server>__*` patterns.
3. **Remote skills (SEP-2640).** Servers advertising `io.modelcontextprotocol/skills` can distribute reusable workflows alongside tools. We inject those remote skills at the *lowest* priority via the dynamic skills directory reminder—so local skills always override remote ones and the static system prompt never changes—and enforce fail-closed byte-size and SHA-256 verification before any remote `SKILL.md` or bundled reference reaches the model.

## What this trade-off costs—and why it's worth it

Proxy mode isn't free. Calling a deferred tool takes one extra `ToolSearch` lookup the first time it's used in a session, and invoking it through `ToolCall(name, arguments)` is slightly more indirect than calling a top-level function signature.

In practice, that trade-off pays for itself almost immediately. Most coding turns never touch 90% of connected MCP servers; paying a tiny one-time lookup on the rare turn that *does* need Linear or Sentry is vastly cheaper than paying 15,000 schema tokens on every turn—or invalidating a 60,000-token prompt cache halfway through a debugging session. And when a workflow *does* depend heavily on one MCP tool, pinning it `★ direct` removes even that one-time hop.

**The takeaway we landed on:** tool scaling isn't just a context-length problem—it's a prefix-stability problem. Keep the default prefix tiny, freeze it while the cache is warm, and let discovery happen inside the conversation rather than mutating the request header.

---

Next in this series: once schemas stop bloating your context, raw intermediate tool results become the next bottleneck—[Stop using the LLM as a JSON pipe: why we built ToolScript](toolscript-code-mode.md). For full settings, commands, and panel behavior, see the [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md).
