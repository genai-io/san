# Stop Using the LLM as a JSON Pipe

[简体中文](toolscript-code-mode.zh.md) · Part 1: [Tool Scaling Is a Cache Problem](tool-loading-and-mcp.md)

Solving schema bloat makes turn 1 cheap. Yet as soon as a coding agent starts running real multi-step MCP workflows, a second, quieter tax takes over the context window.

It isn't tool *definitions* anymore—it's **intermediate tool results**.

Consider a routine engineering request: *"Look through our 20 open PRs, find the ones idle for more than 24 hours whose CI failed, mark their linked Linear issues as blocked, and give me a two-line summary."*

In a classic one-call-at-a-time agent loop, the LLM ends up acting as a slow, expensive JSON pipe between APIs:

```text
Classic single-step tool loop
  Turn 1: list_prs          ──▶  42 KB raw PR JSON enters context
  Turn 2: 6× get_checks     ──▶  18 KB CI logs enter context
  Turn 3: 2× update_issue   ──▶   4 KB responses
  Turn 4: final summary
  Cost: 4 LLM round-trips · ~64 KB of transient payloads carried and re-billed in context

Sandboxed orchestration (Code Mode)
  Turn 1: 1 async JS script ──▶  60 KB filtered and joined INSIDE sandbox
                            ──▶  only 2 matching rows (380 bytes) enter context
  Turn 2: final summary
  Cost: 2 LLM round-trips · ~99% less intermediate noise
```

Filtering an array by timestamp, fanning out six parallel status lookups, and matching a regex (`SAN-\d+`) is trivial deterministic computation. Pushing 60 KB of raw JSON through a frontier reasoning model just to execute `.filter()` uses the most expensive compute layer in the stack for the cheapest job.

## Why a shell tool isn't the right orchestration layer

Every coding agent already has a shell (`Bash` or `PowerShell`), so the obvious question is: *why not just let the model write a quick Python or `curl` script?*

Three structural walls make a general shell the wrong primitive for tool orchestration:

- **Shell scripts cannot talk to connected MCP servers.** Re-implementing OAuth headers, stdio transports, or session handshakes inside ad-hoc shell scripts defeats the point of MCP.
- **Shell scripts erase per-tool governance.** Wrapping twenty mixed read/write calls into one shell command collapses them into a single opaque approval, bypassing per-tool permission rules and lifecycle hooks.
- **Shell scripts carry far too much host authority.** Joining two JSON arrays shouldn't require raw access to the host filesystem, environment variables, and sockets.

What coding agents actually need isn't a stronger shell—it's the opposite: a **zero-privilege computation layer** whose *only* way to affect the outside world is calling back through the agent's own tool registry.

## How the ecosystem is converging on Code Mode

The idea of letting agents write tiny orchestration scripts instead of chattering raw JSON across turns—widely called **Code Mode**—has been converging from multiple directions:

- **Cloudflare** popularized *Code Mode for MCP*, showing how turning large API surfaces into `search()` + `execute()` inside an isolated JS runtime compresses thousands of endpoints into ~1,000 tokens and keeps intermediate data out of context.
- **Anthropic** introduced *Programmatic Tool Calling* and *Code Execution with MCP*, letting Claude execute orchestration code in a sandboxed container so noisy payloads are filtered before reaching the model.
- **Pi** brought a lightweight QuickJS *Codemode* directly into a local coding agent, keeping context overhead minimal without a cloud container.
- Meanwhile, general-purpose CLI agents like **Codex CLI** and **OpenCode** still rely mostly on local shell tools (`Bash`) when scripting across steps—which works well for local files, but can't share connected MCP sessions or enforce per-tool approval gates on every inner call.

## How we built it in San: `ToolScript`

When we hit this bottleneck in **[San](../../README.md)**—our terminal-native, multi-provider coding agent—we added **`ToolScript`**, San's opt-in Code Mode.

Once we framed the requirement as *"pure deterministic glue sitting in front of San's existing tool registry,"* the runtime design fell into place naturally.

We embedded **QuickJS-NG** inside **`wazero`**, a pure-Go WebAssembly runtime. That single choice gave us two properties we refused to compromise on: hard memory, filesystem, and network isolation by default, and **zero CGO or external runtime dependencies**. `san` remains a single static binary across macOS, Linux, and Windows—no Node.js, Python, or Docker daemon required.

Inside the sandbox, ES2023 async JavaScript sees exactly **three** host primitives: `tools.search(query?)`, `await tools.call(name, args)`, and `console.log(...)`. Because `tools.call` routes back through San's unified tool registry rather than an MCP-only side channel, one script can freely combine **MCP tools and built-in tools** (`Read`, `Edit`, `Bash`, …), with `Promise.all(...)` fanning out across real Go goroutines and JSON string responses auto-parsed before script code touches them.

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

The Wasm wall bounds compute and memory (`60s` timeout, `30` calls, `8` concurrent, `32 MiB` memory, `512 KiB` stack, `16 KiB` logs, `24 KB` output cap). The host wall ensures that calling a mutating Linear tool, `Edit`, or `Bash` from inside a script triggers the exact same permission prompt and hooks as calling it directly.

## What this trade-off costs—and why it ships opt-in

Code Mode isn't universally better than direct tool calls. For exploratory debugging—reading one file, thinking about what you saw, then deciding what to edit next—normal step-by-step calls are simpler and let the model adapt after every observation. Exposing an orchestration tool also adds one more schema to `req.Tools`, and writing a script for a single trivial lookup is unnecessary ceremony.

That's why `ToolScript` ships **off by default** in San. Everyday editing stays minimal; when a workflow leans heavily on batch MCP queries, multi-file reduction, or parallel fan-out, opting in lets the model stop shuffling raw JSON and go straight back to reasoning.

**The takeaway:** LLMs should decide *what* to orchestrate, not act as a JSON pipe between two APIs.

## References

- Cloudflare — [Code Mode: the better way to use MCP](https://blog.cloudflare.com/code-mode/) & [Code Mode: give agents an entire API in 1,000 tokens](https://blog.cloudflare.com/code-mode-mcp/)
- Anthropic — [Code execution with MCP for efficient agents](https://www.anthropic.com/news/code-execution-with-mcp) & [Introducing advanced tool use](https://www.anthropic.com/news/advanced-tool-use)
- Pi — [badlogic/pi-mono](https://github.com/badlogic/pi-mono)
- OpenAI Codex CLI — [openai/codex](https://github.com/openai/codex) · OpenCode — [anomalyco/opencode](https://github.com/anomalyco/opencode)
- San — [Tool loading, ToolScript, and MCP reference](../features/tool-loading-and-mcp.md) · Part 1: [Tool Scaling Is a Cache Problem](tool-loading-and-mcp.md)
