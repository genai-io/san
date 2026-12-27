# From single tool calls to sandboxed orchestration: why San added ToolScript (Code Mode)

[简体中文](toolscript-code-mode.zh.md) · Previous in series: [Why we stopped loading every tool upfront](tool-loading-and-mcp.md)

Deferred loading solves **schema bloat** before turn 1. Once we started running real multi-step MCP workflows on top of it, a second bottleneck stood out immediately: **intermediate result bloat**.

Consider a routine engineering request: *"Inspect our 20 open pull requests, find the ones idle for 24 hours whose CI failed, mark their linked Linear issues as blocked, and give me a short summary."*

In a classic one-call-at-a-time agent loop, every raw API payload has to pass through the model's context window just so the model can filter a few fields and issue the next call:

```text
Classic single-step tool loop
  Turn 1: list_prs          ──▶  42 KB JSON enters model context
  Turn 2: 6× get_checks     ──▶  18 KB CI logs enter model context
  Turn 3: 2× update_issue   ──▶  4 KB responses
  Turn 4: final summary
  Cost: 4 LLM round-trips · ~64 KB of transient noise billed and retained in context

Sandboxed orchestration (ToolScript)
  Turn 1: 1 async JS script ──▶  42 KB + 18 KB filtered INSIDE Wasm sandbox
                            ──▶  only 2 compact rows (380 bytes) returned to model
  Turn 2: final summary
  Cost: 2 LLM round-trips · ~99% less intermediate context noise
```

The model doesn't need to *read* 60 KB of raw JSON to filter an array by timestamp and status—a 15-line loop does that deterministically, faster, and without polluting the conversation.

## Why `Bash` wasn't the right answer

An obvious question is: *"San already has `Bash`—why not just let the model write a Python or curl script?"*

Three reasons make `Bash` the wrong primitive for tool orchestration:

1. **No access to connected MCP servers.** Shell scripts can't invoke San's already-authenticated stdio/HTTP MCP sessions without rebuilding credentials and transport plumbing from scratch.
2. **Bypasses per-tool governance.** A shell script collapses twenty fine-grained tool calls (some read-only, some mutating) into one opaque command, defeating San's per-tool permission rules and hooks.
3. **Too much host privilege for pure orchestration.** Filtering JSON across two APIs shouldn't require raw host filesystem, environment, and network access.

What we actually needed was a **pure-computation glue layer** whose *only* side effects go back through San's existing tool registry and permission gate.

## Why pure-Go `wazero` + QuickJS-NG—and only three host primitives

When choosing the sandbox runtime, we optimized for zero operational friction and a tiny attack surface:

- **Zero CGO, zero external dependencies.** Embedding QuickJS-NG inside `wazero` (pure-Go WebAssembly) keeps `san` a single static binary across macOS, Linux, and Windows—no Node.js, Python, or container daemon required.
- **Tool-agnostic by construction.** Because the sandbox calls back into San's unified tool registry, `ToolScript` orchestrates **both MCP tools and built-in tools** (`Read`, `Edit`, `Bash`, …) in the same script—not just MCP.
- **Just three host bindings:** `tools.search(query?)`, `await tools.call(name, args)` (auto-parsing JSON and mapping `Promise.all` onto concurrent Go goroutines), and `console.log(...)`. Keeping the API minimal makes scripts predictable and easy for any model to write accurately.

## Our security & rollout strategy

Running model-generated orchestration code only works if the security model stays airtight:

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
  │   4. Execute real tool (MCP or built-in)   │
  │   5. Run PostToolUse hooks + 24 KB cap     │
  └────────────────────────────────────────────┘
```

- **Two independent boundaries.** Wasm isolates execution and caps resources (`60s` timeout, `30` calls, `8` concurrent, `32 MiB` memory, `512 KiB` stack, `16 KiB` logs, `24 KB` output cap). Every real effect crosses into San's host orchestrator, where `PermissionGate` and hooks apply identically to direct tool calls—`ToolScript` can never silently escalate privileges.
- **Opt-in by default.** Simple editing sessions shouldn't pay for an orchestration tool they don't need. `ToolScript` ships `off` by default and can be toggled on whenever a workflow involves batch MCP queries or multi-file data reduction.

---

For the sandbox API, exact resource limits, and configuration, see the [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md).
