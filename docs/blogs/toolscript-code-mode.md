# ToolScript (Code Mode): run multi-tool workflows in a Wasm sandbox

[简体中文](toolscript-code-mode.zh.md) · Previous in series: [Deferred tool loading & MCP](tool-loading-and-mcp.md)

Deferred tool loading keeps unused schemas out of your prompt. But once a task starts calling tools in earnest, a second kind of context bloat takes over: **intermediate result bloat**.

Imagine asking an agent: *"Check our 20 open pull requests, find the ones untouched for 24 hours whose CI failed, mark their linked Linear issues as blocked, and give me a short summary."*

In a normal tool loop, every single intermediate payload flows straight through the model's context window:

```text
Traditional multi-turn tool loop
  Turn 1: mcp__github__list_prs        ──▶  42 KB JSON into model context
  Turn 2: 6× mcp__github__get_checks   ──▶  18 KB CI payloads into model context
  Turn 3: 2× mcp__linear__update_issue ──▶  4 KB responses
  Turn 4: final summary
  Total: 4 LLM round-trips · ~64 KB of noisy intermediate data billed & carried forward

With ToolScript (Code Mode)
  Turn 1: 1 async JS script in Wasm    ──▶  42 KB + 18 KB filtered INSIDE sandbox
                                       ──▶  only 2 compact rows (380 bytes) returned to model
  Turn 2: final summary
  Total: 2 LLM round-trips · ~99% less intermediate context noise
```

**`ToolScript`** is San's opt-in **Code Mode**—a pure-Go WebAssembly JavaScript sandbox (`wazero` + QuickJS-NG, zero CGO) that lets the model orchestrate **both MCP tools and built-in tools** (`Read`, `Edit`, `Bash`, …) in one turn while keeping raw intermediate data out of the conversation.

## Three primitives, zero host escapes

Inside the Wasm sandbox, ES2023 async JavaScript runs with **no host filesystem, no environment variables, and no raw sockets**. Scripts can only interact with the world through three host bindings:

| Binding | What it does |
| --- | --- |
| `tools.search(query?)` | Search available MCP and built-in tool schemas (compact names & parameter shapes). |
| `await tools.call(name, args)` | Invoke any enabled MCP or built-in tool. JSON string responses auto-parse; `Promise.all(...)` fans out concurrently across Go goroutines. |
| `console.log(...)` | Write short diagnostic lines into a bounded `16 KiB` log buffer returned alongside the final value. |

Here is that entire PR-triage workflow in one `ToolScript` call:

```js
// Raw PR and CI payloads stay inside Wasm; only the 2 failing rows reach the model.
const prs = await tools.call("mcp__github__list_prs", {
  repo: "genai-io/san", state: "open", per_page: 20
});
const stale = prs.filter(p => Date.now() - Date.parse(p.updated_at) > 86400e3);
const checks = await Promise.all(
  stale.map(p => tools.call("mcp__github__get_checks", { repo: "genai-io/san", pr: p.number }))
);
const failed = stale.filter((_, i) => checks[i].conclusion === "failure");
for (const p of failed) {
  const issueId = p.title.match(/SAN-\d+/)?.[0];
  if (issueId) {
    // Each write still hits San's PermissionGate and hooks before executing.
    await tools.call("mcp__linear__update_issue", { id: issueId, state: "blocked" });
  }
}
return failed.map(p => ({ pr: p.number, title: p.title, author: p.user.login }));
```

It works identically for local built-in tools too—for instance, reading five files concurrently with `Promise.all`, counting lines and extracting headers in JS, and returning a compact JSON summary without dumping five full files into context.

## Security by construction: sandboxed code, real permission gates

Running model-generated code should never mean bypassing your security boundary. `ToolScript` enforces two independent layers:

```text
  ┌────────────────────────────────────────────┐
  │   QuickJS-NG inside wazero Wasm Sandbox    │
  │   ✗ no filesystem  ✗ no env  ✗ no network  │
  │   (32 MiB mem · 512 KiB stack · 60s cap)   │
  └─────────────────────┬──────────────────────┘
                        │  tools.call(name, args)
                        ▼
  ┌────────────────────────────────────────────┐
  │        San Host Tool Orchestrator          │
  │   1. Block recursion (no ToolScript/Call)  │
  │   2. Run PreToolUse hooks                  │
  │   3. Enforce PermissionGate (ask/deny/allow)│
  │   4. Execute tool (MCP or built-in)        │
  │   5. Run PostToolUse hooks + 24 KB cap     │
  └────────────────────────────────────────────┘
```

- **No silent privilege escalation**: Calling `Bash`, `Edit`, or a mutating MCP tool from inside `ToolScript` triggers the exact same permission prompt and hook rules as calling it directly.
- **Hard resource guardrails**: `60s` wall-clock timeout, `30` tool calls max, `8` concurrent calls, `32 MiB` Wasm memory, `512 KiB` JS stack, `16 KiB` log buffer, and `24 KB` output protection via `ToolOutputPolicy`.
- **Live TUI visibility**: While a script runs, San streams nested child calls live in an orchestration card and folds the completed script down to a clean 1-line summary once finished.

## Opt in with two keystrokes

`ToolScript` ships **off** by default so minimal sessions carry zero extra schema overhead. Turn it on anytime:

1. Open **`/tools`** and press **`Tab`** to switch to **`Policy`**.
2. Select **`ToolScript (Code Mode)`** and press **`Enter`** or **`→`** to flip it **`on`**.

Or persist it in `~/.san/settings.json`:

```json
{
  "disabledTools": {
    "ToolScript": false
  }
}
```

For full configuration details and interaction with `ToolSearch` and MCP limits, read the [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md).
