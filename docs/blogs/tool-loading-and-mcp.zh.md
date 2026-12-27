# 为什么不再把所有工具一股脑塞进上下文：San 的工具加载与 MCP 演进

[English](tool-loading-and-mcp.md) · 系列下一篇：[San 为什么引入 ToolScript（Code Mode）](toolscript-code-mode.zh.md)

在项目早期，新增一个内置工具或接一个 MCP 服务看起来几乎没有成本：注册 schema，塞进 `req.Tools`，让模型自己决定要不要调。但只要工作区里的工具数量一多，这个假设很快就会失效。

只要同时接上三四个常用 MCP 服务（GitHub、Linear、Sentry、代码图谱或数据库工具），还没开始解决真正的问题，两个隐性代价就会立刻显现：

1. **启动阶段的 Schema 税。** 五十个外部工具加上完整内置工具集，很容易让每轮请求的 `req.Tools` 固定消耗 12,000–20,000 token——哪怕当前任务只用到 `Read`、`Edit` 和 `Bash`。工具过多不仅烧 token，还会直接拉低模型选工具的准确率。
2. **Prompt Cache 断崖。** 比静态体积更致命的是**中途变动**。只要某个较慢的 MCP 服务在第 2 轮才连上，或者对话中途工具列表被改写，模型供应商的 Prompt Cache 前缀就会瞬间失效，整段历史上下文被迫重新计费。

## 为什么几个直觉方案都走不通

在收敛出当前方案之前，我们评估过三种最常见的做法，它们各自都有硬伤：

- **让用户每次手动开关工具**：心智负担太重，结果要么是关完忘了有这个工具，要么干脆全开、继续默默付 token 税。
- **依赖特定模型厂商的私有 `defer_loading` 接口**：会把 Agent 主循环锁死在单一供应商上。San 需要跨 OpenAI、Anthropic、Gemini 以及各类兼容后端一致工作，上下文控制必须**与供应商无关**。
- **往 `mcp.json` 里加 San 私有字段**：会破坏团队与生态间共享标准 `mcp.json` 的互操作性。

## San 的演进与四个核心策略

### 1. 最小核心起步，统一三态控制

我们不再把内置工具和 MCP 工具割裂成两套心智模型，而是让所有工具共用同一套三态——**`direct`**、**`deferred`**、**`off`**——并从最小核心出发：

- **7 个高频核心内置工具默认 `direct`**：`Read`、`Edit`、`Write`、`Bash`/`PowerShell`、`Skill`、`AskUserQuestion`、`Subagent`。
- **可选内置工具默认 `deferred`**：`WebFetch`、`WebSearch`、`Peer`、`GenerateImage` 启动时在 `req.Tools` 中占 `0` token。
- **MCP 服务默认 `auto`**：规模小时直载；一旦启用的 MCP 工具超过 `15` 个或超过当前模型上下文窗口的 `5%`，自动转为延迟加载。

全局加载模式（`auto` / `deferred` / `direct`）同时覆盖内置可选工具与 MCP 工具，而任意单个工具依然可以按需覆盖（例如在全局延迟模式下把某个高频 MCP 工具钉死为 `★ direct`）。所有策略全部落在 `settings.json`，让 `mcp.json` 保持 100% 标准格式。

```text
传统全量直载（45 MCP + 11 内置）
  每轮固定 ~16,400 schema tokens · 服务晚连上直接击穿 Prompt Cache

San 默认策略（"auto"）
  7 个核心内置（~3,100 tok）+ 延迟工具占 0 schema tokens
  紧凑 reminder 列出 bare name · 需要时通过 ToolSearch 按需发现
```

### 2. 默认 Proxy 保缓存，按需切 Promote 直调

通过 `ToolSearch` 发现延迟工具后，真正关键的分岔口在于：**找到之后怎么执行？**

- **Proxy 模式（`ToolSearch` + `ToolCall`，默认）**：`ToolSearch` 在工具结果里返回匹配 schema，再由 `ToolCall` 代理执行。整个会话期间 `req.Tools` 字节级不变，跨所有模型供应商稳定命中 Prompt Cache。
- **Promote 模式（仅 `ToolSearch`）**：关闭 `ToolCall`，由 `ToolSearch` 把命中的 schema 直接展开进 `req.Tools`，下一轮直接原生调用。

把 **Proxy** 设为默认，本质上是用一次极轻的间接寻址，换取跨供应商的缓存稳定性；而对更看重原生直调的场景，**Promote** 也始终保留为一键切换的策略项。

### 3. 缓存温热期间锁定暴露集

即使有了延迟加载，如果在对话中途动态改写 `req.Tools`，缓存依然会失效。因此 San 采取**冷启动评估 + 缓存边界解锁**策略：

- 会话中途修改加载策略或单工具状态会立刻落盘并标出待生效，但真正生效会等到下一个自然缓存边界（`/compact`、切换物理模型、`/clear` 或新会话）。
- 在 `auto` 模式下，如果第 1 轮开始时仍有 MCP 服务正在后台握手，San 会直接把本轮 MCP 暴露模式锁定为 `deferred`，杜绝后连上的服务中途向 `req.Tools` 塞入 schema。

### 4. 把 MCP 扩展到工具之外，同时守住安全与体积边界

解决 schema 膨胀只是第一步，大规模接入 MCP 还会带来大结果、子代理继承与远端技能信任问题：

- **24 KB 输出保护与子代理上限**：超大 MCP 返回值（无论直载还是代理）统一在 `24 KB` 截断，给出无损结构化 JSON 预览与落盘路径；通用子代理默认不继承父会话已延迟的 MCP 服务，避免委派任务时把臃肿工具集一并带进去，需要时再通过 `mcp__<server>__*` 精确放行。
- **Skills over MCP（SEP-2640）的零信任接入**：支持 `io.modelcontextprotocol/skills` 扩展的服务通过技能目录 reminder 以**最低优先级**注入元数据——本地用户/项目技能永远优先覆盖，且静态 system prompt 零变动；拉取正文与参考资源时强制执行 fail-closed 字节数与 SHA-256 摘要校验，不通过绝不进入模型上下文。
- **职责解耦**：工具策略、MCP 服务生命周期与能力核验、技能启停各自独立，互不缠绕；项目级 MCP 配置严格受工作区信任边界保护。

---

完整的配置字段、交互细节与 CLI 用法请参阅[工具按需加载、ToolScript 与 MCP 技术文档](../features/tool-loading-and-mcp.zh.md)。要了解我们如何进一步解决上下文膨胀的**另一半问题**——大体积中间结果，请继续阅读系列下一篇：[从单次工具调用到沙箱编排：San 为什么引入 ToolScript（Code Mode）](toolscript-code-mode.zh.md)。
