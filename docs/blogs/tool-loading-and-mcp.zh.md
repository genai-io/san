# 只在需要时进入上下文：San 的工具按需加载、Code Mode 与 MCP 技能

[English](tool-loading-and-mcp.md)

给 Coding Agent 接上三四个 MCP 服务后，很多开销其实在你发第一句话之前就已经产生了：四五十个甚至上百个工具 schema 直接塞进 `req.Tools`，每一轮对话白白消耗一两万 token——哪怕当前任务只用到 `Read`、`Edit` 和 `Bash`。更糟的是，如果某个 MCP 服务晚连上，或者对话中途工具列表发生变化，模型供应商的 Prompt Cache 会直接失效，前面缓存的上下文全部重新计费。

San 的工具与 MCP 演进围绕一个核心目标展开：**不绑定特定模型厂商的私有 API、不修改标准 `mcp.json`，把上下文开销和缓存抖动降到最低。**

## 精简起步，按需披露

启动时，San 只把 7 个核心内置工具直接放进 `req.Tools`（`Read`、`Edit`、`Write`、`Bash`/`PowerShell`、`Skill`、`AskUserQuestion`、`Subagent`）。其余可选内置工具（`WebFetch`、`WebSearch`、`Peer`、`GenerateImage`）默认**延迟加载（`deferred`）**，启动时占 `0` schema token；MCP 服务默认走 `auto` 策略——工具数少时直载，超过 `15` 个工具或超过上下文窗口 `5%` 时自动切换为延迟加载。

延迟加载并不意味着隐藏不可用。San 会在紧凑的 reminder 中列出工具名，并通过 **`ToolSearch`** 按需发现：

- **Proxy 模式（`proxy (+ ToolCall)`，默认）**：`ToolSearch` 查出 schema 后，由 `ToolCall` 代理执行。整个会话期间 `req.Tools` 保持字节级不变，跨所有供应商稳定命中 Prompt Cache。
- **Promote 模式（`promote`）**：在 `/tools` → `Policy` 切到 `promote`，`ToolCall` 关闭，由 `ToolSearch` 把命中的 schema 直接展开进 `req.Tools`。
- **统一三态与钉死**：所有内置工具和 MCP 工具在 `/tools` 中共用同一套三态开关（`direct ⇄ deferred ⇄ off`）。即使全局处于延迟模式，也可以把高频 MCP 工具钉死为 `★ direct`；想一次性全部直载时，只需把 `Tool loading` 切到 `direct`。

会话中途调整策略不会立刻破坏已经预热的缓存——San 会锁定当前暴露集，直到下一次自然的缓存边界（`/compact`、切换物理 `/model`、`/clear` 或新会话）才统一切换。

## 当单次调用不够用：`ToolScript`（Code Mode）

按需加载解决了 **schema 膨胀**，但多步任务里还有另一重开销——**中间结果膨胀**。比如“拉取 20 个 PR、并发查它们的 CI 状态、只挑出失败的 2 个”，传统方式要来回四五轮，把几十 KB 的原始 JSON 全部灌进模型上下文。

在 `/tools` → `Policy` 打开 **`ToolScript (Code Mode)`** 后，模型可以写一小段异步 JavaScript，在纯 Go `wazero` + QuickJS WebAssembly 沙箱内一次跑完（无文件系统、无环境变量、无裸网络）：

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

几十 KB 原始响应全部留在沙箱里消化，返回给模型的只有最终精简的 2 行结果。由于 `tools.call` 走的是 San 正常的工具注册表，`ToolScript` 可以同时编排 **MCP 工具与内置工具**（`Read`、`Edit`、`Bash` 等），而且每一条内部调用都同样经过 `PermissionGate` 与 `PreToolUse` / `PostToolUse` Hook 审批。

## Skills over MCP：先校验完整性，再交给模型

外部服务除了提供工具，还常需要附带团队的工作流说明。San 实现了 **SEP-2640（Skills over MCP）**：声明 `io.modelcontextprotocol/skills` 扩展的 MCP 服务会自动把远端技能（`<server>:<name>`）以最低优先级接入技能目录 reminder——本地技能永远优先，静态 system prompt 也不受影响。

拉取远端 `SKILL.md` 及通过 `ReadMcpResource` 读取附带参考文件时，San 强制执行 fail-closed 字节大小与 SHA-256 摘要校验，任何篡改或不一致都会在进入模型上下文前直接拦截。

## 两个清晰的面板，加上 CLI 调试能力

管理工具暴露策略和管理 MCP 连接是两件不同的事，San 将它们拆成两个各司其职的界面：

- **`/tools`（`Tools` | `Policy`）**：搜索并切换任意内置/MCP 工具的三态，或调整 `Tool loading`、`ToolSearch` 与 `ToolScript`。
- **`/mcp`（`Servers` | `Add`）**：查看所有已配置服务、工具/技能/提示词数量、token 估算与报错详情，支持搜索、异步连接/重连、断开、移除，以及在 `Add` 页直接添加新的 `stdio` / `http` / `sse` 服务。
- **`san mcp tools` 与 `san mcp call`**：不用进交互界面，直接从终端查看实时 schema 与 token 预算，或单点调用某个 MCP 工具调试。

想查看全部配置项、资源护栏与细节机制，请继续阅读[工具按需加载、ToolScript 与 MCP 完整文档](../features/tool-loading-and-mcp.zh.md)。
