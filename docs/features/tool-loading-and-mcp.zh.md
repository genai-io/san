# 工具按需加载、ToolScript（Code Mode）与 MCP

[English](tool-loading-and-mcp.md) · 博客：[按需工具加载与 MCP 管理](../blogs/tool-loading-and-mcp.zh.md) · [ToolScript（Code Mode）](../blogs/toolscript-code-mode.zh.md)

San 通过“精简核心直载 + 可选与外部工具按需延迟加载”保持首轮上下文轻量，同时跨所有模型供应商统一工作、不破坏 Prompt Cache 稳定性。

## 统一三态工具模型

在 `/tools` 中，所有内置工具与 MCP 工具都采用同一套三态模型：

| 状态 | 标记 | 行为 |
| --- | --- | --- |
| **直载（Direct）** | `● direct`（钉死时为 `★ direct`） | 首轮即把完整 schema 发送进 `req.Tools`。 |
| **延迟（Deferred）** | `◐ deferred` | 启动时在 `req.Tools` 中占 `0` token；仅在紧凑 reminder 中列出工具名，需要时经 `ToolSearch` 按需发现。 |
| **关闭（Off）** | `○ off` | 同时从 `req.Tools` 与 `ToolSearch` 隐藏，不可调用。 |

### 出厂默认策略

默认值定义在 `internal/setting/tool_defaults.go`，遵循最小核心原则：

- **默认直载（核心 7 个）**：`Read`、`Edit`、`Write`、`Bash`（Windows 下为 `PowerShell`）、`Skill`、`AskUserQuestion`、`Subagent`。
- **默认延迟（可选 4 个）**：`WebFetch`、`WebSearch`、`Peer`、`GenerateImage`。
- **默认关闭（按需启用 / 平台冗余）**：`Cron`、`ToolScript`（Code Mode）、Windows 次要 Shell（如与 `PowerShell` 并存的 `Bash`）。
- **MCP 服务**：默认 `auto`（数量和占比小时直载，超出阈值时自动延迟）。

任意单个工具都可以在 `/tools` → `Tools` 页或 `settings.json`（`deferredTools` / `disabledTools`）中单独覆盖，单工具配置始终优先于全局模式。

## 统一加载与执行策略（`/tools` → `Policy`）

`/tools` 面板分为两个等高 Tab：

- **`Tools`**：支持实时过滤的统一三态工具列表（`↑`/`↓` 选择，`←`/`→` 或 `Enter` 在 `direct ⇄ deferred ⇄ off` 间切换）。
- **`Policy`**：集中管理加载模式与执行策略：

| 策略项 | 可选值 | 含义 |
| --- | --- | --- |
| **Tool loading** | `auto` / `deferred` / `direct` | **`auto`**（默认）：内置可选工具默认延迟，MCP 工具超出下方阈值时自动延迟。**`deferred`**：内置可选工具与所有 MCP 工具全部延迟（核心工具及 `★ direct` 钉死项仍直载）。**`direct`**：所有已启用的内置工具与 MCP 工具直接直载（除非单工具显式设为 `deferred`）。 |
| ↳ **MCP tools limit** | `off` / `5`..`50 tools`（默认 `15`） | `auto` 模式下，启用的 MCP 工具总数超过该值即自动延迟。 |
| ↳ **MCP context limit** | `off` / `2%`..`15%`（默认 `5%`） | `auto` 模式下，MCP schema 超过当前模型上下文窗口该比例即自动延迟（未知窗口时回退为 `8,000` token）。 |
| **ToolSearch** | `proxy (+ ToolCall)` ⇄ `promote` | **`proxy`**（默认）：通过 `ToolSearch` 检索、经 `ToolCall` 代理调用，保持每轮 `req.Tools` 不变以稳定 Prompt Cache。**`promote`**：关闭 `ToolCall`，由 `ToolSearch` 将命中的 schema 直接展开进 `req.Tools`。当没有任何延迟工具时自动显示 `idle`（`0` token 开销）。 |
| **ToolScript (Code Mode)** | `off` ⇄ `on` | 开启或关闭沙箱 JS 工具编排器（见下节）。 |

### Prompt Cache 边界锁定

在对话中途增删 `req.Tools` 会击穿供应商的 Prompt Cache。San 在会话冷启动时计算工具暴露策略并在缓存温热期间**锁定**：

- 会话中途在 `/tools` 中修改策略或单工具状态会立刻落盘，并以 `*` 标出待生效项，在下一次确认的缓存边界（`/compact`、切换物理 `/model`、`/clear`、`/resume` 或新会话）统一生效。
- 在 `auto` 模式下，若第 1 轮开始时仍有 MCP 服务正在后台连接，San 会直接锁定为 `deferred`，防止后连上的服务中途向 `req.Tools` 塞入 schema。
- `/context` 会同时展示直载工具占用的 token 与延迟加载节省的 token。

## 沙箱 JS `ToolScript`（Code Mode）

当任务需要跨多个工具串联、并发查询或过滤大体积数据时（例如拉取 20 个 PR、并发查 CI 状态、只返回失败的 2 条），逐轮单次工具调用会把大量中间原始数据全部塞进模型上下文。

在 `/tools` → `Policy` 打开 **`ToolScript (Code Mode)`**（或在 `settings.json` 中设置 `"disabledTools": { "ToolScript": false }`）后，San 会暴露一个基于纯 Go `wazero` + QuickJS-NG WebAssembly 沙箱的编排工具（零 CGO、无宿主文件系统、无环境变量、无裸网络访问）。

### 沙箱 API

脚本运行 ES2023 异步 JavaScript，只提供 3 个宿主原语：

- `tools.search(query?)` — 按关键词检索可用 MCP 与内置工具的 schema。
- `await tools.call(name, args)` — 调用任意已启用的 MCP 或内置工具（`Read`、`Edit`、`Bash`、`mcp__*` 等）。JSON 字符串输出会自动解析；支持用 `Promise.all(...)` 在 Go goroutine 上并发扇出。
- `console.log(...)` — 向受限日志缓冲区写入调试信息，随脚本最终返回值一并返回。

### 安全、权限与护栏

- **完整权限与 Hook 校验**：沙箱内每一条 `tools.call` 都经过 San 正常的工具注册表、`PermissionGate` 以及 `PreToolUse` / `PostToolUse` Hook（并屏蔽 `ToolScript`/`ToolSearch`/`ToolCall` 防止递归）。
- **硬性资源上限**：`60s` 超时、`30` 次调用、`8` 并发、`32 MiB` Wasm 内存、`512 KiB` JS 栈、`16 KiB` 日志缓冲，以及 `ToolOutputPolicy` 的 `24 KB` 输出截断。
- **TUI 实时进度**：执行期间实时流式展示子工具调用，结束后折叠为紧凑摘要卡片。

## MCP 服务管理（`/mcp`）与命令行工具

`/mcp` 打开独立的 **`MCP Servers`** 管理面板，包含两个等高 Tab：

- **`Servers`**：支持实时搜索过滤、对齐展示服务名 / 作用域（`project`/`local`/`user`/`plugin`）/ 能力与 token 统计（`tools`、`skills`、`prompts`、`resources`、`~tokens`），底部两行详情区清晰显示传输协议、完整命令或 URL、以及暴露的工具/技能列表或完整报错。支持：
  - `Enter`（已连接）/ `→`（任意状态）：展开该服务详情页（`⬡ MCP Servers › <server>`），查看已配置的 `Env`/`Headers` 键名，并分组浏览全部 Tools / Skills / Prompts / Resources 与完整多行报错（`←` / `Esc` 返回）
  - `Enter`（未连接/报错）/ `Ctrl+R`：异步连接或重连
  - `Ctrl+E`：编辑选中服务（预填全部字段含 `Env` / `Headers`，保存后立即重连；插件托管服务受保护）
  - `Ctrl+D`（连按两次）：断开连接（同时取消进行中的连接）
  - `Ctrl+X`（连按两次）：从 `mcp.json` 移除（插件托管的 MCP 服务受保护，禁止误删）
- **`Add`**：交互式表单，支持完整配置 `Name`、`Transport`（`stdio` / `http` / `sse`）、`Command` 或 `URL`、多行可扩展的 `Env`（`stdio` 下的 `KEY=value`）或 `Headers`（`http`/`sse` 下的 `Key: Value`，按 `Enter` 新增行、空行按 `Backspace` 删除、支持多行括号粘贴）以及 `Scope`（`project` / `local` / `user`），按 `Enter` 或 `Ctrl+S` 立即落盘并连接。

同样支持通过斜杠命令 `/mcp add <name> [-t stdio|http|sse] [-s project|local|user] [-e KEY=value]... [-H "Key: Value"]... [-- <cmd> [args...] | <url>]`、`/mcp edit <server>`、`/mcp get <server>`，或终端命令行 `san mcp add` 完成同等配置。`command`、`args`、`env`、`url`、`headers` 中的 `${VAR}` 与 `${VAR:-default}` 占位符会在连接时自动从环境变量展开，无需把密钥明文写进共享的 `.san/mcp.json`。

项目级 `.san/mcp.json` 受工作区信任机制保护：在未信任目录打开 `/mcp` 时会明确提示运行 `/trust`，并阻止直接写入未信任的 `project` 配置。

### CLI 检查与直调

```bash
# 连接并列出已配置的 MCP 服务、工具、token 估算、SEP-2640 技能与提示词
san mcp tools [server] [--schema] [--json]

# 直接从终端调用单个 MCP 工具
san mcp call <server> <tool> [json-args] [--stdin] [--json]
```

## Skills over MCP（SEP-2640）

支持 `io.modelcontextprotocol/skills` 扩展的 MCP 服务可以随工具一起分发技能：

1. **自动发现**：握手阶段协商扩展能力后，San 调用 `skills/list` 发现远端技能。
2. **最低优先级增量注入**：远端技能以 `ScopeMCP`（`<server>:<name>`）接入 `skill.Registry`，通过 `ProviderSkillsDirectory` reminder 暴露元数据（不改动静态 system prompt）。同名的本地用户/项目技能始终优先覆盖远端技能。
3. **Fail-Closed 完整性校验**：拉取 `SKILL.md`（`skills/get`）或附带参考文件（`ReadMcpResource`）时强制校验字节大小与 SHA-256 摘要（上限 `2 MiB`），不匹配直接拒绝返回给模型。
4. **在 `/skills` 统一管理**：远端 MCP 技能可在 `/skills` 中按需开关（跨重连持久化），也可直接用 `/<server>:<skill>` 显式触发。

## 输出保护与子代理上限

- **24 KB MCP 输出上限**：超大的 `mcp__*` 输出（无论直载还是经 `ToolCall` 代理）统一截断在 `24 KB`，返回无损结构化 JSON 预览与落盘路径，便于模型按需读取细节。
- **子代理 MCP 上限**：通用子代理默认不继承父会话已延迟的 MCP 服务以保持轻量；自定义子代理可在 `allow_tools` / `deny_tools` 中使用 `mcp__<server>__*` 通配符精细放行或限制。

## 配置参考（`settings.json`）

`mcp.json` 保持 100% 标准格式；所有 San 加载与执行策略都写在 `settings.json`：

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

- 环境变量 `SAN_MCP_TOOL_LOADING`（`auto` | `deferred` | `direct`）可覆盖 `mcp.toolLoading`。
- 在 `disabledTools` 中设置 `"ToolCall": true` 可将 `ToolSearch` 切换为 **Promote** 模式；`"ToolCall": false`（或缺省）为 **Proxy** 模式。
- 在 `disabledTools` 中设置 `"ToolScript": false` 即可启用 **ToolScript（Code Mode）**。
