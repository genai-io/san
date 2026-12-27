# 工具越多越贵，根源在缓存

[English](tool-loading-and-mcp.md) · 系列下篇：[别让大模型当 JSON 管道](toolscript-code-mode.zh.md)

给任意一个 Coding Agent 接上四个常用 MCP 服务——GitHub、Linear、Sentry，再加一个代码索引——还没开始写第一行代码，先看一眼第 1 轮发出去的 API 请求。

五十个外部工具加上完整内置工具集，轻轻松松就会往 `req.Tools` 里塞进 16,000 个 token。绝大多数团队第一眼看到这个数字，都会把工具扩展归结为一个**上下文长度问题**：“schema 太多了，少传点就行。”

但这个判断只对了一半。在真实的长对话里，真正把成本和延迟拉爆的，其实是**前缀稳定性问题**。

## 看不见的 Prompt Cache 断崖

现代大模型 API 之所以能让多轮编码会话保持可接受的成本，靠的是对“不可变前缀”（系统提示词 + 工具定义 + 历史消息）的 Prompt Cache 命中。工具定义就排在整个前缀的最前面——只要第 4 轮改了 `req.Tools`，后面整段上下文都会瞬间缓存失效。

而 MCP 服务天生是动态的，`req.Tools` 偏偏总在最不该变的时候变动：

```text
常见的朴素 MCP 接入方式
  第 1 轮：[System] [11 个内置 + 30 个 MCP 工具] [User 1]           ──▶ 写入缓存
  第 2 轮：（第 4 个 MCP 服务握手完成，中途新增 15 个工具）
          [System] [11 个内置 + 45 个 MCP 工具] [User 1..2]         ──▶ 缓存失效（全量重算）
  第 5 轮：（Agent 搜索并动态加载了 2 个新工具 schema）
          [System] [11 个内置 + 47 个 MCP 工具] [User 1..5]         ──▶ 再次缓存失效
```

启动时全量加载，只是在第 1 轮交了一笔固定税；而会话中途改写 `req.Tools`，会把这笔税在第 2 轮到第 30 轮反复放大。

## 主流 Coding Agent 是怎么解这道题的

在当前的 Coding Agent 生态里，几个代表性项目各自给出了不同取向的解法：

| Agent | 工具加载策略 | 取舍 |
| --- | --- | --- |
| **Claude Code** | `ToolSearch` + Anthropic 原生 `defer_loading` 参数 | 与 Claude 模型协议结合最紧密；但 `defer_loading` 依赖特定厂商 API。 |
| **Pi** | 极简 4 工具核心 + 渐进式披露与原生 MCP | 上下文洁净度与可组合性标杆；更偏向 JS 扩展工作流。 |
| **Codex CLI** | 精简核心 + OpenAI Responses `tool_search` 与 `defer_loading` | 与 Responses API 契合度高；绑定 Responses 语义且缺少单工具钉死能力。 |
| **OpenCode** | 多供应商支持 + 按 Agent / MCP 服务粒度开关工具 | 跨模型灵活、心智直接；偏向手动启停，默认缺少缓存锁定式的延迟代理。 |
| **San** | 7 工具极简核心 + 供应商无关的 `ToolSearch`/`ToolCall`（Proxy & Promote）+ 冷启动锁定 + `★ direct` 钉死 | 在 Anthropic / OpenAI / Gemini 及各类兼容网关上一致保持热缓存；首次调用延迟工具会多一跳检索。 |

这些实践给了我们两条非常清晰的启发：**Pi** 验证了极简默认核心的威力，**Claude Code** 和 **Codex CLI** 验证了按需 `ToolSearch` 远胜于人工开关。对于一个多供应商的终端 Coding Agent 来说，真正缺的那块拼图，是在**不依赖任何厂商私有参数**、也**不污染标准 `mcp.json`** 的前提下，同时做到极简前缀与缓存稳定。

## 我们在 San 里的解法

在我们开发终端原生、多模型供应商的 Coding Agent——**[San](../../README.md)** 时，通过回放真实会话追踪，直接撞上了这堵墙。最终，我们把工具加载与 MCP 架构收敛到两条互相咬合的原则：**先把默认前缀缩到最小，再在缓存温热期间把它冻住。**

### 从 7 个工具出发，而不是 50 个

San 不再把内置工具和 MCP 工具当成两套割裂的系统。所有工具共享同一套三态模型（`direct`、`deferred`、`off`），每次会话都从极简核心起步：

- 第 1 轮只直接暴露 7 个高频核心工具（`Read`、`Edit`、`Write`、`Bash`/`PowerShell`、`Skill`、`AskUserQuestion`、`Subagent`）。
- 可选内置工具（`WebFetch`、`WebSearch`、`Peer`、`GenerateImage`）默认进入 `deferred`，启动时在 `req.Tools` 中占 `0` token。
- MCP 服务默认走 `auto`：只挂了几个小工具时直接直载、零多余步骤；一旦启用的 MCP 工具总数超过 `15` 个，或占用超过当前模型上下文窗口的 `5%`，自动切换为延迟加载。

所有策略全部落在 `settings.json`，`mcp.json` 保持 100% 标准。全局模式（`auto` / `deferred` / `direct`）对内置可选工具和 MCP 工具保持统一语义，而单工具覆盖始终优先级最高——即便整场会话处于延迟模式，也能把某个高频 MCP 工具钉死为 `★ direct`。

### 默认 Proxy 保缓存，按需提供 Promote

工具延迟加载后，模型会在需要时通过 `ToolSearch` 按需检索 schema。真正决定缓存命运的分岔口在下一步：**查到 schema 之后怎么调用？**

如果让 `ToolSearch` 把新查到的 schema 动态塞进 `req.Tools`（**Promote 模式**），模型下一轮确实可以用原生函数名直调——代价是立刻击穿前缀缓存。如果改用固定不变的 `ToolCall` 代理承接执行（**Proxy 模式**），新查到的 schema 只停留在对话轮次的工具结果里，`req.Tools` 始终一字不变：

```text
San 锁定暴露策略（默认 Proxy 模式）
  第 1 轮：[System] [7 核心 + ToolSearch + ToolCall] [紧凑工具名清单] [User 1] ──▶ 写入缓存
  第 2 轮：（第 4 个 MCP 服务后台连上 -> 自动归入 ToolSearch，不改 req.Tools）
          [System] [7 核心 + ToolSearch + ToolCall] [User 1..2]                 ──▶ 命中缓存
  第 5 轮：模型调 ToolSearch("github pr") -> ToolCall("mcp__github__list_prs")
          [System] [7 核心 + ToolSearch + ToolCall] [User 1..5]                 ──▶ 命中缓存
```

因此 San 把 **Proxy** 设为默认，同时把 **Promote** 保留为可一键切换的策略。为了堵上最后一个缓存漏洞，San 还在冷启动时**锁定**有效暴露集：在 `auto` 模式下，如果第 1 轮开始时仍有 MCP 服务正在后台握手，San 会提前锁定为 `deferred`，杜绝后连上的服务中途破坏缓存；会话中途修改的策略也会立刻持久化，直到下一个自然缓存边界（`/compact`、切换物理模型、`/clear` 或新会话）再统一切换。

### 管住 MCP 在 schema 之外的三种溢出风险

把 `req.Tools` 瘦下来并锁住之后，生产环境里还有三个次生问题必须一起收口：

1. **单次超大返回值。** 一个嘈杂的 MCP 接口照样可能一次吐出 120 KB JSON。San 对所有 `mcp__*` 输出（无论直载还是经 `ToolCall` 代理）统一施加 `24 KB` 上限，超出部分替换为无损结构化 JSON 预览与落盘路径，让模型按需读取细节。
2. **子代理继承膨胀。** 派一个子代理去搜代码，不应该把父会话挂的 40 个 MCP 工具全带过去。通用子代理默认省略父会话已延迟的 MCP 服务，专用子代理再通过 `mcp__<server>__*` 通配符显式放行。
3. **远端技能信任边界（SEP-2640）。** 支持 `io.modelcontextprotocol/skills` 扩展的 MCP 服务可以随工具分发团队流程。San 将远端技能以**最低优先级**接入动态技能目录 reminder——本地用户/项目技能永远优先，静态 system prompt 绝不改动；拉取正文与参考资源时强制执行 fail-closed 字节数与 SHA-256 摘要校验，任何不一致都在进入模型上下文前直接拦截。

## 这个取舍付出了什么代价，为什么值得

Proxy 模式并非零成本。一个延迟工具在会话里第一次被用到时，需要多走一次 `ToolSearch`；通过 `ToolCall(name, arguments)` 调用，也比顶级原生函数签名多了一层间接封装。

但在真实编码会话里，这笔交易几乎立刻回本。绝大多数轮次根本不会触碰 90% 已挂载的 MCP 服务；偶尔需要查一次 Linear 或 Sentry 时多花一次极轻的检索，远远便宜于每轮白付 15,000 个 schema token——更便宜于在调试到第 15 轮时击穿一份 60,000 token 的热缓存。而对于确实每轮都离不开的某个外部工具，把它钉死为 `★ direct`，连这唯一一次检索也省掉了。

**一句话总结：** 工具扩展从来不只是上下文长度问题，本质上是前缀稳定性问题。把默认前缀压到最小、在缓存温热期间把它冻住、把按需发现留在对话体内而不是去改写请求头，才能在所有模型供应商上同时拿到低成本与稳定体验。

## 参考资料

- Anthropic — [Introducing advanced tool use on the Claude Developer Platform](https://www.anthropic.com/news/advanced-tool-use)（`ToolSearch` 与 `defer_loading`）
- Model Context Protocol — [MCP 规范](https://modelcontextprotocol.io/)（含 SEP-2640 Skills over MCP）
- Pi — [badlogic/pi-mono](https://github.com/badlogic/pi-mono)
- OpenAI Codex CLI — [openai/codex](https://github.com/openai/codex)
- OpenCode — [anomalyco/opencode](https://github.com/anomalyco/opencode)
- San — [工具按需加载、ToolScript 与 MCP 技术文档](../features/tool-loading-and-mcp.zh.md) · 系列下篇：[别让大模型当 JSON 管道](toolscript-code-mode.zh.md)
