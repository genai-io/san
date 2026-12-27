# MCP & Tool Evolution: Minimal Core, Unified Deferred Loading, Isolation & Code Mode

> Status: Active — P0 implemented in PR #1014 (`feat/deferred-tools-mcp`); P1–P3 planned; Feature Doc & Blog planned
> Scope: `san` (`internal/core`, `internal/setting`, `internal/mcp`, `internal/tool`, `internal/runtime`, `internal/subagent`, `internal/skill`, `internal/app/{tui,acp,cli}`, `cmd/san`) and reusable primitives in `genai-io/sdk-go`

## Problem & First-Principles Goals

Traditional 1.0 MCP integration eagerly injects every tool schema from every connected server into `req.Tools`, causing two compounding failures:

1. **Static Schema Bloat & Context Rot**: 5–10 MCP servers easily consume 30k–55k tokens before the user types a prompt (and large APIs like Cloudflare reach 1M+ tokens), diluting model attention and tool-selection accuracy.
2. **Dynamic Intermediate Result Bloat**: Single-step function calling bounces large JSON payloads and multi-step loops back through the model context.

### Architectural Invariants & Naming Discipline

Keep naming concise, orthogonal, and consistent across code, config, and UI:

- **Canonical deferred tools**: `ToolSearch` (discovery, read-only) + `CallTool` (proxy execution; intentionally avoids `ToolCall` colliding with wire-level `ai.ToolCall`).
- **Unified three-state tool model** (built-in and MCP share one mental model):
  - `● direct` (in `req.Tools`; MCP overrides pinned to direct render as `★ direct`)
  - `◐ deferred` (0 schema tokens in `req.Tools`; served via `ToolSearch`)
  - `○ off` (disabled; absent from both `req.Tools` and `ToolSearch`)
  - `◆ system` (managed infrastructure rows such as `ToolSearch`, visible only when deferred loading is active)
- **Two deferred invocation modes (zero extra config knob)**:
  - **Proxy mode** (default, `ToolSearch` + `CallTool` ON): `req.Tools` is 100% immutable across turns → maximal Prompt Cache hit rate across all providers.
  - **Promote mode** (`ToolSearch` ON, `CallTool` toggled OFF in `/tools`): `ToolSearch` dynamically promotes matched deferred tools directly into `req.Tools` for native top-level JSON schema invocation.
- **Zero `mcp.json` pollution**: Standard `mcp.json` (`command`/`args`/`env`/`url`/`headers`/`type`) stays 100% compatible with Claude / Cursor / Codex / README snippets. All San loading policy lives in `settings.json` (`disabledTools`, `deferredTools`, `mcp`).
- **Canonical permission & hook identity**: Every invocation—direct, via `CallTool`, or inside future Code Mode—must authorize, hook (`PreToolUse`/`PostToolUse`), judge, and audit under its canonical target tool name (`Cron`, `WebSearch`, `mcp__<server>__<tool>`) and unwrapped arguments.
- **`san` vs `sdk-go` boundary**: Reusable agent/protocol primitives (wire `defer_loading`, `_meta` negotiation, sandboxed JS runner) belong in `sdk-go`; San owns policy, defaults, permission gate, hooks, subagent isolation, and TUI/ACP/Inspector UX.

---

## Key Design Decisions & Rationale (Do Not Lose)

Capture of every deliberate trade-off refined during P0 design so future phases, feature docs, and blog posts remain consistent:

1. **Cache-Boundary Re-evaluation (Not Cold-Start-Only Locking)**
   - The real constraint against mid-session auto-switching is **protecting warm prompt-cache prefixes (`tools → system → messages`)** and avoiding yanking away tool schemas the model just called directly.
   - Therefore, exposure mode and deferred overrides lock during warm-cache turns and **re-evaluate automatically at confirmed cache-cold boundaries (0 extra cache cost)**:
     1. Session start / `/clear` (before turn 1)
     2. `/resume` (reopening a session)
     3. `/compact` and auto-compact (prefix rebuilt; old direct `tool_use` blocks absorbed into summary)
     4. Physical `/model` switch (new model cache is cold and `ContextWindow` may have changed, e.g. 1M → 200k)
   - During warm-cache turns, `mcp` / `deferredTools` edits persist immediately to `settings.json` with explicit feedback (`applies on /compact, /model, or next session`).
2. **Pi-Inspired Minimal Core + Conservative Defaults (`internal/setting/tool_defaults.go`)**
   - Consolidate all factory tool defaults into one inspectable file (`tool_defaults.go`):
     - **Default Direct (7 core tools)**: `Read`, `Edit`, `Write`, `Bash`/`PowerShell` (Pi's 4-tool core) + `Skill`, `AskUserQuestion`, `Agent` (San's high-frequency interaction & subagent delegation core).
     - **Default Deferred (4 low-frequency/heavy built-ins)**: `WebFetch`, `WebSearch`, `SendMessage`, `GenerateImage` (saves ~1,400+ tokens out of the box; also keeps `ToolSearch`/`CallTool` ready from turn 1 so late-connecting MCP servers never mutate `req.Tools`).
     - **Default Disabled (conservative)**: `Cron`, `AgentStop`, secondary Windows shell.
     - **MCP Default**: `toolLoading: "auto"` (`autoDeferTools: 15` OR `autoDeferPercent: 5%`; fallback `8,000` tokens when model context window is unknown).
3. **Why `ToolSearch` and `CallTool` Appear in `/tools` (First Principles)**
   - **What you see is what is sent**: Hiding `ToolSearch`/`CallTool` breaks token reconciliation between `/tools` and `/context` and feels like hidden prompt injection.
   - **Zero noise when inactive**: Hidden completely when no tools are deferred.
   - **No self-referential deadlock**: `ToolSearch` is `◆ system · active` (managed, cannot be turned off/deferred while deferred tools depend on it); `CallTool` is toggleable ON/OFF with explicit inline descriptions and toast notices explaining Proxy vs Promote mode.
4. **Unified 2-Tab `/tools` ⇄ `/mcp` Panel with Progressive Disclosure**
   - Keep all tool and MCP controls together instead of scattering MCP thresholds into `/settings` or adding a nearly empty 3rd `Config` tab:
     - **Tab 1 (`Tools`)**: Unified built-in + MCP list, `Enter` on/off, `←`/`→` (and `Ctrl+P`) direct/defer, calibrated per-tool token costs.
     - **Tab 2 (`MCP`)**: High-frequency MCP Servers list on top with per-server token totals; subtle divider + policy footer below where `↳ Above tools` and `↳ Above context` expand **only when `Tool loading == auto`**.
5. **Dual Intuitive Auto Thresholds + Calibrated JSON Token Estimation**
   - Raw token integers require mental math against different model windows. Pairing **tool count (`15 tools`)** OR **context share (`5% (~10.0k)`)** protects 1M models from Context Rot, handles unknown-window custom models, and mirrors San's `/settings` Compaction UX.
   - `core.EstimateToolSchemaTokens` calibrates for compact JSON token density (~3.1 ASCII bytes/token + non-ASCII runes + 24-token wire framing overhead) and serves as the single source of truth across auto-defer, `/tools`, and `/context`.
6. **Fail-Closed Permission & Hook Integrity**
   - `GateDeferredTarget` rejects disabled/nonexistent `CallTool` targets *before* `PreToolUse` hooks, Autopilot Judge, or user approval dialogs run.
   - `HookedPermission`, `PostTool`, `ToolOutputPolicy`, and TUI `Skill`/`Agent` tracking unwrap `CallTool` to the canonical target tool name and arguments.
   - `ParentToolSource` retains deferred built-in tools so subagents are never stripped of tools deferred on the main session.

---

## Mainstream Coding Agent Comparison (Feature Doc & Blog Reference)

| Agent | Tool & MCP Evolution | Context-Bloat Strategy | Strengths & Trade-offs |
| --- | --- | --- | --- |
| **Claude Code** (Anthropic) | Eager MCP → `ENABLE_EXPERIMENTAL_MCP_CLI` → `MCPSearch` → renamed **`ToolSearch`** (default-on + native `defer_loading`, expanded to built-ins) → experimental **Code Mode** (`tools.mcp__*` JS sandbox) + **Skills over MCP** (SEP-2640) | Native `defer_loading` + `ToolSearch`; experimental JS Code Mode; Skills over MCP | Deepest Anthropic protocol integration & ecosystem; tied closely to Anthropic API features for native `defer_loading`. |
| **Pi** (`earendil-works/pi`) | Radical minimalism (4 tools: `read/write/edit/bash`, *"What if you don't need MCP at all?"* CLI + README) → 2026.09 *"You Said No MCP!"* pivot to **Pi 1.0 Native MCP** + default QuickJS **Codemode** + layered exposure (`codemode`/`deferred`/`direct`/`hidden`) | Minimal built-in surface + QuickJS sandboxed JS orchestration (`Codemode`) by default | Best-in-class context hygiene and script composability; assumes JS sandbox ergonomics and developer-centric workflow. |
| **Codex CLI** (OpenAI) | Compact shell/patch core + MCP + `SKILL.md` (`~/.agents/skills/` with `dependencies.tools`) → Responses API **`tool_search` + `defer_loading: true`** enabled by default for MCP | Server-side `tool_search` with namespace placeholders + Skill-linked tool dependencies | Strong sandboxing & OpenAI Responses integration; real-world reports of "silent completion" when critical first-step MCP tools are forced behind `tool_search` without pinning. |
| **San** (`genai-io/san`) | Eager MCP + `ToolOutputPolicy` + #1012 MCP Resources/Prompts → **P0 Unified Deferred (`ToolSearch`/`CallTool` Proxy + opt-in Promote, Pi-inspired minimal direct core, zero `mcp.json` changes, cache-boundary re-eval, unified `/tools` ⇄ `/mcp` & `/context`)** → P1 Subagent Isolation → P2 Go WASM/QuickJS Code Mode → P3 Skills over MCP | Provider-agnostic Proxy (100% cache-stable) + 1-toggle Promote mode + per-tool `★ direct` pinning + transparent token ledger | Multi-provider native (OpenAI/Anthropic/Gemini/Copilot), solves Codex's silent-completion gap via `★ direct` pinning & bare-name directory reminder, zero lock-in to vendor-only APIs. |

---

## Roadmap & Priorities

| Phase | Status | Theme | Solves | Primary Owners |
| --- | --- | --- | --- | --- |
| **P0** | **Implemented (PR #1014)** | Unified Deferred Tools (`ToolSearch`/`CallTool` Proxy + Promote) + Pi-Inspired Defaults + Cache-Boundary Re-eval + Unified `/tools` ⇄ `/mcp` & `/context` | Static schema bloat (85–95% reduction), multi-provider cache stability, transparent token ledger | `internal/core`, `internal/setting`, `internal/mcp`, `internal/tool`, `internal/runtime`, `internal/app/{tui,acp,cli}` |
| **P1** | Planned | Subagent MCP Isolation + Lazy Connect + MCP Output Policy Tuning | Heavy MCPs isolated to subagents; single-call JSON bloat | `internal/subagent`, `internal/mcp`, `internal/runtime` |
| **P2** | Planned | Code Mode (Sandboxed JS Orchestration via `wazero`/QuickJS) | Dynamic intermediate result bloat + multi-step round-trips | `sdk-go` (sandbox primitive), `internal/mcp`, `internal/runtime`, `internal/tool` |
| **P3** | Planned | Skills over MCP (SEP-2640), `_meta` Negotiation & `san mcp call` CLI | Ecosystem parity, server capability hints, CLI debugging ergonomics | `sdk-go`, `internal/mcp`, `internal/skill`, `cmd/san` |

---

## P0 — Implemented Summary (PR #1014)

- `internal/core/tool_tokens.go`: Calibrated `EstimateToolSchemaTokens` & `EstimateJSONTokens`.
- `internal/setting/tool_defaults.go` & `internal/setting/mcp.go`: Centralized 3-tier defaults (`WithDefaultDisabledTools`, `WithDefaultDeferredTools`), `MCPPolicy`, `SAN_MCP_TOOL_LOADING` override, `UpdateDeferredToolAt`, `SaveMCPPolicy`.
- `internal/tool/deferred.go` & `internal/tool/gate.go`: Unified `ToolSearch` (BM25 + prefix/regex + `server` filter + `select` + Promote mode), `CallTool` (schema validation + null handling + dotted MCP names), `FormatDeferredReminder`, `GateDeferredTarget`, canonical unwrap in `HookedPermission`/`Permission`.
- `internal/mcp/policy.go`, `internal/mcp/reconcile_tools.go`, `internal/mcp/core_adapter.go`: `ResolveExposure`, `EvaluateWithLockedMode`, `PartitionTools`, `DirectTools`, `DeferredTools` (preserving #1012 `ResourceTools` in direct only), promote-safe `ReconcileTools`.
- `internal/runtime/{build,runtime,headless,tool_output}.go` & `internal/runtime/reminder/block.go`: Unified deferred splitting, `ProviderDeferredTools`, `GateDeferredTarget` wiring, `ParentToolSource` retention of deferred built-ins, headless directory injection, `CallTool` shell-tail unwrapping.
- `internal/app/{tui,acp,cli}`: 2-tab `ToolsMCPPanel` (`Tools` | `MCP`), `/context` `Deferred tools` line, cache-boundary re-evaluation on `/clear`, `/resume`, `/compact`, and `/model` switches, thread-safe immutable closures.

---

## P1 — Subagent MCP Isolation, Lazy Connect & MCP Output Policy

### 1. Decouple Subagent Authorization Ceiling from Parent Prompt Exposure
- Split `parentCeiling` into **authorized tool ceiling** (trust + `disabledTools` + permission policy, including `deferred` and `subagent-only` MCP tools) vs. **parent prompt exposure** (`req.Tools`).
- Support `mcp.subagentOnlyServers` / `mcp.lazyConnectServers` in `settings.json` (keeping `mcp.json` standard): connect on demand via ref-counted `mcp.ConnectServers` only when a subagent declares `mcp-servers` / `allow-tools`, and disconnect cleanly when the worker exits.

### 2. Lazy Connect for Deferred Servers
- Skip spawning configured lazy stdio servers at startup; connect on first `ToolSearch`/`CallTool` targeting that server, optionally caching last-known tool metadata under `.san/` (keyed by config hash).

### 3. Tighten `ToolOutputPolicy` for MCP Payloads
- Lower `overflowThreshold` in `internal/runtime/tool_output.go` for `mcp__*` (and unwrapped `CallTool` MCP targets) from `100_000` bytes to ~`24_000`–`30_000` bytes, with a compact structural JSON preview (top-level keys / array length / sample item) + persisted file path.

---

## P2 — Code Mode (Sandboxed JS Orchestration for MCP)

### 1. Goal & Architecture
Solve both static schema bloat and dynamic intermediate-result bloat in multi-step workflows while keeping `req.Tools` 100% cache-stable.
- Expose a single code-execution tool (~500–1,000 tokens) running ES2023 JS in an isolated sandbox with async host bindings:
  - `await tools.search(query)`
  - `await tools.call("server", "tool", args)` / `await tools.<server>.<tool>(args)`
  - Bounded `Promise.all(...)` fan-out.
- Script `return` / `console.log` flows through `ToolOutputPolicy` back to the model.

### 2. Runtime & Security (`sdk-go` + `san` Split)
- Preferred Go single-binary runtime: **`wazero` + QuickJS WASM** (zero external dependencies, true memory/CPU/timeout isolation, full `async/await` parity with Pi 1.0).
- Zero host I/O inside JS (no fs/network/env); every `tools.*` bridge call runs through San's `PermissionGate` (`mcp__<server>__<tool>`), `PreToolUse`/`PostToolUse` hooks, Judge, and per-run call/time budgets.
- Policy config in `settings.json`: `mcp.toolLoading: "codemode"` (keeping `mcp.json` standard).

---

## P3 — Protocol Parity & Ecosystem Alignment

1. **Skills over MCP (SEP-2640 / `io.modelcontextprotocol/skills`)**: Wire MCP-supplied skills into `internal/skill/Registry` (composed at the host layer) so they share San's lazy-loading reminder and `Skill` tool, gated by workspace trust.
2. **MCP Resources & Prompts (Shipped in #1012)**: Already supported via `ListMcpResources`/`ReadMcpResource` and `/mcp__<server>__<prompt>`; evaluate optional deferral of resource tools if needed.
3. **Client Capability `_meta` Negotiation & Dynamic Sync**: Attach discovery/code-mode capability hints on `tools/list` in `sdk-go/pkg/agent/mcp`, ensuring `notifications/tools/list_changed` refreshes live deferred catalogs with zero stale-index drift.
4. **`san mcp` CLI Discovery & Direct Call (`cmd/san/mcp.go`)**: Add `san mcp tools <server>` and `san mcp call <server> <tool> [json]` for debugging and optional CLI/Skill workflows.

---

## Planned Documentation & Blog Deliverables

- **Feature Docs**:
  - Add dedicated feature guide (`docs/features/deferred-tools.md`) and update `docs/features.md` + `docs/features.zh.md` covering default tool tiers, `ToolSearch`/`CallTool` Proxy vs Promote mode, cache-boundary re-evaluation, and `/tools` ⇄ `/mcp` + `/context` UX.
- **Technical Blog Post (EN + ZH in `docs/blogs/`)**:
  - Working angle: **How Coding Agents Evolved Past MCP 1.0 Context Bloat — Comparing Claude Code, Pi, Codex CLI, and San**.
  - Core narrative beats:
    1. The two hidden costs of MCP 1.0 (static schema bloat vs dynamic intermediate result bloat) and real token benchmarks.
    2. Industry convergence: Claude Code (`ToolSearch` + `Code Mode` + Skills over MCP), Pi (*"What if you don't need MCP"* → *"You Said No MCP!"* + QuickJS `Codemode`), Codex CLI (`tool_search` + `defer_loading` + Skill dependencies + silent-completion lessons).
    3. San's first-principles design: Pi-inspired minimal direct core, unified 3-state built-in + MCP model, zero `mcp.json` pollution, cache-boundary re-evaluation, Proxy vs Promote via a single `CallTool` toggle, and transparent `/tools` & `/context` accounting.
    4. Looking ahead: Subagent isolation (P1) and Go WASM/QuickJS Code Mode (P2).
