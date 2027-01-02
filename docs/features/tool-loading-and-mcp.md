# Tool Loading, ToolScript (Code Mode), and MCP

[简体中文](tool-loading-and-mcp.zh.md) · Blogs: [Deferred tool loading & MCP](../blogs/tool-loading-and-mcp.md) · [ToolScript (Code Mode)](../blogs/toolscript-code-mode.md)

San keeps the initial model context lean by exposing a small core of built-in tools directly and deferring optional built-ins and large MCP toolsets behind on-demand discovery. The same mechanism works uniformly across every LLM provider San supports while preserving prompt cache stability across turns.

## Three-State Tool Model

Every built-in and MCP tool in `/tools` has one of three states:

| State | Marker | Behavior |
| --- | --- | --- |
| **Direct** | `● direct` (or `★ direct` when pinned) | Schema is sent in `req.Tools` from turn 1. |
| **Deferred** | `◐ deferred` | `0` schema tokens in `req.Tools` at startup; bare name is listed in a compact reminder and loaded via `ToolSearch`. |
| **Off** | `○ off` | Hidden from both `req.Tools` and `ToolSearch`; cannot be invoked. |

### Factory Defaults

Defaults live in `internal/setting/tool_defaults.go` and follow a minimal-core baseline:

- **Direct (core 7)**: `Read`, `Edit`, `Write`, `Bash` (or `PowerShell` on Windows), `Skill`, `AskUserQuestion`, `Subagent`.
- **Deferred (optional 4)**: `WebFetch`, `WebSearch`, `Peer`, `GenerateImage`.
- **Off (opt-in / platform-redundant)**: `Cron`, `ToolScript` (Code Mode), secondary Windows shell (e.g. `Bash` beside `PowerShell`).
- **MCP servers**: default to `auto` loading (direct when small, automatically deferred when exceeding the configured tool-count or context-share limits).

Any individual tool can be overridden per-tool on the `/tools` → `Tools` tab or in `settings.json` (`deferredTools` / `disabledTools`). Explicit per-tool overrides always win over the loading mode.

## Unified Loading & Execution Policy (`/tools` → `Policy`)

`/tools` is split into two fixed-height tabs:

- **`Tools`**: searchable, unified 3-state list of all built-in and MCP tools (`↑`/`↓` navigate, `←`/`→` or `Enter` step `direct ⇄ deferred ⇄ off`).
- **`Policy`**: session-wide loading and execution controls:

| Policy Row | Values | Effect |
| --- | --- | --- |
| **Tool loading** | `auto` / `deferred` / `direct` | **`auto`** (default): defers optional built-ins and auto-defers MCP tools above the limits below. **`deferred`**: defers optional built-ins and all MCP tools (core tools and `★ direct` overrides stay direct). **`direct`**: loads all enabled built-in and MCP tools directly unless explicitly deferred. |
| ↳ **MCP tools limit** | `off` / `5`..`50 tools` (default `15`) | Under `auto`, defers MCP tools when enabled MCP tools exceed this count. |
| ↳ **MCP context limit** | `off` / `2%`..`15%` (default `5%`) | Under `auto`, defers MCP tools when MCP schemas exceed this share of the active model's context window (`8,000`-token fallback if unknown). |
| **ToolSearch** | `proxy (+ ToolCall)` ⇄ `promote` | **`proxy`** (default): searches deferred tools with `ToolSearch` and executes them through `ToolCall`, keeping `req.Tools` identical across turns for prompt cache stability. **`promote`**: disables `ToolCall` and lets `ToolSearch` inject matched schemas directly into `req.Tools`. Automatically goes `idle` (`0` tokens) when no tools are deferred. |
| **ToolScript (Code Mode)** | `off` ⇄ `on` | Opts into San's sandboxed JS tool orchestrator (see below). |

### Cache-Boundary Locking

Mutating `req.Tools` mid-session invalidates provider prompt caches. San evaluates effective exposure at session cold start and **locks** it while the prompt cache is warm:

- Changes made in `/tools` during an active session are persisted immediately and marked with `*` (pending) until the next confirmed cache boundary: `/compact`, a physical `/model` switch, `/clear`, `/resume`, or a new session.
- If MCP servers are still connecting at turn 1 under `auto`, San locks MCP exposure to `deferred` so late-connecting servers never inject schemas mid-session.
- `/context` displays both direct tool token usage and deferred token savings.

## Sandboxed JS `ToolScript` (Code Mode)

When workflows need to chain, fan out, or filter large outputs across multiple tools (for example, fetching 20 pull requests, checking CI in parallel, and returning only the 2 failing rows), single-step tool calls pull every intermediate payload into the model context.

Enabling **`ToolScript (Code Mode)`** in `/tools` → `Policy` (or `"disabledTools": { "ToolScript": false }` in `settings.json`) exposes a single orchestration tool backed by a pure-Go `wazero` + QuickJS-NG WebAssembly sandbox (zero CGO, no host filesystem, no environment variables, no raw network).

### Sandbox API

Scripts run ES2023 async JavaScript with three host bindings:

- `tools.search(query?)` — search available MCP and built-in tool schemas (returns compact metadata and parameter definitions).
- `await tools.call(name, args)` — invoke any enabled MCP or built-in tool (`Read`, `Edit`, `Bash`, `mcp__*`, …). JSON string outputs are auto-parsed; `Promise.all(...)` fans out concurrent calls across Go goroutines.
- `console.log(...)` — append diagnostic lines to a bounded log buffer returned alongside the script's final return value.

### Security, Permissions, and Guardrails

- **Full permission & hook enforcement**: Every inner `tools.call` routes through San's normal tool registry, `PermissionGate`, and `PreToolUse` / `PostToolUse` hooks (and excludes `ToolScript`, `ToolSearch`, and `ToolCall` to prevent recursion).
- **Hard resource limits**: `60s` wall-clock timeout, `30` tool calls max, `8` concurrent calls, `32 MiB` Wasm memory, `512 KiB` JS stack, `16 KiB` log buffer, and `24 KB` output capping via `ToolOutputPolicy`.
- **Live TUI visibility**: Running scripts stream nested child calls live and fold into a compact summary card once complete.

## MCP Management (`/mcp`) and CLI

`/mcp` opens San's standalone **`MCP Servers`** management panel with two fixed-height tabs:

- **`Servers`**: live search (`Type to filter servers...`), aligned `Name` / `Scope` / capability-and-token summary (`tools`, `skills`, `prompts`, `resources`, `~tokens`), rich 2-line detail footer (transport + full command/URL, exposed tools/skills/prompts or exact error), and keyboard actions:
  - `Enter` (connected) / `→` (any server): expand the server detail view (`⬡ MCP Servers › <server>`) to browse configured `Env`/`Headers` keys and all exposed Tools, Skills, Prompts, Resources, or multi-line errors (`←` / `Esc` returns)
  - `Enter` (disconnected/error) / `Ctrl+R`: connect or reconnect asynchronously
  - `Ctrl+E`: edit the selected non-plugin server (pre-fills all fields including `Env` / `Headers` and reconnects on save)
  - `Ctrl+D` (twice): disconnect (also cancels an in-flight connection)
  - `Ctrl+X` (twice): remove from `mcp.json` (plugin-managed servers are protected and labeled `plugin`)
- **`Add`**: interactive form to configure `Name`, `Transport` (`stdio` / `http` / `sse`), `Command` or `URL`, repeatable `Env` (`KEY=value` for `stdio`) or `Headers` (`Key: Value` for `http`/`sse`, supporting `Enter` to add rows and multi-line paste), and `Scope` (`project`, `local`, `user`), then save and connect immediately (`Enter` / `Ctrl+S`).

You can also configure servers directly via `/mcp add <name> [-t stdio|http|sse] [-s project|local|user] [-e KEY=value]... [-H "Key: Value"]... [-- <cmd> [args...] | <url>]`, `/mcp edit <server>`, `/mcp get <server>`, or the matching `san mcp add` CLI subcommand. `${VAR}` and `${VAR:-default}` placeholders in `command`, `args`, `env`, `url`, and `headers` are expanded at connect time so secrets do not need to be hardcoded into shared `.san/mcp.json` files.

Project `.san/mcp.json` files are gated by workspace trust; if a directory is untrusted, `/mcp` displays an explicit `/trust` hint and blocks writing project-scoped servers until trusted.

### CLI Inspection & Direct Invocation

```bash
# Connect and list configured servers, tools, token estimates, SEP-2640 skills, and prompts
san mcp tools [server] [--schema] [--json]

# Invoke a single MCP tool directly from the shell
san mcp call <server> <tool> [json-args] [--stdin] [--json]
```

## Skills over MCP (SEP-2640)

MCP servers advertising the `io.modelcontextprotocol/skills` extension can distribute skills alongside tools:

1. **Discovery**: During handshake, San negotiates capability metadata and calls `skills/list` to discover remote skills.
2. **Lowest-priority reminder injection**: Discovered skills are bridged into `skill.Registry` as `ScopeMCP` entries (`<server>:<name>`) and advertised via `ProviderSkillsDirectory` (never mutating the static system prompt). Local user/project skills always override remote skills of the same name.
3. **Fail-closed integrity verification**: Fetching `SKILL.md` (`skills/get`) or bundled references (`ReadMcpResource`) enforces mandatory byte-size and SHA-256 digest verification (`2 MiB` cap) before returning content to the model.
4. **Control in `/skills`**: Remote MCP skills appear in `/skills` where users can enable or disable them persistently across reconnects, or invoke them explicitly with `/<server>:<skill>`.

## Output Protection & Subagent Ceiling

- **24 KB MCP output cap**: Oversized `mcp__*` outputs (whether direct or proxied through `ToolCall`) are capped at `24 KB` with a lossless structural JSON preview and a persisted file path on disk so the agent can inspect details selectively.
- **Subagent MCP ceiling**: Generic subagents omit parent-deferred MCP servers by default to stay lean; custom subagents can opt in or restrict access with `mcp__<server>__*` wildcards in `allow_tools` / `deny_tools`.

## Configuration Reference (`settings.json`)

`mcp.json` stays 100% standard. All San loading and execution policy lives in `settings.json`:

```json
{
  "mcp": {
    "toolLoading": "auto",
    "autoDeferTools": 15,
    "autoDeferPercent": 5
  },
  "deferredTools": {
    "WebSearch": false,
    "mcp__github__list_issues": false
  },
  "disabledTools": {
    "ToolScript": false,
    "ToolCall": false,
    "Cron": true
  }
}
```

- `SAN_MCP_TOOL_LOADING` (`auto` | `deferred` | `direct`) overrides `mcp.toolLoading` from the environment.
- Setting `"ToolCall": true` in `disabledTools` switches `ToolSearch` to **Promote** mode; `"ToolCall": false` (or absent) uses **Proxy** mode.
- Setting `"ToolScript": false` in `disabledTools` enables **ToolScript (Code Mode)**.
