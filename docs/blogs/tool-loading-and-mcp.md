# Tools that stay out of your context until you need them

[简体中文](tool-loading-and-mcp.zh.md) · Next in series: [ToolScript (Code Mode)](toolscript-code-mode.md)

Attach three or four MCP servers to a coding agent—GitHub, Linear, Sentry, a database helper—and something quietly goes wrong before you type your first prompt. Fifty to eighty tool schemas land straight in `req.Tools`, burning 12,000–20,000 tokens on every turn even when you only asked the agent to fix a typo with `Read` and `Edit`. Worse, if one server finishes connecting on turn 2 or a schema shifts mid-session, the provider's prompt cache breaks and the whole conversation has to be re-billed from scratch.

San's tool-loading and MCP architecture keeps startup lean, keeps prompt caches warm across **every** LLM provider, and keeps your `mcp.json` 100% standard.

## The token tax, made visible

Compare what enters `req.Tools` on turn 1 in a workspace with 3 MCP servers (~45 external tools):

```text
Eager loading (typical agent)
  11 built-in tools + 45 MCP tools  ──▶  ~16,400 schema tokens on EVERY turn
  Late-connecting server on turn 2  ──▶  req.Tools changes ──▶ prompt cache miss

San progressive disclosure (default "auto" policy)
  7 core built-in tools             ──▶  ~3,100 schema tokens (Read/Edit/Write/Bash/Skill/Ask/Subagent)
  4 optional built-ins + 45 MCP     ──▶  0 schema tokens at startup (bare names in a compact reminder)
  ToolSearch + ToolCall proxy       ──▶  req.Tools stays byte-for-byte identical across turns
```

You can verify the exact numbers anytime with `/context`: San accounts separately for direct tool schemas and the tokens saved by deferred tools.

## Two ways to run deferred tools: Proxy vs. Promote

When the model needs a deferred tool—whether a built-in like `WebSearch` or `Peer`, or an MCP tool like `mcp__github__list_prs`—it calls `ToolSearch` first. What happens next is one toggle in `/tools` → `Policy`:

```text
  Proxy mode (default — cache-stable across all providers)
    Model ──▶ ToolSearch("github pr") ──▶ returns schema in tool result
    Model ──▶ ToolCall("mcp__github__list_prs", args) ──▶ PermissionGate ──▶ MCP server
    Result: req.Tools NEVER mutates mid-session (warm prompt cache preserved)

  Promote mode (zero proxy indirection)
    Model ──▶ ToolSearch("github pr") ──▶ injects matched schema into req.Tools
    Model ──▶ mcp__github__list_prs(args) directly on next turn
```

- **Unified 3-state control**: Every built-in and MCP tool shares the same switch (`● direct` ⇄ `◐ deferred` ⇄ `○ off`). Pin one frequently used MCP tool as `★ direct` even when everything else is deferred, or flip `Tool loading` to `direct` when you want all enabled tools upfront.
- **Cache-boundary locking**: Changes made in `/tools` mid-session persist immediately and show a `*` pending marker, taking effect at the next natural cache boundary (`/compact`, physical `/model` switch, `/clear`, or a new session).

## Two focused panels: `/tools` and `/mcp`

Tool policy and server connections are two different jobs, so San separates them into clean, fixed-height terminal panels:

### `/tools` — unified tool switches & loading policy

```text
╭──────────────────────────────────────────────────────────────────────────────────────╮
│  ⚒ Tools   Loading: auto (MCP direct) · ToolCall proxy · Code Mode on                │
│                                                                                      │
│    TOOLS      POLICY                                                                 │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│                                                                                      │
│  ▎ Tool loading                                                            ‹ auto ›  │
│      ↳ MCP tools limit                                                   15 tools    │
│      ↳ MCP context limit                                              5% (~10.0k)    │
│    ToolSearch                                                  proxy (+ ToolCall)    │
│    ToolScript (Code Mode)                                                      on    │
│                                                                                      │
│  ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄  │
│    Defer optional built-ins (WebSearch, WebFetch, Peer, GenerateImage) and           │
│    auto-defer MCP tools above the limits below.                                      │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│  ↑/↓ navigate · ←/→ or Enter adjust · Tab Tools · Esc close                          │
╰──────────────────────────────────────────────────────────────────────────────────────╯
```

### `/mcp` — search, add, connect, and drill into any server

`/mcp` (`Servers` | `Add`) lets you filter configured servers, add new `stdio` / `http` / `sse` servers directly from the TUI (with paste support and workspace-trust checks), reconnect or cancel in-flight connections, and press `Enter` on any server to drill into every capability it exposes:

```text
╭──────────────────────────────────────────────────────────────────────────────────────╮
│  ⬡ MCP Servers  ›  demo                                                              │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│                                                                                      │
│    ● connected  ·  project  ·  stdio · python3 /tmp/demo-sep2640/mock_mcp.py         │
│                                                                                      │
│    TOOLS (1)                                                                         │
│  ▎   ● ping                                                           direct · ~80   │
│    SKILLS (1)                                                                        │
│      ◆ deploy-check                                    /demo:deploy-check · 1 file   │
│    PROMPTS (1)                                                                       │
│      ⌘ check-release                             /mcp__demo__check-release · 1 arg   │
│    RESOURCES (1)                                                                     │
│      ◇ checklist.md                text/markdown · skill://demo/deploy-check/refe…   │
│                                                                                      │
│  ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄  │
│    Tools · ping  (direct · ~80)                                                      │
│    Ping the demo MCP server and return a timestamped pong response.                  │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│  ↑/↓ browse · Ctrl+R reconnect · Ctrl+D disconnect · Ctrl+X remove · ←/Esc back      │
╰──────────────────────────────────────────────────────────────────────────────────────╯
```

## Verified skills over MCP (SEP-2640)

Tools alone don't capture team playbooks. San supports **SEP-2640 (Skills over MCP)** so servers advertising `io.modelcontextprotocol/skills` can ship reusable skills alongside their tools—without trusting remote payloads blindly:

```text
  MCP handshake ──▶ skills/list ──▶ ScopeMCP entry in ProviderSkillsDirectory reminder
                                    (lowest priority: local user/project skills always win)
                                               │
  On invocation (/<server>:<skill>) ───────────▼
    skills/get & ReadMcpResource ──▶ verify byte size & SHA-256 (fail-closed, 2 MiB cap)
                                 ──▶ deliver verified instructions to the model
```

Remote skills appear in `/skills` so you can enable or disable them persistently across reconnects, and static system prompts never change when servers connect or disconnect.

## Debug servers straight from the terminal

When building or troubleshooting an MCP server, you don't even have to open an interactive session:

```bash
# Inspect live tools, token estimates, SEP-2640 skills, and prompts
san mcp tools
san mcp tools demo --schema

# Invoke one tool directly from your shell
san mcp call toolbox calc '{"expr":"(12+8)*3"}'
```

## What comes next: multi-tool orchestration

Deferred loading eliminates schema bloat before turn 1. For workflows that chain dozens of calls or filter huge JSON payloads without flooding the model context, continue to [ToolScript (Code Mode): run multi-tool workflows in a Wasm sandbox](toolscript-code-mode.md)—or read the complete [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md).
