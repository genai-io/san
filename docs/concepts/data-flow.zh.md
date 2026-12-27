# 数据流转：输入 → Agent → 渲染

> English version: [`data-flow.md`](data-flow.md)
>
> 姊妹篇：[`rendering.zh.md`](rendering.zh.md) ——
> 渲染输出如何组装（`tui-go` 声明式布局、虚拟化 `tui.List`、Markdown 管线、工具块）。

一次按键（或一次 cron 触发、一条后台任务完成通知）如何穿过 `tui.Host`，
最终变成 slash 命令结果或 agent 回复呈现在终端里。

## 角色

交互式 TUI 运行在 [`github.com/genai-io/tui-go`](https://github.com/genai-io/tui-go)
之上——这是一个面向流式 AI Agent CLI 设计的轻量级、行级差量终端 UI 引擎。三个核心
原语驱动所有控制流：

- **`tui.App`**（`h.engine`）—— 单线程终端事件循环与行级差量渲染器。所有 UI 组件
  状态变更都在这条唯一 UI goroutine 上执行。
- **`engine.Update(func() { ... })`** —— 线程安全的闭包队列，把后台 goroutine
  事件（agent outbox、工具进度、权限审批、cron、异步 hook、git 轮询、配额刷新）
  切回 UI 线程执行，并在 `tui.App` 的帧节流下自动合并渲染。
- **上层容器 + 内嵌 `tui.Node` 的缓存叶子组件** —— 上层容器（`Box`、`Stack`、
  `ScrollView`、`List`）负责布局与视口虚拟化；下层叶子 `tui.Component`
  （`chat.UserMessage`、`chat.AssistantMessage`、`chat.ToolCall`、`chat.Annotation`、
  `chat.Composer`、`chat.Tracker`、`chat.WaitIndicator`、`chat.StatusBar`、
  `chat.GitBar` 与 `overlay.*`）内嵌 `tui.Node`。状态变更时调用 `Changed()`（并
  O(1) 通知所属 `List`），未变动的叶子直接命中按 `(width, theme.Version)` 索引的
  `Node.Cache`。

```
   ┌────────────────────────────────────────────────────────────────┐
   │  输入源                                                        │
   │                                                                │
   │   键盘输入        slash 命令          cron        异步 hook     │
   │     │                 │                │              │        │
   │     ▼                 ▼                ▼              ▼        │
   │  Composer.OnSubmit → handleSlashCommand  inject*      drain*   │
   │     │                 │                │              │        │
   │     └─────────────────┼────────────────┴──────────────┘        │
   │                       ▼                                        │
   │         Host.dispatchTurnWithDisplay / SyntheticTurn           │
   │                       │                                        │
   │                       ▼ runtime.SendInput → core.Agent.Append  │
   └───────────────────────┼────────────────────────────────────────┘
                           │
   ┌───────────────────────┼────────────────────────────────────────┐
   │  Agent 循环           ▼                                        │
   │           ┌───────────────────────┐                            │
   │           │ Queue → LLM → Tool    │   ← 跑在后台 goroutine     │
   │           │      ↘     ↙          │                            │
   │           │       Outbox          │ → core.Event 事件流        │
   │           └───────────────────────┘                            │
   └───────────────────────┼────────────────────────────────────────┘
                           │
   ┌───────────────────────┼────────────────────────────────────────┐
   │  渲染                 ▼                                        │
   │      outbox 泵 goroutine → engine.Update(func() { ... })       │
   │                       │                                        │
   │                       ▼                                        │
   │      Host.applyOutboxEvent → 更新当前活跃的 chat.* 节点         │
   │                       │                                        │
   │                       ▼                                        │
   │      tui.App 行级差量渲染（DEC 2026 同步输出）                   │
   └────────────────────────────────────────────────────────────────┘
```

## Path A —— 文字输入

用户输入 `hello` 并按 **Enter**：

1. **`tui.App` 按键分发**：`tui-go` 按焦点与浮层栈自上而下分发按键：
   - 若存在居中浮层（`overlay.ModelPicker`、`overlay.Settings`、`overlay.ListPanel`
     等），浮层优先处理按键；`Esc` 或 `Ctrl+C` 关闭浮层且不清空输入框草稿。
   - 若 `View.Prompt` 中挂载了贴底提示（`overlay.Approval`、`overlay.Question`、
     `overlay.Secret`），由该提示接管输入。
   - `Host.handleGlobalKey` 处理全局快捷键（`Ctrl+C`、`Ctrl+T` 切换思考深度、
     `Ctrl+O` 折叠/展开工具输出、`Shift+Tab` 切换操作模式、`Alt+T` 显隐任务条、
     `Esc` 中断流式输出）。
   - 其余按键进入获得焦点的 `chat.Composer`，更新自动补全（`chat.Suggestions`），
     按 `Enter` 触发 `OnSubmit`。

2. **`Host.Submit(raw)`（`host_turn.go`）**：
   - 检查退出指令及 `UserPromptSubmit` hook（策略 hook 可阻止或改写输入）。
   - 写入持久化输入历史（`history.go` → `~/.san/history`）。
   - 若当前正在流式推理、上下文压缩或分支摘要中
     （`h.streaming || h.compacting || h.branchSummarizing`），
     普通消息会连同粘贴图片附件一起排入 `h.pendingQueue`，通过 `chat.QueuePreview`
     显示在底部 Dock 上方（排队期间仍支持 `↑` 撤回编辑和 `Ctrl+U` 清空）。
     普通用户消息会在下一个步骤边界（当前工具批次结束后、下一次模型推理前）默认
     mid-turn 注入；slash 命令仍等待回合结束；旁路命令（`/btw`、`/recap`、`/desk`）
     仍立即执行。
   - 否则分发 slash 命令（Path B）、`!` shell 命令，或通过 `dispatchTurnWithDisplay`
     发起新一轮 agent 对话：
     - 解析粘贴与文件引用的图片（`host_images.go`）。
     - 向 `View.Document`（`*tui.List`）追加一个 `chat.UserMessage` 节点。
     - 调用 `ensureRuntime()`（必要时启动并初始化 `runtime.Runtime`），再调用
       `runtime.SendInput(...)` → `core.Agent.Append`（非阻塞）。
     - 立即点亮 `WaitIndicator`，在首个 token 到达前提供响应反馈。

## Path B —— Slash 命令

用户输入 `/clear` 并按 **Enter**：

- `Host.Submit` 识别前导 `/` 并转交 `Host.handleSlashCommand`（`host_commands.go`）。
- 本地命令直接更新宿主或会话状态（例如 `/clear` 停止当前 runtime、关闭上一会话的
  hook 引擎，调用 `resetSessionScopedState()` 隔离 `sessionPerms`、`fileViews`、
  `fileCache` 与进行中的压缩/分支摘要任务，创建新草稿会话，清空 `View.Document`
  并追加 `chat.Annotation`）。
- 交互式面板（`/models`、`/resume`、`/settings`、`/reflect`、`/tasks`、`/memory`、
  `/tree`、`/mcp`、`/plugin`、`/skills`、`/agents`、`/persona`、`/autopilot`）
  通过 `engine.ShowOverlay(...)` 挂载对应的 `overlay.*` 组件。
- 提示词型命令（自定义 Markdown 命令、`/init`、`/loop`）展开提示词后
  经 `dispatchTurnWithDisplay(...)` 汇入 Path A。

## Path C —— 后台触发器与信箱

用户不打字时，以下生产者可异步产生事件：

| 生产者 | 运行位置 | 投递路径 |
| --- | --- | --- |
| Cron 定时任务 | `host_cron_group.go` 后台定时器 | 繁忙时排队，回合结束时作为新轮次注入 |
| 异步 hook 结果 | Hook 执行 goroutine（`host_background.go`） | `<hook-result>` 上下文 + 可选后续提示 |
| 子任务 / 后台 Shell 完成 | `task` 生命周期回调 → `mail.Send(mail.Main, ...)` | 经 `engine.Update` 投递给 `Host`；通知行立即显示，`<subagent-result>`（子 Agent）或 `<shell-result>`（Bash/PowerShell）进入主对话队列 |
| Desk/Peer 信箱与文件监听 | 后台 watcher（`host_desk_member.go`、`host_background.go`） | 经 `engine.Update` 回到 UI 线程 |

### 步骤边界与回合边界排空

在流式回合的步骤之间（`core.Config.OnStep` → `Host.drainMidTurnQueue`），
队头的普通用户输入会在当前工具批次结束后、下一次推理前直接注入对话（mid-turn steering）。

一轮对话结束（`core.TurnEnded` → `host_turn.go` 的 `finishStreaming`）或压缩/分支摘要
完成后，`drainIdleQueues()` 按优先级依次取下一条待执行项：

1. 排队中的用户输入（`h.pendingQueue`）—— 用户输入始终最高优先级（主动中断当前回合、
   压缩或分支摘要后也会立即排空）。
2. 待执行的 cron 提示。
3. 待执行的异步 hook 续跑提示。

### 消息可见性约定

三类原语严格区分“给人看”和“给模型看”的边界：

| 原语 | 可见对象 | 典型示例 |
| --- | --- | --- |
| `*-result` / `*-message` / `<desk-event>`（`chat.Envelope`） | **LLM + 人** | `<subagent-result>`（子 Agent 完成）、`<shell-result>`（后台 Shell 完成）、`<hook-result>`（异步 Hook）、`<subagent-message>`、`<peer-message>`、`<desk-message>`（`⊞`）及 Desk 后台唤醒 `<desk-event>`（`◉`）（注入模型对话历史并在 TUI 展示） |
| `Annotation`（`session.Annotation` / `chat.Annotation`） | **仅人可见** | 落盘回放的会话旁注（`/btw`、`/recap`、Memory recall、Desk 收发卡）与瞬态交互反馈（默认不发给 LLM） |
| `Reminder`（`<system-reminder>`） | **仅 LLM 可见** | 经 `internal/runtime/reminder` 注入的运行时提示词与宿主状态（TUI 聊天区隐藏） |

### 端到端链路：子任务完成 → 主 Agent

```
   Subagent goroutine             UI goroutine (tui.App)          主 Agent goroutine
   ──────────────────             ──────────────────────          ──────────────────
   ① 任务结束
       ▼
   ② task 生命周期回调 → mail.Send("main")
       ▼
   ③ engine.Update(func()) ─────► ④ Host.deliverMainMail(owner, msg)
                                       ├─ 立即追加 chat.Envelope / chat.Annotation
                                       ├─ 空闲：用 <subagent-result> 启动新轮次
                                       └─ 运行中：runtime.SendInput(content)
                                       ▼
                                    ⑤ core.Agent.Append ─────────► ⑥ 运行中：下一 step 边界消费
                                                                     空闲：唤醒 Run 循环
```

## Path D —— Agent → 渲染

`ensureRuntime()` 启动 agent 时，`Host` 同时拉起轻量级的 outbox 泵 goroutine
（`host_turn.go` 的 `startOutboxPump`），持续从 agent 的 `Outbox` channel 读取
`core.Event` 并通过 `engine.Update(func() { ... })` 回到 UI 线程更新组件：

```
agent goroutine (core.Agent.Run)
   │
   ▼ core.Event 进入 Outbox channel
outbox 泵 goroutine (host_turn.go)
   │
   ▼ engine.Update(func() { h.applyOutboxEvent(ev) })
UI goroutine (host_turn.go)
   ├─ InferenceStart   → 创建并追加 chat.AssistantMessage 到 View.Document
   ├─ InferenceUpdate  → 向 activeAssistant 追加文本/思考增量（仅失效尾节点，O(1)）
   ├─ InferenceEnd     → 落定正文、刷新 token/费用统计、挂载工具调用
   ├─ ToolStart        → 创建并追加 chat.ToolCall 节点（运行态）
   ├─ ToolUpdate       → 就地刷新流式 Bash 输出或子 Agent 活动进度
   ├─ ToolEnd          → 绑定结果/diff/状态到 ToolCall 节点并执行工具副作用
   ├─ Compacted        → 执行 PostCompact、刷新记忆与状态栏、drainIdleQueues
   └─ TurnEnded        → 清除 WaitIndicator、持久化用量、触发空闲 hook、drainIdleQueues
```

因为每条消息和工具调用都是虚拟化 `View.Document`（`*tui.List`）里的持久化
`tui.Node`，流式输出只修改并失效最后一个活跃节点，历史消息通过缓存直接跳过。
会话期间不再存在"底部重绘区 vs 不可变原生 scrollback"双表面分裂：调整窗口宽度、
切换深浅主题、切换思考内容显隐或折叠/展开历史工具输出都会直接就地重排。

## Path E —— 流式中打断与续聊

用户在流式输出期间按 **Esc**（或草稿为空时按 **Ctrl+C**）：

1. `Host` 调用 `runtime.Cancel()`，置位 `interruptPending` 并取消当前 `turnHandle`
   上下文——干净中断 HTTP 流与正在执行的工具，而**不销毁** agent goroutine。
2. UI 线程收起贴底交互提示、把未完成的 `chat.ToolCall` 标记为已取消、为当前
   assistant 节点打上中断标记并清除 `WaitIndicator`。
3. Agent 发出 `StopReason: core.StopCanceled` 的 `core.TurnEnded`（跳过空闲与
   `Stop` hook），回到空闲等待态。
4. 用户下一条消息直接通过 `runtime.SendInput`（`core.Agent.Append`）送入同一个存活的
   agent，完整保留服务端 prompt cache 前缀；未配对的 `tool_use` 块会在下一次推理前
   由 provider 转换器自动清理。

## 人机交互（审批 / 提问 / 密钥）

工具审批、`AskUserQuestion` 与密钥输入在 TUI 和 ACP 之间共享 `internal/app/ask`：

1. 工具或子 worker goroutine 调用 `Host` 回调（`host_permissions.go`），经
   `ask.PreparePermission` 准备请求后，通过 `engine.Update` 排入 `Host` 的 FIFO 队列。
2. `Host` 将队首提示（`overlay.Approval`、`overlay.Question` 或 `overlay.Secret`）
   挂载到 `View.Prompt`（`*tui.BoxView`）——位于状态栏正上方，上方的对话记录与
   `chat.Tracker` 保持可见。
3. 用户确认、拒绝或按 `Esc` 取消后，`Host` 回填 `ask` 通道、清空 `Prompt`
   （焦点自动回到 `chat.Composer`），并展示队列中的下一条待处理请求。

## 文件指路

| 阶段 | 文件 |
| --- | --- |
| 宿主生命周期、快捷键与 `tui.App` 装配 | [`internal/app/tui/host.go`](../../internal/app/tui/host.go) |
| 声明式视图树 | [`internal/app/tui/view.go`](../../internal/app/tui/view.go) |
| 提交、outbox 泵、流式事件与队列 | [`internal/app/tui/host_turn.go`](../../internal/app/tui/host_turn.go) |
| Agent 装配、信箱投递与工具副作用 | [`internal/app/tui/host_agent.go`](../../internal/app/tui/host_agent.go) |
| 人机交互（`ask` FIFO + `Prompt`） | [`internal/app/tui/host_permissions.go`](../../internal/app/tui/host_permissions.go) |
| Slash 命令与 `!` shell 逃逸 | [`internal/app/tui/host_commands.go`](../../internal/app/tui/host_commands.go) |
| 会话读写、`/clear`、`/resume`、`/fork` | [`internal/app/tui/host_session.go`](../../internal/app/tui/host_session.go) |
| 后台任务、异步 hook 与 Git 栏 | [`internal/app/tui/host_background.go`](../../internal/app/tui/host_background.go) |
| Cron 与群组信箱 | [`internal/app/tui/host_cron_group.go`](../../internal/app/tui/host_cron_group.go) |
| Runtime `Cancel` / 生命周期 | [`internal/runtime/runtime.go`](../../internal/runtime/runtime.go) |
| Core `Run` 循环与轮次取消 | [`internal/core/run.go`](../../internal/core/run.go) |
