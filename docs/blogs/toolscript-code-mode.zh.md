# 别让大模型当 JSON 管道

[English](toolscript-code-mode.md) · 系列上篇：[工具越多越贵，根源在缓存](tool-loading-and-mcp.zh.md)

解决了启动阶段的 schema 膨胀之后，第 1 轮请求确实轻快了。但只要 Coding Agent 开始跑真实的多步 MCP 工作流，第二笔更隐蔽的账很快就会占满上下文窗口。

这次吃掉空间的不再是工具**定义**，而是源源不断的**中间工具结果**。

想象一个再常见不过的日常请求：“帮我扫一遍仓库里 20 个开放 PR，挑出超过 24 小时没人动且 CI 失败的，把关联的 Linear Issue 标成 blocked，最后给我两行结论。”

在经典的单步工具循环里，大模型被迫在各个接口之间充当一条昂贵的 JSON 管道：

```text
传统单步工具循环
  第 1 轮：list_prs        ──▶  42 KB 原始 PR 列表灌进上下文
  第 2 轮：6× get_checks   ──▶  18 KB CI 日志灌进上下文
  第 3 轮：2× update_issue ──▶   4 KB 返回值
  第 4 轮：输出两行结论
  代价：4 次 LLM 往返 · 约 64 KB 瞬态噪声滞留在上下文中反复计费

沙箱编排（Code Mode）
  第 1 轮：1 段异步 JS     ──▶  60 KB 数据全部在沙箱内过滤与关联
                           ──▶  只有命中的 2 行结果（380 字节）进入上下文
  第 2 轮：输出两行结论
  代价：2 次 LLM 往返 · 中间上下文噪声降低 ~99%
```

按时间戳过滤数组、并发拉 6 个 CI 状态、用正则提取 `SAN-\d+`——这些都是完全确定的机械计算。把 60 KB 原始 JSON 喂给最贵的前沿推理模型，只为了跑一次 `.filter()`，本质上是在用最贵的算力干最便宜的活。

## 为什么 Shell 工具扛不起编排层

每个 Coding Agent 几乎都自带 Shell 工具（`Bash` 或 `PowerShell`），所以第一个问题很自然：*为什么不干脆让模型写一段 Python 或 `curl` 脚本？*

三条结构性边界决定了通用 Shell 并不是合适的编排原语：

- **Shell 脚本调不到已连接的 MCP 服务。** 让一段临时脚本自己去重建 stdio 传输、OAuth 鉴权或会话握手，等于彻底废掉了 MCP 的抽象。
- **Shell 脚本会抹平细粒度权限治理。** 把二十次读写混杂的工具调用包进一条黑盒 Shell 命令后，单工具权限规则与生命周期 Hook 根本无法逐条介入审批。
- **Shell 脚本的宿主权限过大。** 只是想把两个接口返回的 JSON 做一次关联筛选，完全不该授予脚本访问宿主文件系统、环境变量和裸网络的权力。

Coding Agent 真正需要的不是一个更强的 Shell，而恰恰相反：一个**零宿主权限的纯计算胶水层**——它对外界产生影响的唯一出口，就是回调 Agent 自己既有的工具注册表。

## 生态正在向 Code Mode 收敛

让 Agent 写一小段编排代码、而不是在多轮对话里来回倒腾原始 JSON——也就是社区常说的 **Code Mode**——正在从多个方向形成共识：

- **Cloudflare** 提出了 *Code Mode for MCP*，展示如何把庞大的 API 压缩进隔离 JS 运行时的 `search()` + `execute()`，用极少 token 覆盖数千接口并把中间数据留在沙箱内。
- **Anthropic** 推出了 *Programmatic Tool Calling* 与 *Code Execution with MCP*，让模型在沙箱容器里编排工具调用、先过滤掉大体积响应再交回上下文。
- **Pi** 把轻量级的 QuickJS *Codemode* 直接带进了本地 Coding Agent，不依赖云端容器就能完成低开销的工具组合。
- 相比之下，**Codex CLI**、**OpenCode** 等主流开源引擎在多步脚本编排上目前仍主要依赖本地 Shell 工具（如 `Bash`）——处理本地文件很顺手，却无法复用已连接的 MCP 会话，也难以对内部每次工具调用做细粒度权限拦截。

## 我们在 San 里的实现：`ToolScript`

在终端原生、多模型供应商的 Coding Agent——**[San](../../README.md)** 中遇到这个瓶颈后，我们引入了 **`ToolScript`**，也就是 San 的按需开启版 Code Mode。

一旦把问题收敛成“挡在 San 既有工具注册表前面的确定性计算层”，运行时选型就变得非常清晰。

我们把 **QuickJS-NG** 嵌进了纯 Go 实现的 **`wazero`** WebAssembly 运行时。这个选择同时兑现了两条我们不愿妥协的底线：默认自带硬件级内存、文件系统与网络隔离，而且**零 CGO、零外部运行时依赖**。`san` 在 macOS、Linux、Windows 上继续保持单文件静态二进制分发，不需要用户额外装 Node.js、Python 或 Docker。

沙箱里的 ES2023 异步 JavaScript 只能看到 **3 个**宿主原语：`tools.search(query?)`、`await tools.call(name, args)` 和 `console.log(...)`。因为 `tools.call` 直接路由回 San 统一的工具注册表（而不是只服务 MCP 的旁路客户端），同一段脚本可以自由混编 **MCP 工具与内置工具**（`Read`、`Edit`、`Bash` 等），`Promise.all(...)` 直接映射到 Go goroutine 并发扇出，JSON 响应也会在进入脚本前自动解析。

## 两道独立防线，绝不绕开权限门禁

让大模型现场写编排脚本，前提是它永远不可能变成绕开审批规则的后门。`ToolScript` 把“计算”和“权力”用两道独立的墙彻底分开：

```text
  ┌────────────────────────────────────────────┐
  │   QuickJS-NG（wazero Wasm 沙箱隔离层）     │
  │   ✗ 无文件系统  ✗ 无环境变量  ✗ 无裸网络    │
  │   （32 MiB 内存 · 512 KiB 栈 · 60s 超时）  │
  └─────────────────────┬──────────────────────┘
                        │  tools.call(name, args)
                        ▼
  ┌────────────────────────────────────────────┐
  │          San 宿主工具编排与权限层          │
  │   1. 禁止递归（屏蔽 ToolScript/ToolCall）   │
  │   2. 执行 PreToolUse Hook                  │
  │   3. 经过 PermissionGate（放行/拒绝/审批） │
  │   4. 调用真实工具（MCP 或内置工具）         │
  │   5. 执行 PostToolUse Hook + 24 KB 截断    │
  └────────────────────────────────────────────┘
```

第一道 Wasm 墙锁死计算与资源上限（`60s` 超时、最多 `30` 次调用、`8` 路并发、`32 MiB` 内存、`512 KiB` 栈、`16 KiB` 日志、`24 KB` 输出截断）；第二道宿主墙保证脚本里任何一次写操作（无论是修改 Linear Issue、`Edit` 还是 `Bash`）都触发与直接调用完全一致的权限弹窗与 Hook——绝无静默提权的可能。

## 这个取舍的代价，以及为什么默认关闭

Code Mode 并不是放之四海而皆准的银弹。在探索式调试场景里——读一个文件、根据看到的内容临时调整下一步思路——普通的单步工具调用反而更直接、更灵活；多暴露一个编排工具本身也会增加一份 schema 开销，简单的单次查询写成脚本反而画蛇添足。

因此 `ToolScript` 在 San 中**默认关闭、按需开启**。日常改代码继续保持极简；当你的工作流涉及批量 MCP 巡检、多文件聚合筛选或并发扇出时再打开它，让模型把力气花在判断和决策上。

**一句话总结：** 大模型应该负责决定**编排什么**，而不是在两个接口之间充当 JSON 管道。

## 参考资料

- Cloudflare — [Code Mode: the better way to use MCP](https://blog.cloudflare.com/code-mode/) & [Code Mode: give agents an entire API in 1,000 tokens](https://blog.cloudflare.com/code-mode-mcp/)
- Anthropic — [Code execution with MCP for efficient agents](https://www.anthropic.com/news/code-execution-with-mcp) & [Introducing advanced tool use](https://www.anthropic.com/news/advanced-tool-use)
- Pi — [badlogic/pi-mono](https://github.com/badlogic/pi-mono)
- OpenAI Codex CLI — [openai/codex](https://github.com/openai/codex) · OpenCode — [anomalyco/opencode](https://github.com/anomalyco/opencode)
- San — [工具按需加载、ToolScript 与 MCP 技术文档](../features/tool-loading-and-mcp.zh.md) · 系列上篇：[工具越多越贵，根源在缓存](tool-loading-and-mcp.zh.md)
