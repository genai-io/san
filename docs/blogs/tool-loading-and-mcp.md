# Tools that stay out of your context until you need them

[简体中文](tool-loading-and-mcp.zh.md)

Connect three or four MCP servers to a coding agent and something quietly breaks before you type your first prompt: 40 to 80 tool schemas land in `req.Tools`, burning ten to twenty thousand tokens on every single turn—even when the task only needs `Read`, `Edit`, and `Bash`. Worse, if a server connects late or schemas shift mid-conversation, the provider's prompt cache is invalidated and every cached turn has to be re-billed from scratch.

San's tool and MCP architecture solves this without tying you to any single model vendor or forcing you to rewrite `mcp.json`.

## Start minimal, disclose progressively

At startup, San ships a compact 7-tool core directly in `req.Tools` (`Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, `Subagent`). Optional built-ins (`WebFetch`, `WebSearch`, `Peer`, `GenerateImage`) start **deferred**—contributing `0` schema tokens until needed—and MCP servers default to `auto` loading (direct when small, automatically deferred once enabled MCP tools cross `15` tools or `5%` of the context window).

Deferred tools don't vanish. San advertises their bare names in a compact reminder and exposes **`ToolSearch`**:

- **Proxy mode (`proxy (+ ToolCall)`, default)**: `ToolSearch` returns the matched schema and `ToolCall` executes it, keeping `req.Tools` byte-for-byte stable across turns so prompt caches stay warm across every provider.
- **Promote mode (`promote`)**: Switch `ToolSearch` to `promote` in `/tools` → `Policy` and matched schemas load straight into `req.Tools` while `ToolCall` stays off.
- **Per-tool control & pinning**: Every built-in and MCP tool shares one 3-state switch (`direct ⇄ deferred ⇄ off`) in `/tools`. Pin a hot MCP tool as `★ direct` even in deferred mode, or flip `Tool loading` to `direct` when you want everything upfront.

Policy changes made mid-session never yank the rug out from under a warm cache—San locks exposure until the next natural cache boundary (`/compact`, physical `/model` switch, `/clear`, or a new session).

## When one tool call isn't enough: `ToolScript` (Code Mode)

Deferred loading saves schema tokens, but multi-step workflows still suffer from **result bloat**: fetching 20 pull requests, checking CI on each one, and updating a tracker normally pushes dozens of kilobytes of intermediate JSON through the model across five separate turns.

Opt into **`ToolScript (Code Mode)`** in `/tools` → `Policy` and the model can write one short async JavaScript script that runs inside a pure-Go `wazero` + QuickJS WebAssembly sandbox (no filesystem, no host env, no raw sockets):

```js
const prs = await tools.call("mcp__github__list_prs", { repo: "genai-io/san", state: "open", per_page: 20 });
const stale = prs.filter(p => Date.now() - Date.parse(p.updated_at) > 86400e3);
const checks = await Promise.all(
  stale.map(p => tools.call("mcp__github__get_checks", { repo: "genai-io/san", pr: p.number }))
);
return stale
  .filter((_, i) => checks[i].conclusion === "failure")
  .map(p => ({ pr: p.number, title: p.title, author: p.user.login }));
```

All 40 KB of raw PR payloads stay inside the sandbox; the model only receives the two failing rows. Because `tools.call` dispatches through San's real tool registry, `ToolScript` works across **both MCP tools and built-in tools** (`Read`, `Edit`, `Bash`, …), and every single inner call still passes through San's `PermissionGate` and `PreToolUse` / `PostToolUse` hooks.

## Skills over MCP, verified before they touch the model

Tools are only half of an external integration—teams also want repeatable workflows attached to their servers. San implements **SEP-2640 (Skills over MCP)**: servers advertising `io.modelcontextprotocol/skills` automatically contribute remote skills (`<server>:<name>`) at the lowest priority via the skills directory reminder, so local skills always win and the static system prompt never shifts.

Every remote `SKILL.md` and referenced resource fetched via `ReadMcpResource` is verified fail-closed against its declared byte size and SHA-256 digest before the model sees a single byte.

## Two clean panels, plus CLI debugging

Managing tools and managing server connections are different jobs, so San separates them:

- **`/tools` (`Tools` | `Policy`)**: Filter and adjust any built-in or MCP tool (`direct ⇄ deferred ⇄ off`), or tune `Tool loading`, `ToolSearch`, and `ToolScript`.
- **`/mcp` (`Servers` | `Add`)**: Inspect connected servers, exposed tools/skills/prompts, token footprints, and errors; reconnect, disconnect, remove, or add a new `stdio` / `http` / `sse` server without leaving the terminal.
- **`san mcp tools` & `san mcp call`**: Inspect live schemas, token budgets, and invoke MCP tools straight from your shell when debugging a server.

For every setting, limit, and guardrail, read the [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md).
