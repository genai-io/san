# MCP & Tool Evolution

> Status: Completed & archived. P0 (#1014) · P1 (#1015) · P1.5 (#1016, #1018, #1019) · P2 (`sdk-go#129`, `sdk-go#130`, #1020, #1021) · P3 (`sdk-go#131`, #1022) · UI decoupling & hardening (#1023, #1024) · Docs & EN/ZH blog shipped.

## Core Design Decisions

- **Deferred loading (`ToolSearch` + `ToolCall`)**:
  - Unified 3-state model (built-in + MCP): `● direct` (MCP pin `★ direct`), `◐ deferred`, `○ off`.
  - Zero extra mode knob: `ToolCall` ON = **Proxy mode** (cache-stable `req.Tools`); `ToolCall` OFF = **Promote mode** (`ToolSearch` loads schemas directly).
  - Zero `mcp.json` changes — all policy lives in `settings.json` (`disabledTools`, `deferredTools`, `mcp.{toolLoading, autoDeferTools, autoDeferPercent}`).
  - Cache-boundary re-evaluation only (start, `/clear`, `/resume`, `/compact`, physical `/model` switch); 2-tab `/tools` ⇄ `/mcp` panel + `/context` token ledger.
- **Pi-inspired defaults (`internal/setting/tool_defaults.go`)**:
  - Direct (7): `Read`, `Edit`, `Write`, `Bash`/`PowerShell`, `Skill`, `AskUserQuestion`, `Subagent`.
  - Deferred (4): `WebFetch`, `WebSearch`, `Peer`, `GenerateImage`; MCP `auto` (`>15` tools or `>5%` context).
  - Disabled: `Cron`, secondary Windows shell.
- **Two collaboration primitives only**:
  - **In-session (`Subagent`)**: 5 actions (`start` | `continue` | `inspect` | `list` | `kill`) keyed by session `name` only (zero `agent_id` / `AgentStop` / `TaskOutput`). Only concurrently running same-name subagents collide; finished/killed names can be reused cleanly (`CreatedSeq` picks latest).
  - **Cross-session (`Peer`)**: 3 actions (`list` | `inspect` | `send`), parent-only, default `deferred`, scoped strictly to online sessions in the same Git repo/worktree or shared `group` tag (idle >30m folded). Replaces `SendMessage`, `/group`, `internal/group`, and `DeskGroup` on `~/.san/desk/` (`<peer-message>`). `san desk` exposes 4 crisp `<Domain><Verb>` tools (`SessionInspect`, `SessionSend`, `SessionControl`, `SessionHandoff`).
  - Orthogonal envelopes: `*-result` (`<subagent-result>`, `<shell-result>`, `<hook-result>`), `*-message` (`<subagent-message>`, `<peer-message>`, `<desk-message>`), `*-event` (`<desk-event>`).
- **Subagent MCP ceiling & output protection**:
  - Generic workers omit parent-deferred MCPs; `allow_tools` / `deny_tools` accept `mcp__<server>__*` wildcards.
  - `ToolOutputPolicy` caps `mcp__*` (direct & `ToolCall`) at 24 KB with lossless structural JSON preview + persisted file path.
- **`san` vs `sdk-go`**: Protocol/sandbox primitives in `sdk-go`; policy, permissions, hooks, and UI in `san`.

## P2 Design: Sandboxed JS `ToolScript` (Code Mode)

- **Naming**: Exposed as **`ToolScript`** alongside `ToolSearch` / `ToolCall` (`Tool*` trio); docs and `/tools` explicitly note it is San's **Code Mode** (comparable to `codemode` in Pi / Claude Code).
- **Stack**: `github.com/fastschema/qjs` (`wazero` pure Go, zero CGO + embedded QuickJS-NG `.wasm`, ES2023 + `async/await` + `Promise.all`, `DisableFilesystem: true`, no host env/network) in `sdk-go/pkg/agent/toolscript`.
- **Sandbox API (3 primitives only)**: `tools.search(query?)`, `await tools.call(name, args)` (auto-parses JSON responses, goroutine-backed `Promise.all` concurrency), `console.log(...)`.
- **Tool-agnostic & permission-safe**: `tools.call` routes through San's normal tool registry, `PermissionGate`, and `PreToolUse`/`PostToolUse` hooks — orchestrating **both MCP tools and built-in tools (`Bash`, `Read`, `Edit`, …)** without letting Wasm touch the host directly (excludes `ToolScript`/`ToolSearch`/`ToolCall`).
- **Guardrails & exposure**: Ships `○ off` by default (opt-in via `/tools` or `"disabledTools": { "ToolScript": false }`, zero extra `mcp.toolLoading` enum needed); hard limits `60s` timeout, `30` calls, `32 MiB` memory, `512 KiB` stack, `8` concurrency, `16 KiB` log buffer, and 24 KB `ToolOutputPolicy`. TUI streams child calls live via `agent.Report` and folds finished scripts to a 1-line summary.
- **Example orchestration (GitHub + Linear MCP / built-in `Bash`)**:

```js
// 1 turn: fetch 20 PRs (42 KB stays inside Wasm), check CI in parallel, update Linear (each write hits PermissionGate), return 2 compact rows.
const prs = await tools.call("mcp__github__list_prs", { repo: "genai-io/san", state: "open", per_page: 20 });
const stale = prs.filter(p => Date.now() - Date.parse(p.updated_at) > 86400e3);
const checks = await Promise.all(
  stale.map(p => tools.call("mcp__github__get_checks", { repo: "genai-io/san", pr: p.number }))
);
const failed = stale.filter((_, i) => checks[i].conclusion === "failure");
for (const p of failed) {
  const issueId = p.title.match(/SAN-\d+/)?.[0];
  if (issueId) await tools.call("mcp__linear__update_issue", { id: issueId, state: "blocked" });
}
return failed.map(p => ({ pr: p.number, title: p.title, author: p.user.login }));
```

## Coding Agent Comparison (Blog Reference)

| Agent | Strategy | Trade-off |
| --- | --- | --- |
| **Claude Code** | `ToolSearch` + native `defer_loading` + experimental JS Code Mode | Deepest Anthropic integration; `defer_loading` tied to vendor API. |
| **Pi** | Minimal 4-tool core + Pi 1.0 Native MCP + QuickJS `Codemode` | Top context hygiene & composability; JS-centric workflow. |
| **Codex CLI** | Compact core + Responses `tool_search` + `defer_loading` | Strong Responses integration; lacks per-tool pinning. |
| **San** | Provider-agnostic `ToolSearch`/`ToolCall` (Proxy + Promote) + `★ direct` pinning + Pi defaults + atomic `Subagent` & `Peer` + optional `CodeMode` | Works across OpenAI/Anthropic/Gemini/Copilot with warm prompt cache. |

## Roadmap

| Phase | Status | Scope |
| --- | --- | --- |
| **P0** | Merged (#1014) | `ToolSearch`/`ToolCall`, Pi defaults, cache-boundary re-eval, `/tools` ⇄ `/mcp`, ACP/headless parity |
| **P1** | Merged (#1015) | 5-action `Agent`, `<agent-result>`/`<shell-result>`/`<hook-result>`, `mcp__<server>__*` ceiling, 24 KB MCP JSON preview |
| **P1.5** | Merged (#1016, #1018, #1019) | Unified `Peer` (`list`/`inspect`/`send`) scoped to repo/worktree or `group` tag, rename `Agent` → `Subagent`, 4 crisp Desk tools (`SessionInspect`/`SessionSend`/`SessionControl`/`SessionHandoff`), retire `SendMessage`/`/group`/`DeskGroup` & stale docs |
| **P2** | Merged (`sdk-go#129`, `#130`, `san#1020`, `#1021`) | `sdk-go/pkg/agent/toolscript` (`wazero` + QuickJS-NG) + `san` `ToolScript` (Code Mode, opt-in via `/tools` → `Policy`, MCP + built-ins like `Bash` via permission/hook gate) + TUI live child-call progress & summary |
| **P3** | Merged (`sdk-go#131`, `san#1022`) | Skills over MCP (SEP-2640, SHA-256 + byte-size fail-closed verification, `ScopeMCP` reminder bridge), `_meta` capability negotiation, `san mcp tools` / `san mcp call` CLI |
| **UI Decoupling** | Merged (`san#1023`, `#1024`) | Decoupled `/tools` (`Tools` \| `Policy` with unified `Tool loading`, `ToolSearch`, `ToolScript`) and standalone `/mcp` (`Servers` \| `Add` with search, async connect/cancel, add/remove, untrusted `/trust` hint, paste support) |
| **Docs & Blog** | Shipped | Feature reference (`docs/features/tool-loading-and-mcp.{md,zh.md}`), EN/ZH blog (`docs/blogs/tool-loading-and-mcp.{md,zh.md}`), updated feature index & guides |
| **Deferred follow-up** | Independent | Session Tree (`/tree`) subagent export/drill-down (tracked separately) |
