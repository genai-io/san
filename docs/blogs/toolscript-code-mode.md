# Stop using the LLM as a JSON pipe: why we built ToolScript

[简体中文](toolscript-code-mode.zh.md) · Part 1: [Tool scaling is a prefix-stability problem](tool-loading-and-mcp.md)

After deferred tool loading trimmed thousands of unused schema tokens out of San's startup requests, we expected multi-tool MCP workflows to feel cheap and snappy.

Instead, looking at real session traces revealed a second, quieter tax. It wasn't the tool *definitions* filling the context window anymore—it was the **intermediate tool results**.

Ask an agent something ordinary: *"Look through our 20 open PRs, find the ones idle for more than 24 hours whose CI failed, mark their linked Linear issues as blocked, and give me a two-line summary."*

In a classic one-call-at-a-time loop, the model becomes a human-speed JSON pipe between APIs:

```text
Classic single-step loop
  Turn 1: list_prs          ──▶  42 KB raw PR JSON enters context
  Turn 2: 6× get_checks     ──▶  18 KB CI logs enter context
  Turn 3: 2× update_issue   ──▶   4 KB responses
  Turn 4: final summary
  Result: 4 LLM round-trips · ~64 KB of transient payloads carried in context

Sandboxed orchestration (ToolScript)
  Turn 1: 1 async JS script ──▶  60 KB filtered and joined INSIDE Wasm
                            ──▶  only 2 matching rows (380 bytes) enter context
  Turn 2: final summary
  Result: 2 LLM round-trips · ~99% less intermediate noise
```

Filtering an array by timestamp, fanning out six parallel status lookups, and extracting a regex match (`SAN-\d+`) is trivial deterministic computation. Pushing 60 KB of raw JSON through a frontier reasoning model just to run `.filter()` is using the most expensive compute layer for the cheapest job.

## Why `Bash` couldn't be the orchestration layer

The first question we asked ourselves was obvious: *San already ships `Bash`—why introduce another execution tool instead of letting the model write a quick Python or `curl` script?*

Three structural walls ruled `Bash` out:

- **Shell scripts cannot talk to San's connected MCP servers.** Re-implementing OAuth headers, stdio transports, or session handshakes inside ad-hoc shell scripts defeats the entire point of MCP.
- **Shell scripts erase per-tool governance.** Wrapping twenty mixed read/write calls inside one shell command collapses them into a single opaque approval, bypassing San's per-tool permission rules and hooks.
- **Shell scripts carry far too much host authority.** Joining two JSON arrays shouldn't require raw access to the host filesystem, environment variables, and sockets.

What we needed wasn't a stronger shell. We needed the opposite: a **zero-privilege computation layer** whose *only* way to affect the outside world is calling back into San's own tool registry.

## Why Wasm + QuickJS-NG—and why only three host bindings

Once we framed the problem as "pure deterministic glue in front of San's existing tool registry," the runtime choices fell into place naturally.

We embedded **QuickJS-NG** inside **`wazero`** (a pure-Go WebAssembly runtime). That decision bought us two things immediately: hard memory/FS/network isolation by default, and **zero CGO or external runtime dependencies**. `san` stays a single static binary on macOS, Linux, and Windows—users don't need Node.js, Python, or Docker installed for Code Mode to work.

Inside the sandbox, ES2023 async JavaScript sees exactly **three** host primitives: `tools.search(query?)`, `await tools.call(name, args)`, and `console.log(...)`. Because `tools.call` dispatches through San's unified registry rather than an MCP-only client, one script can freely combine **MCP tools and built-in tools** (`Read`, `Edit`, `Bash`, …), with `Promise.all(...)` fanning out across real Go goroutines and JSON outputs auto-parsed before script code touches them.

## Two walls, zero permission bypass

Letting an LLM write orchestration code only stays safe if the sandbox can never become a backdoor around your approval rules. `ToolScript` separates computation from authority with two independent walls:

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

The Wasm wall bounds compute and memory (`60s` wall clock, `30` calls, `8` concurrent, `32 MiB` memory, `512 KiB` stack, `16 KiB` logs, `24 KB` output cap). The host wall ensures that calling a mutating Linear tool, `Edit`, or `Bash` from inside a script triggers the exact same permission prompt and hooks as calling it directly.

## What this trade-off costs—and why it ships opt-in

Code Mode isn't universally better than direct tool calls. For exploratory debugging—reading one file, thinking about what you saw, then deciding what to edit—normal step-by-step calls are simpler and let the model adapt after every observation. Writing a script also adds an extra tool schema to `req.Tools` and introduces a tiny compilation/parse surface when a single direct tool call would have done the job.

That's why `ToolScript` ships **off by default**. Everyday editing stays minimal; when your work leans heavily on batch MCP queries, multi-file reduction, or parallel fan-out, turning it on lets the model stop shuffling raw JSON and return straight to reasoning.

**The principle we built around:** LLMs should decide *what* to orchestrate, not act as a JSON pipe between two APIs.

---

For the sandbox API, exact resource guardrails, and configuration details, see the [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md).
