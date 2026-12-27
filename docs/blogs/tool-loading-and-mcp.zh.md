# 只在需要时进入上下文：San 的按需工具加载与 MCP 管理

[English](tool-loading-and-mcp.md) · 系列下一篇：[ToolScript（Code Mode）沙箱编排](toolscript-code-mode.zh.md)

给 Coding Agent 接上三四个 MCP 服务（GitHub、Linear、Sentry、数据库工具……）后，还没开始写第一行代码，上下文就已经先被吃掉一大截：五六十个工具 schema 全部塞进 `req.Tools`，每轮对话白白消耗 12,000–20,000 token——哪怕你只是让它用 `Read` 和 `Edit` 改一个拼写错误。更隐蔽的问题是：一旦某个服务在第 2 轮才连上，或者对话中途工具列表发生变化，模型供应商的 Prompt Cache 会瞬间失效，整段历史上下文被迫重新计费。

San 的工具按需加载与 MCP 管理体系瞄准三个目标：**首轮极轻、全供应商通用且稳定命中 Prompt Cache、同时保持 `mcp.json` 100% 标准格式。**

## 一眼看清省掉了多少 token

以一个挂载 3 个 MCP 服务（约 45 个外部工具）的工作区为例，对比第 1 轮送进 `req.Tools` 的内容：

```text
传统全量直载
  11 个内置工具 + 45 个 MCP 工具  ──▶  每轮固定消耗 ~16,400 schema tokens
  第 2 轮新连上 MCP 服务          ──▶  req.Tools 变化 ──▶ Prompt Cache 失效

San 按需延迟加载（默认 "auto" 策略）
  7 个核心内置工具                ──▶  ~3,100 schema tokens（Read/Edit/Write/Bash/Skill/Ask/Subagent）
  4 个可选内置 + 45 个 MCP 工具   ──▶  启动占 0 schema tokens（仅紧凑 reminder 列出工具名）
  ToolSearch + ToolCall 代理      ──▶  整个会话 req.Tools 字节级不变，缓存持续命中
```

随时在终端输入 `/context`，就能看到直载工具实际消耗的 token 与延迟加载省下的 token 账本。

## 两种延迟执行模式：Proxy 与 Promote

当模型需要调用某个延迟工具（无论是内置的 `WebSearch`、`Peer`，还是外部的 `mcp__github__list_prs`）时，先通过 `ToolSearch` 检索；接下来的执行方式在 `/tools` → `Policy` 一键切换：

```text
  Proxy 模式（默认 —— 跨所有供应商稳定保缓存）
    Model ──▶ ToolSearch("github pr") ──▶ 在工具结果中返回匹配 schema
    Model ──▶ ToolCall("mcp__github__list_prs", args) ──▶ PermissionGate ──▶ MCP 服务
    效果：整个会话期间 req.Tools 从不改动，Prompt Cache 零抖动

  Promote 模式（免代理直调）
    Model ──▶ ToolSearch("github pr") ──▶ 将命中的 schema 直接展开进 req.Tools
    Model ──▶ 下一轮直接调用 mcp__github__list_prs(args)
```

- **统一三态控制**：所有内置工具与 MCP 工具共用一套开关（`● direct` ⇄ `◐ deferred` ⇄ `○ off`）。即使全局处于延迟模式，也能把高频 MCP 工具单独钉死为 `★ direct`；想一次性全部直载时，只需把 `Tool loading` 切到 `direct`。
- **缓存边界锁定**：会话中途在 `/tools` 修改策略会立即落盘并标出 `*` 待生效，直到下一次自然缓存边界（`/compact`、切换物理 `/model`、`/clear` 或新会话）才统一切换，绝不中途击穿缓存。

## 两个各司其职的终端面板：`/tools` 与 `/mcp`

管理工具策略和管理 MCP 连接是两件事，San 把它们拆成两个等高、零抖动的原生卡片面板：

### `/tools`：统一工具开关与加载策略

```text
╭──────────────────────────────────────────────────────────────────────────────────────╮
│  ⚒ Tools   Loading: auto (MCP direct) · ToolCall proxy · Code Mode on                │
│                                                                                      │
│    TOOLS      POLICY                                                                 │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│                                                                                      │
│  ▎ Tool loading                                                            ‹ auto ›  │
│      ↳ MCP tools limit                                                   15 tools    │
│      ↳ MCP context limit                                              5% (~10.0k)    │
│    ToolSearch                                                  proxy (+ ToolCall)    │
│    ToolScript (Code Mode)                                                      on    │
│                                                                                      │
│  ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄  │
│    Defer optional built-ins (WebSearch, WebFetch, Peer, GenerateImage) and           │
│    auto-defer MCP tools above the limits below.                                      │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│  ↑/↓ navigate · ←/→ or Enter adjust · Tab Tools · Esc close                          │
╰──────────────────────────────────────────────────────────────────────────────────────╯
```

### `/mcp`：搜索、添加、连接，以及展开查看每个服务的全部能力

`/mcp`（`Servers` | `Add`）支持实时搜索服务、在面板内直接添加 `stdio` / `http` / `sse` 服务（支持粘贴与工作区信任校验）、异步连接与随时取消连接；在任意服务上按 **`Enter`**（或 `→`），可以直接展开查看它暴露的全部 Tools、Skills、Prompts、Resources 与完整报错：

```text
╭──────────────────────────────────────────────────────────────────────────────────────╮
│  ⬡ MCP Servers  ›  demo                                                              │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│                                                                                      │
│    ● connected  ·  project  ·  stdio · python3 /tmp/demo-sep2640/mock_mcp.py         │
│                                                                                      │
│    TOOLS (1)                                                                         │
│  ▎   ● ping                                                           direct · ~80   │
│    SKILLS (1)                                                                        │
│      ◆ deploy-check                                    /demo:deploy-check · 1 file   │
│    PROMPTS (1)                                                                       │
│      ⌘ check-release                             /mcp__demo__check-release · 1 arg   │
│    RESOURCES (1)                                                                     │
│      ◇ checklist.md                text/markdown · skill://demo/deploy-check/refe…   │
│                                                                                      │
│  ┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄  │
│    Tools · ping  (direct · ~80)                                                      │
│    Ping the demo MCP server and return a timestamped pong response.                  │
│  ──────────────────────────────────────────────────────────────────────────────────  │
│  ↑/↓ browse · Ctrl+R reconnect · Ctrl+D disconnect · Ctrl+X remove · ←/Esc back      │
╰──────────────────────────────────────────────────────────────────────────────────────╯
```

## Skills over MCP（SEP-2640）：先校验完整性，再交给模型

仅有工具还不够，团队经常希望把运维清单、发布规范等流程随 MCP 服务一起分发。San 实现了 **SEP-2640（Skills over MCP）**，同时坚持严格的零信任校验：

```text
  MCP 握手 ──▶ skills/list ──▶ 以最低优先级 ScopeMCP 接入 ProviderSkillsDirectory reminder
                               （本地用户/项目技能永远优先，静态 system prompt 不变）
                                           │
  触发调用（/<server>:<skill>）─────────────▼
    skills/get & ReadMcpResource ──▶ 强制校验字节大小与 SHA-256（fail-closed，上限 2 MiB）
                                 ──▶ 校验通过后才将正文交给模型
```

远端技能会直接出现在 `/skills` 中，支持跨重连持久化开关，也可以随时输入 `/<server>:<skill>` 显式调用。

## 不进交互界面也能直接调试 MCP

开发或排查 MCP 服务时，可以直接用 CLI 检视实时 schema、token 估算并单点调工具：

```bash
# 查看所有服务的实时工具、token 估算、SEP-2640 技能与提示词
san mcp tools
san mcp tools demo --schema

# 直接从终端调用单个 MCP 工具
san mcp call toolbox calc '{"expr":"(12+8)*3"}'
```

## 下一步：多工具编排与结果减负

按需加载解决了启动时的 **schema 膨胀**；当工作流需要串联几十次工具调用、过滤大体积 JSON 时，请继续阅读系列下一篇：[ToolScript（Code Mode）：在 Wasm 沙箱里编排多工具，把 40 KB 噪声挡在上下文之外](toolscript-code-mode.zh.md)，或查阅[完整技术参考](../features/tool-loading-and-mcp.zh.md)。
