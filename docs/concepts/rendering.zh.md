# 渲染机制：组件树 → 终端帧

> English version: [`rendering.md`](rendering.md)

[`data-flow.zh.md`](data-flow.zh.md) 的姊妹篇。数据流讲输入和后台事件如何
改变状态；本文讲 `tui-go` 如何把持久化组件树渲染成终端屏幕上的每一帧。

## 心智模型：容器布局 + `tui.Node` 缓存叶子 + 行级差量渲染

San 的交互式外壳运行在 [`github.com/genai-io/tui-go`](https://github.com/genai-io/tui-go)
之上——这是一个面向流式 AI Agent CLI 设计的轻量级、行级差量终端 UI 引擎，提供两种
屏幕模式（`--tui-mode fullscreen|inline`）：

- **Fullscreen（默认）** —— 在备用屏幕（alternate screen）中运行，原生支持鼠标滚轮、
  选区复制、页内搜索和流畅滚动；退出时通过 `ExitDumpTranscript` 将已渲染的对话记录
  干净输出回主终端缓冲区，不丢失历史。
- **Inline（`--tui-mode inline`）** —— 直接在主终端内联渲染，不切换备用屏幕，与全屏
  模式共享同一套声明式 `View` 组件树。

无论哪种模式，界面上的每个元素都实现 `tui.Component`（`Render(ctx, width) []string`），
清晰分为上下两层：

- **上层容器**（`Box`、`Stack`、`ScrollView`、`List`）：负责排版、尺寸约束、条件显隐、
  滚屏与视口虚拟化。
- **下层有状态叶子组件**：内嵌 `tui.Node`，状态变更时主动调用 `Changed()`（或
  `Invalidate()`）标脏并 O(1) 通知所属 `tui.List`；未变更节点直接命中
  `Node.Cache(ctx, width, build)`（以 `(width, theme.Version)` 为键），跳过重算。

渲染成帧时，`tui.App` 将本帧 `nextScreen` 与上一帧 `prevScreen` 逐行比对：内容相同
的行不输出任何字节，仅将变化行以 `ESC[<row>;1H` + `ESC[2K` + 新内容包裹在单次
DEC 2026 同步输出（`\x1b[?2026h ... \x1b[?2026l`）中刷给终端。即使某节点增高导致
相邻行位移，也只重刷位移后的终端行，内存里未变动的节点仍直接命中缓存。

### 声明式视图树（`internal/app/tui/view.go`）

`tui-go` v0.6 通过四个正交容器（`Box`、`Stack`、`ScrollView`、`List`）与链式尺寸、
滚动、可见性修饰器组装整个屏幕布局：

```
Root (tui.VStack)
 ├── Transcript (tui.ScrollView).PinBottom().Primary().Fill()
 │     └── Document (tui.List —— 虚拟化 O(viewport))
 │           ├── chat.Welcome
 │           ├── chat.UserMessage
 │           ├── chat.AssistantMessage（思考 + widget.Markdown）
 │           ├── chat.ToolCall        （随时就地折叠/展开）
 │           ├── chat.Annotation      （记忆 / 摘要 / 系统旁注）
 │           ├── chat.BtwCard
 │           └── chat.ContextUsageView
 └── Dock (tui.VStack).Min(1)
       ├── tui.Box(chat.QueuePreview).WhenSize(...)         （有排队消息且无 Prompt）
       ├── tui.Box(chat.Tracker).WhenSize(...)              （有任务且高度 >= 16）
       ├── tui.Box(chat.Suggestions).WhenSize(...)          （/ 命令与 @ 文件补全）
       ├── tui.Box(chat.WaitIndicator).WhenSize(...)        （呼吸等待/重试/更新提示）
       ├── tui.Box(chat.Separator).Fixed(1)
       ├── Prompt (*tui.BoxView).When(Active)           （贴底审批 / 提问 / 密钥）
       ├── tui.Box(chat.Composer).Min(1).Max(8).When(...)   （!Prompt.Active）
       ├── tui.Box(chat.Separator).Fixed(1)
       ├── tui.Box(chat.StatusBar).Min(1)                   （模型、思考深度、用量、配额、模式）
       └── tui.Box(chat.GitBar).WhenSize(...)               （已开启且高度 >= 10）
```

居中功能面板（`/models`、`/resume`、`/settings`、`/reflect`、`/tasks`、`/memory`、
`/tree`、`/mcp`、`/plugin`、`/skills`、`/agents`、`/persona`、`/autopilot`）使用
`tui.Box(...).Border(tui.BorderRounded).Pad(...)`（`internal/app/tui/overlay/panel.go`）
绘制圆角卡片，并通过 `engine.ShowOverlay(...)` 悬浮在 `Root` 之上。阻断式人机交互提示
（`overlay.Approval`、`overlay.Question`、`overlay.Secret`）挂载在 `View.Prompt`
（`*tui.BoxView`）中，保持上方对话记录和 `chat.Tracker` 持续可见。

## 虚拟化、缓存、窗口缩放与实时换肤

- **虚拟化 `tui.List`、压缩章节线与有界对话窗口**：`View.Document` 仅切片渲染当前
  视口可见行，流式输出单帧开销为 O(log N + viewport)。上下文压缩以可折叠的水平章节
  分割线（`chat.CompactBoundary`，点击或按 `Ctrl+O` 可展开查看清理后的摘要）呈现：
  手动 `/compact` 直接清空压缩前的已落定节点开启新章节，自动压缩则保留一小段最近
  上下文便于视觉衔接。`ModeFullscreen` 下还通过滞回窗口分批裁剪最老的已落定节点
  （保护活跃节点、滚屏位置与活跃选区/搜索），`ModeInline` 则避免中途裁剪破坏原生
  scrollback。完整历史始终保存在会话日志中；`/resume` 与 Desk 成员页仅重放尾部窗口，
  并直接使用工具结果预览文本而不再将落盘大文件读回内存。
- **落定消息释放 Markdown 缓存**：`AssistantMessage` 与 `SideNote` 仅在流式输出期间
  保留块级 Markdown 缓存，消息落定后立即释放，历史消息仅保留 `tui.Node` 最终行缓存，
  缩放或切换主题时按需临时重排。
- **实时缩放重排**：终端尺寸变化时，`tui-go` 将新宽度传入可见节点。由于 `Node.Cache`
  以 `(width, theme.Version)` 为键，Markdown 表格、段落、代码块和 diff 均按新宽度
  就地重排，不再受不可变原生 scrollback 的历史换行残留困扰。
- **深浅主题热切换**：`tui-go/theme`（色板定义于 `chat/palette.go`）支持 OSC 11 /
  Mode 2031 终端深浅背景自动检测；调用 `engine.SetTheme(...)` 递增主题代次，所有可见
  节点（含历史消息、代码高亮和 diff）立即生效。
- **就地折叠/展开（`Ctrl+O`）**：每个 `chat.ToolCall` 维护独立的展开状态与行缓存，
  切换时就地失效并重绘，无需重建历史缓冲。

## Markdown 与零依赖代码高亮

`chat.AssistantMessage` 通过 `tui-go/widget.Markdown` 结合内置零依赖高亮器
`chat.HighlightCodeBlock`（`internal/app/tui/chat/code_highlight.go`）渲染正文：

- `widget.Markdown` 按已闭合块缓存渲染结果，流式输出仅重解析末尾未闭合块，保持 O(1)。
- 代码块中的字面制表符统一展开为 4 空格，避免终端 tab stop 与 `tui-go` 列宽计算偏移。
- 文本换行通过 `internal/app/tui/chat/wrap.go` 与 `github.com/charmbracelet/x/ansi` 按
  Unicode 显示宽度（兼容 CJK 宽字符）断行。
- 内联图片由 `chat.Image`（`internal/app/tui/chat/image.go`）渲染，自动检测 Kitty /
  iTerm2 / Sixel 协议（并尊重 `SAN_IMAGE_PROTOCOL`）。

## 思考过程展示

推理内容受 `thinkingDisplay` 配置控制（见 [configuration.md](../guides/configuration.md)）：

| 取值 | 流式与落定展示 |
| --- | --- |
| `full`（默认） | 在回答上方展示完整思考正文 |
| `collapsed` | 收起为单行 `Thought for 3.2 s`（流式期间显示 `Thinking…`） |
| `hidden` | 完全不渲染 |

每个 `chat.AssistantMessage` 都保留完整思考文本与耗时；在 `/settings` 修改或切换模式时，
已有历史消息会立即就地刷新。

## 工具调用与结果块

`chat.ToolCall` 按领域拆分在 `internal/app/tui/chat/` 中：

- `tool.go` —— `ToolCall` 节点、生命周期（运行中/完成/失败/取消）、缓存与展开分发。
- `tool_header.go` —— 状态点、工具标题、单行摘要与耗时。
- `tool_shell.go` / `tool_shell_syntax.go` —— 连续 `CommandBg` 背景的 `$` 命令块、Shell
  语法着色、滚动尾部 `bashPreviewLines` 输出预览与精确省略计数（`│ … (28)`）。
- `tool_diff.go` —— `Edit` / `Write` 带行号内联 diff、红绿语义底色、`+N`/`-M` 增删汇总与
  `new file · +N lines`。
- `tool_agent.go` / `envelope.go` —— 子 Agent 启动身份、实时活动进度、完成回执、入站 Group/Desk 信封与
  `Peer` / `Subagent(continue)`（`Queued` / `Resumed`）紧凑行。
- `tool_memory.go` —— `✢ Memory` 召回与更新展示。
- `tool_generic.go` —— `Read`、`Glob`、`Grep`、`WebSearch`、`WebFetch`、`Skill` 及 MCP
  工具的结构化摘要与展开视图。

```
● Read(src/foo.go)                      ← 工具名 + 摘要参数
  └ 128 lines                          ← 折叠后的结果摘要
● Bash (run the tests)
    $ cd web                           ← 仅命令首行带 "$"
      npm test
  │ ✓ src/foo.test.ts (12)             ← 滚动尾部 bashPreviewLines
  │ ✓ src/bar.test.ts (8)
  └ ✓ src/bar.test.ts (8)
```

## 生产渲染与交互契约

- **命令块与 Diff 表面**：命令输入采用与审批预览共享的连续矩形 `CommandBg` 表面（两列
  外缩进 + 两列内边距）。`Edit` / `Write` diff 与结果行 `  └` 对齐同一两列外缩进，带行号
  `-`/`+` 保留红绿底色，长行换行不捏造行号；新文件显示 `└ new file · +29 lines`
  （单数 `line`，空文件 `0 lines`），无变更显示 `no changes`。
- **子 Agent 身份与回执**：子 Agent 从启动到完成保持统一身份标识。前台完成直接以有界
  结果文本替换实时活动，不追加多余 `Completed` 行；后台启动只显示交接回执
  （`└ Background`），最终结果随后作为单条简洁通知呈现。`Peer` / `Subagent(continue)` 紧凑行就地显示
  `Queued` 或 `Resumed`，展开后保留原文。
- **推理等待指示器**：`chat.WaitIndicator` 位于输入框分割线上方（当任务条可见时右对齐
  合入 `≣ Tasks` 标题行），绝不混入对话记录。常规 `✦ On it · 17s` 会向可见的排队消息或
  任务条让位；真实静默满 30 秒后显示 `Waiting for model`；真实重试显示 `Retrying · attempt N`。
  贴底审批/提问期间隐藏前台等待行。
- **任务追踪条（`chat.Tracker`）**：最多展示 8 条活跃项与溢出汇总，按「进行中 → 失败/中断
  → 待执行 → 已完成计划项」排序并保持原始展示顺序；已通告的异常子任务在右侧汇总为
  `/tasks · N failed`。
- **审批提示（`overlay.Approval`）**：以可读名称展示操作（如 `codegraph · explore (MCP)`
  而非原始工具名），省略套话，仅子 worker 请求附带模式与工作目录。选项按资格列出
  **Allow once**、**Allow for session**、**Always allow (project)** 与 **Deny**（子 worker
  仅提供 `OnceOnly`），更宽范围的授权需先确认精确作用域再将精确 `AllowRules` 写入
  `.san/settings.local.json`。
- **底栏（`chat.StatusBar` 与 `chat.GitBar`）**：状态栏以 ` · ` 分隔模型、思考深度、上下文
  用量、订阅配额（Copilot / ChatGPT）与临时提示，窄屏下按优先级裁剪；开启 Git 栏时，
  `GitBar` 在状态栏下方异步刷新。

## 文件指路

| 关注点 | 文件 |
| --- | --- |
| 声明式屏幕视图 | [`internal/app/tui/view.go`](../../internal/app/tui/view.go) |
| 主题色板与深浅 token | [`internal/app/tui/chat/palette.go`](../../internal/app/tui/chat/palette.go) |
| 欢迎页、用户/助手消息 | [`internal/app/tui/chat/welcome.go`](../../internal/app/tui/chat/welcome.go)、[`message.go`](../../internal/app/tui/chat/message.go) |
| 零依赖代码语法高亮 | [`internal/app/tui/chat/code_highlight.go`](../../internal/app/tui/chat/code_highlight.go) |
| 工具调用、Shell、Diff、记忆、子 Agent 块 | [`internal/app/tui/chat/tool.go`](../../internal/app/tui/chat/tool.go)、[`tool_shell.go`](../../internal/app/tui/chat/tool_shell.go)、[`tool_diff.go`](../../internal/app/tui/chat/tool_diff.go)、[`tool_agent.go`](../../internal/app/tui/chat/tool_agent.go) |
| 旁注、Recap、`/btw`、`/context` | [`internal/app/tui/chat/annotation.go`](../../internal/app/tui/chat/annotation.go)、[`recap.go`](../../internal/app/tui/chat/recap.go)、[`btw.go`](../../internal/app/tui/chat/btw.go)、[`context_usage.go`](../../internal/app/tui/chat/context_usage.go) |
| 底部 Dock：输入框、队列、任务、等待、状态、Git | [`internal/app/tui/chat/composer.go`](../../internal/app/tui/chat/composer.go)、[`queue.go`](../../internal/app/tui/chat/queue.go)、[`tracker.go`](../../internal/app/tui/chat/tracker.go)、[`wait.go`](../../internal/app/tui/chat/wait.go)、[`status_bar.go`](../../internal/app/tui/chat/status_bar.go)、[`git_bar.go`](../../internal/app/tui/chat/git_bar.go) |
| 贴底提示与居中浮层 | [`internal/app/tui/overlay/`](../../internal/app/tui/overlay/) |
