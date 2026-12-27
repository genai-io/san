# MCP Evolution: Context-Efficient Discovery, Isolation, Code Mode & Protocol Parity

> Status: Active — P0 implemented; P1–P3 planned
> Scope: `san` (`internal/mcp`, `internal/runtime`, `internal/subagent`, `internal/tool`, `internal/skill`, `internal/setting`, `internal/app/{tui,acp,cli}`, `cmd/san`) and reusable primitives in `genai-io/sdk-go`

## Problem & Goals

San's current MCP stack (`internal/mcp`) has solid transport, worktree-scoped config, workspace trust, live reload, and ref-counted subagent connections, but still follows the **1.0 eager-dump model**:

1. **Static Schema Bloat**: `ServerSet.ToolSchemas()` + `mcp.ReconcileTools()` injects every tool schema from every connected MCP server directly into `core.Tools` → `req.Tools`. Five to ten servers easily consume 30k–55k tokens before the user types a prompt.
2. **Prompt Cache Fragility**: Per `docs/concepts/context-management.md`, Anthropic caches prefixes in `tools → system → messages` order. Mutating `req.Tools` mid-session (e.g. via hot connect, `list_changed`, or naive tool-injection search) invalidates the entire cached prefix.
3. **Subagent MCP Coupling**: `internal/subagent/tools.go` (`workerSchemas`) and `internal/subagent/executor.go` intersect worker tools against `parentCeiling()` (built from the parent's exposed `ToolSchemas()`). Hiding or deferring a heavy MCP server on the main agent currently prevents subagents from using it.
4. **Intermediate Result Bloat**: `internal/runtime/tool_output.go` truncates at `100_000` bytes (~25k–30k tokens), which is permissive for noisy MCP JSON payloads; multi-step loops still bounce every intermediate payload through the model context.
5. **Protocol Parity Gaps**: MCP `resources` and `prompts` are only counted (`ResourceCount`, `PromptCount`), not readable; Skills over MCP (SEP-2640) and client capability negotiation (`_meta`) are not yet wired.

### Architectural Invariants

- **Provider-agnostic baseline**: San runs on OpenAI, Anthropic, Gemini, Copilot, and custom endpoints via `sdk-go`. Core context savings must work across all providers, with optional vendor-native acceleration (e.g. Anthropic `defer_loading`) inside `sdk-go`.
- **Cache-prefix stability**: Discovering or invoking deferred MCP tools must not mutate `req.Tools` mid-session unless the user explicitly changes server/tool configuration.
- **Canonical permission & hook identity**: Every MCP invocation—whether direct, via `McpCall` proxy, or inside Code Mode—must authorize, hook (`PreToolUse`/`PostToolUse`), judge, and audit under its canonical name `mcp__<server>__<tool>` and real arguments.
- **`san` vs `sdk-go` boundary**: Reusable agent/protocol primitives (wire `defer_loading`, `_meta` negotiation, generic sandbox runner / programmatic tool bridge) belong in `sdk-go`; San owns config, policy, permission gate, hooks, subagent isolation, and TUI/ACP/Inspector UX.
- **Layer compliance (`docs/operations/dependency-rules.md`)**: `internal/core` stays dependency-light; `internal/mcp` remains a `feature` package; cross-feature wiring stays in `internal/runtime` and `internal/app/*`.

---

## Roadmap & Priorities

| Phase | Theme | Solves | Primary Owners |
| --- | --- | --- | --- |
| **P0** | Deferred MCP (`McpSearch` + `McpCall`) + Config Exposure/Filtering + Token Observability | Static schema bloat (85–95% reduction) with 100% cache-stable `req.Tools` | `internal/mcp`, `internal/tool`, `internal/runtime`, `internal/app/{tui,acp}`, `sdk-go` (optional native `defer_loading`) |
| **P1** | Subagent MCP Isolation + Lazy Connect + MCP Output Policy Tuning | Heavy MCPs isolated to subagents; single-call JSON bloat | `internal/subagent`, `internal/mcp`, `internal/runtime` |
| **P2** | Code Mode (Sandboxed JS Orchestration) | Dynamic intermediate result bloat + multi-step round-trips | `sdk-go` (sandbox primitive), `internal/mcp`, `internal/runtime`, `internal/tool` |
| **P3** | Protocol Parity: Skills over MCP, Resources/Prompts, `_meta` Negotiation, `san mcp call` CLI | Ecosystem parity, dynamic catalog sync, CLI ergonomics | `sdk-go`, `internal/mcp`, `internal/skill`, `cmd/san` |

---

## P0 — Unified Deferred Tools (`ToolSearch` + `CallTool`), Zero-Schema-Change Policy & Observability

### 1. Core Mechanism: Unified Cache-Stable Deferred Discovery (Built-in + MCP)

Built-in and MCP tools share one three-state model (`● direct` / `◐ deferred` / `○ off`), evaluated once at session cold start and locked for the session:

- **`direct` tools**: Registered directly into `req.Tools` (`Read`, `Bash`, direct or `★ direct` pinned MCP tools).
- **`deferred` tools**: Kept out of `req.Tools`, served through two fixed, cache-stable tools in `internal/tool/deferred.go`:
  - **`ToolSearch`** (read-only, auto-allowed): Searches all deferred tools (built-in and MCP) via BM25 + prefix/regex ranking (`query`, optional `server` supporting `"built-in"` or an MCP server name) or exact `select: [...]` lookup, returning full JSON input schemas in `tool_result`.
  - **`CallTool`** (proxy executor): Invokes any deferred built-in or MCP tool by name (`tool`, `arguments`) after JSON Schema validation. `internal/tool/gate.go` unwraps `CallTool` into the canonical target tool name and arguments before `PreToolUse`, `PermissionPolicy`, `Judge`, approval cards, and `PostToolUse`.
- **Bare-Name Directory Reminder (`reminder.ProviderDeferredTools`)**:
  - Lists deferred built-in tools (`- built-in: Cron, GenerateImage`) and deferred MCP servers (`- github: create_issue, get_pr`) via `reminder.Queue` without touching `tools + system` cache prefixes (>200 tools auto-collapses to server counts).
- **Cold-Start Locking**:
  - MCP `auto` thresholds (`autoDeferTools` OR `autoDeferPercent`) and `deferredTools` overrides lock once before turn 1 and never auto-flip mid-session. Edits before turn 1 apply immediately; edits after turn 1 save to `settings.json` with `Saved · applies on next session`.

### 2. Zero-Pollution Configuration (`mcp.json` Untouched; Policy in `settings.json`)

Standard `mcp.json` stays 100% pure standard. All loading policy lives in `settings.json`:

```json
{
  "disabledTools": { "mcp__github__delete_repo": true },
  "deferredTools": {
    "Cron": true,
    "GenerateImage": true,
    "mcp__codegraph__codegraph_explore": false
  },
  "mcp": {
    "toolLoading": "auto",
    "autoDeferTools": 15,
    "autoDeferPercent": 5
  }
}
```

- `deferredTools` is tri-state per tool: absent = default policy (`direct` for built-in; follows `mcp.toolLoading` for MCP), `true` = explicitly `deferred`, `false` = explicitly `★ direct` (pinned).

### 3. Unified `/tools` ⇄ `/mcp` Two-Tab Panel & `/context` Observability

- **Tab 1 (`Tools`)**: Unified built-in + MCP list with `● direct` / `◐ deferred` / `○ off` glyphs, per-tool calibrated schema token counts (`core.EstimateToolSchemaTokens`), `Enter` toggle on/off, `←`/`→` (or `Ctrl+P`) toggle direct/deferred.
- **Tab 2 (`MCP`)**: MCP Servers list on top; divider + progressive-disclosure policy below (`Tool loading` always visible; indented `↳ Above tools` and `↳ Above context` expand only when `auto`).
- **`/context` (`chat.ContextUsageView`)**: Displays `◌ Deferred tools   N tools · 0 in prompt (~X.Xk saved)` below `Free space`.

---

## P1 — Subagent MCP Isolation, Lazy Connect & MCP Output Policy

### 1. Decouple Subagent Authorization Ceiling from Parent Prompt Exposure

Current bottleneck:
- `internal/app/tui/host_agent.go` passes `h.runtime.ParentToolSource(h.session, h.promptParams().ToolSchemas())` as `parentCeiling`.
- `internal/subagent/tools.go` intersects worker schemas against `parentCeiling`, and `internal/subagent/executor.go` refuses to connect any `config.McpServers` not present in `rc.ceiling`.

Design:
- Split `parentCeiling` into two distinct concepts:
  - **Authorized tool ceiling**: Tools permitted by workspace trust, `disabledTools`, and parent permission policy (includes `deferred` and `subagent-only` MCP tools!).
  - **Parent prompt exposure**: Tools materialized in the parent's `req.Tools`.
- Support subagent-only / lazy servers in `settings.json` (e.g. `mcp.subagentOnlyServers` / `mcp.lazyConnectServers`, keeping `mcp.json` pure standard):
  - Never auto-connected at main session startup; never consumes main session context.
  - When a subagent declares `mcp-servers: [playwright]` (or `allow-tools: [mcp__playwright__*]`), `executor.go` connects it on demand via existing ref-counted `mcp.ConnectServers`, exposes those tools directly (or deferred if huge) inside the isolated worker, and releases/disconnects when the worker finishes.

### 2. Lazy Connect for Deferred Servers

- Servers marked lazy in `settings.json` (or optionally deferred stdio servers with cached metadata):
  - Skip spawning subprocesses at `ConnectAll` startup, cutting startup latency and idle memory.
  - Connect on first `MCPSearch` targeting that server or first `MCPCall`, or persist last-known tool metadata cache under `.san/` (invalidated on config hash change) so `MCPSearch` works even before process spawn.

### 3. Tighten `ToolOutputPolicy` for MCP Payloads

- In `internal/runtime/tool_output.go`, differentiate MCP tools from shell/file reads:
  - Lower `overflowThreshold` for `mcp__*` (and `McpCall`) from `100_000` bytes to ~`24_000`–`30_000` bytes (configurable), keeping a compact preview (~`6_000` bytes) + persisted file path (`PersistToolResult`).
  - For JSON MCP outputs, include a lightweight structural summary (top-level keys / array length / sample item) in the preview so the model can use targeted `Read` or `jq` instead of pulling the whole file.

---

## P2 — Code Mode (Sandboxed JS Orchestration for MCP)

### 1. Goal & Architecture

Solve **both** static schema bloat and dynamic intermediate-result bloat in multi-step workflows (e.g. fetch 50 PRs → filter by label → fetch diffs → return 10-line summary) while keeping `req.Tools` 100% cache-stable.

- **Single Model Tool (`CodeMode` / `McpEval`)**:
  - Exposes a single code-execution tool with a fixed ~500–1,000 token schema.
  - Inside the sandbox, MCP tools are exposed as async JS functions under a typed namespace:
    - `await tools.search(query)` — discover deferred/codemode tool signatures on the fly.
    - `await tools.call("server", "tool", args)` and convenience proxy `await tools.<server>.<tool>(args)` (mapped to `mcp__<server>__<tool>`).
    - `Promise.all(...)` supported for concurrent read-only fan-out (with bounded concurrency).
  - Script `return` value (or captured `console.log`) is serialized and passed through `ToolOutputPolicy` back to the LLM.

### 2. Runtime Selection (Go Single-Binary Friendly)

Evaluate two zero-external-dependency options for `sdk-go`:
1. **`wazero` + QuickJS WASM**: True Wasm memory/CPU isolation, modern ES2023 + `async/await` + `Promise.all`, deterministic instruction/memory/timeout limits, no CGO, cross-platform, ~1–2MB embedded artifact. (Preferred for security & modern JS parity with Pi 1.0.)
2. **`dop251/goja`**: Pure Go, tiny footprint, easy Go host bindings, but limited modern `async/await` ergonomics (requires event-loop glue).

### 3. Security & Policy Integration (San Layer)

- **Zero host capabilities inside JS**: No filesystem, no network, no env vars, no `eval` escape — the *only* I/O boundary is the injected `tools.*` host bridge.
- **Per-call Permission & Hook Enforcement**: Every `tools.<server>.<tool>(args)` call crossing the JS→Go bridge runs through San's exact `PermissionGate` (`mcp__<server>__<tool>`), `PreToolUse`/`PostToolUse` hooks, Autopilot Judge, cancellation `ctx`, and per-run call-count / wall-clock budget (e.g. max 30s, max 50 tool calls per script).
- **Policy Config (`settings.json`)**: `mcp.toolLoading: "codemode"` (keeping `mcp.json` standard), selectable in `/settings` → `MCP` tab and `/tools` → `MCP` tab.
- **`sdk-go` Split**: Sandbox runtime, host-bridge interface, timeout/memory limits, and `async` dispatch live in `sdk-go/pkg/agent/codemode`; San supplies the permission-gated MCP bridge and TUI/Inspector rendering (showing both the script and nested MCP sub-calls).

---

## P3 — Protocol Parity & Ecosystem Alignment

1. **Skills over MCP (SEP-2640 / `io.modelcontextprotocol/skills`)**
   - Add an MCP skill source in `sdk-go` / `internal/mcp` and wire it into `internal/skill/Registry` (composed at the host layer to respect `dependency-rules.md`).
   - MCP-provided skills participate in San's existing lazy-loading metadata reminder and `Skill` tool without duplicating local `.san/skills` infrastructure, gated by workspace trust.
2. **MCP Resources & Prompts (Shipped in #1012)**
   - Already implemented via host-level `ListMcpResources`/`ReadMcpResource` tools and `/mcp__<server>__<prompt>` slash commands; follow-up is optional deferral of resource tools under large catalogs if needed.
3. **Client Capability `_meta` Negotiation & Dynamic Catalog Sync**
   - In `sdk-go/pkg/agent/mcp`, allow attaching `_meta` flags (e.g. discovery / code-mode hints) on `tools/list` when configured.
   - Ensure `notifications/tools/list_changed` atomically refreshes the deferred search index and invalidates cached search schemas (solving the stale-index bug seen in early Claude Code builds) without mutating `req.Tools`.
4. **`san mcp` CLI Tool Discovery & Direct Call (`cmd/san/mcp.go`)**
   - Add `san mcp tools <server>` and `san mcp call <server> <tool> [json]` subcommands for human debugging and optional CLI-only / Bash-driven workflows.

---

## Verification & Rollout Strategy

- **P0**: Unit tests for catalog indexing/ranking, `EstimateToolSchemaTokens` accuracy calibration against representative MCP schemas, OR-threshold auto-defer (`autoDeferTools` / `autoDeferPercent`), `pinnedTools` handling, `MCPCall` schema validation & permission/hook unwrapping under `mcp__<server>__<tool>`, prompt-cache prefix invariance test (`req.Tools` identical before & after `MCPSearch`/`MCPCall`), and TUI/ACP parity tests.
- **P1**: Subagent isolation test (parent has 0 direct Playwright schemas; worker connects & runs Playwright and disconnects cleanly on exit), plus MCP `ToolOutputPolicy` threshold & JSON preview tests.
- **P2**: Sandbox escape / timeout / memory / call-limit tests, per-call permission rejection inside JS script, `Promise.all` concurrency & cancellation propagation tests.
- **P3**: Integration tests with `modelcontextprotocol/go-sdk` test server covering `list_changed` deferred index refresh, resources/prompts read, and Skills over MCP lazy loading.
