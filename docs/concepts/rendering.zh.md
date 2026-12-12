# 渲染：Model → 终端

> English version: [`rendering.md`](rendering.md)

[`data-flow.zh.md`](data-flow.zh.md) 的姊妹篇。数据流转讲的是输入怎么变成
状态；本文讲的是状态怎么变成屏幕上的字符。

> **"渲染"在这个代码库里的意思是：返回一个字符串。** 所有 `Render*`
> 函数返回的就是 `string`——ANSI 转义码控制颜色和样式，UTF-8 字符是
> 内容。行缓冲区负责换行和保留最近输出。Bubble Tea 的 `View()` 把组合好的
> 字符串和光标位置包装成 `tea.View`，框架把它写到终端；`tea.Println` 把
> 字符串写到行内托管帧上方。全屏选择器使用备用屏幕。

## 心智模型：两块表面

会话期间终端窗口有**两块表面**，每条渲染出的字符串都恰好落到其中一块：

```
m.conv.Messages = [ msg0, msg1, msg2, msg3 | msg4, msg5 ]
                                            ▲
                                            CommittedCount = 4

┌─ 表面 ───────────────────┬─ 写入方式 ─────────┬─ 内容 ────────────────┐
│ 终端原生 scrollback       │ tea.Println        │ 较早的已完成输出      │
│ （写入即冻结；可以        │ （每个溢出块       │ — 已 commit 的消息    │
│  滚轮翻回去看）           │  调一次）           │                       │
├──────────────────────────┼────────────────────┼───────────────────────┤
│ Bubble Tea 重绘区         │ View()             │ 最近的已完成输出 +    │
│ （填满终端高度；Update    │ （每次 Update      │ msg4..msg5 + spinner  │
│  整块重画）               │  都调）             │ 输入条                │
└──────────────────────────┴────────────────────┴───────────────────────┘
```

**流式中**的 assistant 回复待在重绘区，期间 `Stream.Active == true`；
流完时 `CommitMessages` 把渲染结果放入最近输出的有界行缓冲区，并推进
`CommittedCount`，实时消息渲染器不再画这条。只有缓冲区装不下的较早行才
进入串行 `tea.Println` 队列。短回复结束后仍然显示在固定输入框上方。
防止过早提交的规则在
`renderAndCommit(checkReady=true)` 里：`Stream.Active` 为 true 时绝不
commit `Stream.MessageID` 对应的消息；后面的通知仍会立即显示。

**两块表面用同一套渲染函数。** `RenderMessageAt` 产出每条消息的字符串；
差别在消息索引范围（已完成渲染：`0..CommittedCount`；实时渲染：
`CommittedCount..len(Messages)`）。重绘区还包含最近已完成的行，直接复用
它们的渲染结果，不会重新渲染对应消息。

缓存保留终端自动换行前的原始行。每次 `Update` 都按实时输出、任务状态、
候选菜单和底部弹窗占用后的剩余空间，把放不下的已完成内容移入历史打印队列。
缩放时重新折行这些原始行，因此窗口放宽后会消除缩窄产生的自动换行，保留原本的换行。
任务状态区只使用为输入框或底部弹窗预留后剩下的行数；显示与历史交接共用这个上限。
`/clear` 丢弃保留行并取消待打印内容。若一条 `Println` 已经发出，则等它完成后擦除
终端，再开始新的打印；打印 ID 单调递增，迟到的旧消息不会让清除的输出重新出现。

## 生产渲染与交互契约

Agent 从启动到结束保持同一个圆点前缀和任务身份。启动预览与 worker 交互提示
使用完整配置名称，默认名为 `Agent`，不以运行时缩短后的名称替换 UI 身份。
默认运行行展示真实的当前活动与执行耗时；尚未执行、等待审批时保持静止。
滚动后的兜底视图复用会话渲染器，避免恢复陈旧活动或误显示 `Pending`。
高度受限时，任务身份压缩为一行，优先为当前活动或审批状态留出空间。
Agent 审批预览在缩进预算内换行，续行保持对齐，任务正文可滚动查看而非逐行截断。
模型、模式、用量和常规过程元数据退到显式详情中。前台完成后用已有结果正文
替换活动，长结果做有界节选，
不额外增加 `Completed` / `Finished` 行。后台启动只表示交接，以结果连接符 `└`
挂在调用标题下，不使用成功勾；结束由原有的一条简洁通知承接，不复制 Agent 块，
也不再增加一条停止成功回执。任务终态详情
移除陈旧进度和常规取消错误，但保留有用发现及真正的原因。显式展开保留原始
正文与用量详情；遥测和持久化结果不变。`SendMessage` 的简洁回执在主题同一行显示
`Queued` 或 `Resumed`。`Resumed` 表示已有子会话开始了新一轮执行，不代表执行完成。
展开后仍可查看原始回执。
错误、退出码和测试结果是需要处理的输出，不能作为冗余元数据隐藏。保留不同的
`✢ Memory`、`※ Recap` 标识以及有意义的回顾事实，不重复添加访问 transcript 的提示。

异步通知属于会话内容，显示在活动尾部独立的等待／思考指示之前。这只调整
呈现顺序，不移动真实流式正文或推理内容，不改变消息归属及持久化 transcript 顺序。
推理指示会贯穿正文和工具参数的流式传输，直到推理真正结束。平时只显示呼吸的
`✦ 17s`；动画只代表 UI 仍在运行，不代表模型进度。连续 30 秒没有收到正文、推理
或有变化的工具参数进度时，才补充 `Waiting for model`；真实数据恢复后移除说明。
UI tick、后台通知和重复的进度事件不会重置静默计时。真实重试可显示
`Retrying · attempt N`。审批或问题弹窗自行解释状态，不再重复显示推理等待行。
这些状态不会伪造模型进度、改变超时／重试策略，也不会写入终端历史。

Edit/Write 结果保留完整的带行号内联 diff、语义背景，以及与 `  └` 页脚对齐的
两列外缩进。新文件显示 `└ new file · +29 lines`，一行时使用 `line`，空文件显示
`0 lines`。现有文件的增加数为绿色，删除数为红色，省略零计数；均为零时显示
`no changes`。嵌套与独立结果共用同一个摘要格式化函数。

任务组件只负责显示：根 app 持有 task manager 并路由操作。`/tasks` 提供查看、
详情，以及经确认后停止精确任务 ID 和执行轮次的操作；确认默认选中 **Back**。
`r` review 展示当前审批、问题等交互混合组成的 FIFO，不改变顺序。
待办计划项不算已排队的运行任务。审批状态必须关联实际来源任务 ID，不能由
当前选中的行推断。`c` 让主 Agent 为符合条件的已完成或失败子任务选择安全的
继续指令，并在原有子会话内执行；不会直接重放命令、绕过审批，或继续已被
主动停止／强制终止的任务。

Shell 审批有命令描述时直接用它做标题，实际命令仍显示在下方。
审批在操作预览下方依次列出 **Allow once**、**Allow for session**、
**Always allow (project)** 和 **Deny**，不适用的授权选项不显示。较宽的授权
在预览顶部展示确切范围。用 PgUp/PgDn 翻页查看较长的授权范围，最后一行可见时
才能按 `c` 确认。Tab 和 Shift-Tab 只移动焦点，
不会立即授权。Esc 取消待确认的授权；没有待确认项时则拒绝本次请求。
Worker 审批保持 `OnceOnly`；持久授权以精确 `AllowRules` 写入
`.san/settings.local.json`，不能隐式扩大信任范围。

入口是根 app 的交互路由和 `/tasks` 命令；`internal/app/tui/input` 负责提示框，
`internal/app/tui/chat` 负责结果渲染。回归覆盖位于相应的 input、task-viewer、
interaction 和 conversation-renderer 测试中。根层集成组合这些只读显示组件时
必须保持上述契约。

## View() 组合出重绘区

[`internal/app/tui/view.go`](../../internal/app/tui/view.go) 里的
`(*model).View()` 每次 `Update` 后都跑一遍，返回重绘区那串字符。

```go
func (m *model) View() tea.View {
    //   ^ Go 里 *model 上的方法；`m` 是当前实例
    //     （相当于其它语言的 `this`/`self`）。
    //     整个 codebase 都用 `m` 指代前台 model。
    ...
}
```

**没有输入参数**——这是 Bubble Tea 的约定。View 要读的全部状态都来自
`m` 的字段。它派发的子渲染函数（`RenderActiveContent` 等）接收
`chat.RenderContext` struct，这个 struct 是 `m.messageRenderParams()`
每次调用时从 `m` 的字段组装出来的。

View 从四种布局里挑一种，自顶向下：

```
View()
  1. !m.env.Ready              ──► "\n  Loading..."
  2. 有 popup 活动？           ──► popup.Render() — 全屏
                                   （slash 命令选择器：/models、
                                   /tools、/skills 等）
  3. 有 modal 活动？           ──► modal.Render() 夹在分隔符之间
                                   （Question modal、Approval modal）
  4. 否则（普通模式）         ──► renderNormalView()
        ├─ chat section        ── 最近输出 + chat.RenderActiveContent
        ├─ 留白                ── 短对话从顶部向下增长，位置稳定
        ├─ 活动状态            ── 任务、压缩和自学习进度
        ├─ 队列预览            ── 流式期间排队的输入
        ├─ suggestion list     ── /-命令、@-文件名的自动补全
        ├─ 分隔符
        ├─ textarea            ── 多行输入向上展开
        ├─ 分隔符
        └─ status line         ── 模型名、token、模式
```

Popup（全屏）和 modal（夹在中间）听起来差不多，但渲染流程不同——modal
后面还能看到 chat，popup 后面看不到。

## 单条消息怎么渲染

`RenderMessageAt(ctx, idx, isStreaming)` 按 `msg.Role` 派发：

```
                ┌── Role: User ──┐
                │                │
                │ 含 ToolResult? ──► RenderToolResultInline
                │ 否则           ──► RenderUserMessage
                │                     （文字 + 图片，md 渲染）
                │
RenderMessageAt ─┤
                │
                ├── Role: Notice ──► RenderSystemMessage
                │                     （纯文本，灰色）
                │
                └── Role: Assistant ──► renderAssistantWithTools
                                          ├─ assistant 文字 + thinking
                                          │   （md 渲染）
                                          └─ 工具调用块（每个调用 +
                                              配对的 result inline，
                                              如果已有结果的话）
```

思考过程由 `thinkingDisplay` 偏好决定
（[configuration.md](../guides/configuration.md)），而且这个开关落在**两个**
面上：实时视图的 `RenderAssistantMessage`，以及提交 scrollback 的
`FlushStreamingBlocks`。`full`（默认）画正文；`collapsed` 两处都不画正文，
只提交一行 `✦ Thought for 3.2 s`；`hidden` 什么都不画。在被抑制的模式下，
flush 仍会把 `ThinkingCommittedLen` / `ThinkingEmitted` 推过它没有打印的字节，
这样之后整段重建时不会再把它从未展示过的正文捞回来。

同一条回复可能在正文和思考之间多次切换。`Stream.ThinkingActive` 跟踪最新
文本片段的类型：新正文片段会结束当前思考段落；新思考片段会让尚未结束的
段落继续留在重绘区，即使这条消息已经有先前的正文。如果只检查 `Content`
是否非空，后续思考的每个 token 都会单独写入 scrollback，形成每行一个词、
中间夹空行的显示问题。

`renderAssistantWithTools` **不会**扫消息列表去找它的配对 result——
`ctx.InlinedResults` 在渲染开始就预算好了，告诉它哪个
`ToolCallID → ToolResultData` 该 inline。见下面"工具调用 + inline 结果"。

## Markdown 走 MDRenderer

[`internal/app/tui/chat/markdown.go`](../../internal/app/tui/chat/markdown.go)
包了 [glamour](https://github.com/charmbracelet/glamour)。这些行为是
有意为之，不是 glamour 默认值：

| 关注点 | 行为 |
| --- | --- |
| 宽度 | 按当前终端宽度构建，减 4 给 `● ` 缩进。`ResizeMDRenderer` 在 `WindowSizeMsg` 时重建。 |
| 背景 | 自动检测深色/浅色。每次 `Render` 在内部 `rebuildIfNeeded()`，主题切换就重建。 |
| 表格 | 在 glamour 看到之前抽出来，用 lipgloss 表格原语渲染，边框可控。 |
| 软换行 | LLM 在 ~80 列硬换行；把软换行合成段落后再交给 glamour 按真实宽度换行。 |
| 正文折行 | 中日韩段落、流式正文、思考文本、列表和引用按 Unicode 断行边界折行。Recap、已发送的用户消息、自然语言提问和 Agent 字段共用同一套规则。含引用式链接定义的 Markdown 仍走原有渲染，以保留链接解析。命令和 diff 使用各自的排版规则。 |
| 内联标记 | 自定义内联 markdown pass 处理 glamour 渲染不好的部分（如嵌套格式里的反引号）。 |

宽度为什么重要：glamour 根据配置宽度算列宽。终端 resize 后，scrollback
里的内容是按旧宽度换行的，但重绘区按新宽度。这种情况不做处理：终端自己会
重排它已经持有的内容，而已经 commit 的行收不回来（见下文 Resize 一节）。

## 工具调用 + inline 结果

[`internal/app/tui/chat/tool_render.go`](../../internal/app/tui/chat/tool_render.go)
渲染 assistant 下面的工具调用块：

```
● Read(src/foo.go)                      ← 工具名 + 摘要参数
  └ 128 lines                          ← 折叠的结果摘要
● Bash (run the tests)
    $ cd web                           ← 只有命令首行显示 "$"
      npm test
  │ ✓ src/foo.test.ts (12)              ← 输出的最后 bashPreviewLines 行
  │ ✓ src/bar.test.ts (8)
  └ last 2 of 3 lines
```

命令输入使用完整矩形 `CommandBg` 背景，会话和审批预览共用同一渲染器。
块外缩进两列且保留终端底色，块内另留两列内边距；每个可见行（包括原有空行）
都填充到同一宽度，不让背景随文字长度参差结束。输出保留终端底色，命令与输出
之间不额外留空行，续行保留原有缩进。Edit / Write 的背景块也只保留两列外缩进，
与结果收尾的 `└` 对齐，不再占用旧虚线的空槽。保留行号、`-`/`+`、红绿背景，
以及新文件 Write 的空白行与缩进。长 diff 行无损折行，续行不虚构新行号；
不会为模拟主题而强制涂满整个终端背景。

驱动渲染的状态：

- **Pending vs done** — 工具调用在 `m.conv.Tool.PendingCalls` 里直到
  对应的 `ToolResult` 到达；pending 期间工具名旁显示 spinner。
- **Expanded / collapsed** — 消息级别的 `Expanded`，Ctrl-O 切换。嵌套的
  Read 结果折叠时只显示摘要；shell 结果保留输出的最后 `bashPreviewLines`
  行，和运行中从进度里显示的是同样几行，所以结束时不会跳动。展开内容和
  摘要的连接符保持同一列。
- **错误** — 嵌套的失败结果显示诊断信息，并以带错误颜色的 `failed` 行收尾。
- **并行模式** — 多个工具调用并发跑时，每个调用独立显示进度。结果按完成
  顺序到达，因此按调用 ID 记录完成状态；整批结束后才将调用和配对结果一起
  写入历史。取消时只关闭尚未完成的调用，不依赖它们在列表中的位置。

assistant 的工具调用和它的 result 消息怎么配对——一开始就由
`PrecomputeInlinedResults(messages, from)` 预算好，挂在
`RenderContext.InlinedResults` 上。三个 lookup 消费它：

```
InlinedResults.ownerOf(resultIdx)       // 这条 result 归哪个 assistant 拥有？
                                         // RenderMessageRange 用它来跳过
                                         // 这条 result（它已经 inline 画了）

InlinedResults.resultsFor(assistantIdx)  // 这条 assistant 的
                                         // (callID → ToolResultData) map
                                         // renderAssistantWithTools 用

InlinedResults.IsResultInlined(idx)      // 这条 result 是否会被
                                         // inline 画在 assistant 下？
                                         // RenderSingleMessage 用它跳过
                                         // 独立的 Println
```

一次扫描预算，三处消费，再不重新扫了。

## 实例走查：流式回复 + 工具调用

走一遍完整路径。用户敲了 `list files` 并按 Enter——那一段是输入流
（[data-flow.zh.md](data-flow.zh.md) Path A）；下面从 agent goroutine
开始往 Outbox 发事件的那一刻接着往下讲。

起点：`conv.Messages` 是 `[user "list files"]`，`CommittedCount=1`
（user 消息已经被 Enter handler commit 了）。

### Step 1 — PreInfer：开一个空的 assistant 桩位

```
event:           sdkagent.InferenceStart
applyPreInfer:   m.Stream.Stop(); rt.CommitMessages()
                 msg := m.Append({Role: assistant, Content: ""})
                 m.Stream = {Active: true, MessageID: msg.ID}
                 启动 spinner

conv.Messages:   [user, assistant{Content:""}]
CommittedCount:  1   （只有 user 是已 commit）
```

这次 Update 之后 View() 跑：

```
View → renderNormalView
     → chat.RenderActiveContent(ctx)
       ctx.InlinedResults = PrecomputeInlinedResults(Messages)
         = {} （还没有 ToolCalls）
       → RenderMessageRange(ctx, startIdx=1, endIdx=2, includeSpinner=true)
         i=1: ownerOf(1) = -1（不是 result）→ 不跳过
              isStreaming = (msg.ID == Stream.MessageID && Stream.Active)
                          = true
              → RenderMessageAt(ctx, 1, isStreaming=true)
                → renderAssistantWithTools(ctx, msg, 1, isLast=true)
                  → RenderAssistantMessage(content="", streamActive=true,...)
                    返回 "● ▮" 这种桩位
                  msg.ToolCalls == nil → 直接返回 base
         + 还有 pending-tool spinner
```

重绘区显示 `● ▮ ⋯`。Scrollback 不动。

### Step 2 — OnChunk（文字）：消息变长

```
event:           sdkagent.InferenceUpdate{Delta: {Block: {Type: text, Text: "我用 ls 列一下。"}}}
applyChunk:      m.AppendStream(text, "")

conv.Messages:   [user, assistant{Content:"我用 ls 列一下。"}]
Stream.Active:   仍然 true（Done=false）
```

和 Step 1 同样的调用链，但 `RenderAssistantMessage` 这次看到非空内容，
`MDRenderer.Render` 给它上 style。重绘区：`● 我用 ls 列一下。 ▮ ⋯`。
后面还会来几个 OnChunk，每个都是 `AppendStream` + 一次 View() 重画。

### Step 3 — PostInfer：工具调用挂到 assistant 消息上

```
event:           sdkagent.InferenceEnd{Response: {Content: [ToolCall{ID:"tc-1", Name:"Bash", Input:{cmd:"ls"}}]}}
applyPostInfer:  rt.OnInference(resp)
                 m.SetStreamToolCalls(resp.ToolCalls)
                 m.Tool.Track(resp.ToolCalls)

conv.Messages:   [user,
                  assistant{Content:"我用 ls 列一下。", ToolCalls:[tc-1]}]
```

`renderAssistantWithTools` 这次走 ToolCalls 那条分支：

```
base = RenderAssistantMessage(...)             ← 文本部分
msg.ToolCalls != nil
resultMap = ctx.InlinedResults.resultsFor(1)
          = nil                                 ← tc-1 还没出结果
RenderToolCalls(ToolCallsParams{
  ToolCalls:    [tc-1],
  ResultMap:    {},                             ← nil → 空 map
  PendingCalls: [tc-1],                         ← 驱动 spinner
  CurrentIdx:   0,
  SpinnerView:  "⋯",
  ...
})
```

重绘区现在显示：

```
● 我用 ls 列一下。
  ⋯ Bash(ls)
```

### Step 4 — PostTool：结果到了，配对 inline

```
event:           sdkagent.ToolEnd{ID:"tc-1", Result: {Content:"file1\nfile2"}}
m.OnToolResult(tr):
  agent.PostTool(tr, sideEffect, hooks, workspace)
  （agent 把 ToolResult 作为 user-role message append 进来）

conv.Messages:   [user "list files",
                  assistant{Content+ToolCalls:[tc-1]},
                  user{ToolResult:{ToolCallID:"tc-1", Content:"file1\nfile2"}}]
```

View() 重建 `ctx`。**InlinedResults 在这里发挥作用：**

```
PrecomputeInlinedResults(Messages):
  i=1 是 assistant，ToolCalls=[tc-1]；往后扫:
    j=2: ToolResult.ToolCallID == "tc-1" → 配对
  resultOwner         = {2: 1}
  resultsForAssistant = {1: {"tc-1": ToolResultData{Content:"file1\nfile2", ...}}}

RenderMessageRange(ctx, 1, 3, includeSpinner=true):
  i=1（assistant）:
    ownerOf(1) = -1（不是 result）→ 渲染
    renderAssistantWithTools:
      resultMap = resultsFor(1) = {"tc-1": ToolResultData{...}}    ← 现在有了
      RenderToolCalls 把 "● Bash(ls)" 画出来，结果 inline 在下面
  i=2（ToolResult）:
    ownerOf(2) = 1，>= startIdx → SKIP
    （已经在 assistant 块里画过了；再单独画一次就是重复）
```

重绘区：

```
● 我用 ls 列一下。
  ● Bash(ls)
      ⎿  file1
         file2
```

### Step 5 — OnChunk(Done)：把整块送进 scrollback

```
event:           sdkagent.InferenceEnd{Response: {...}}
applyChunk:      m.AppendStream(...)       （可能还有最后一段文字 chunk）
                 if chunk.Done && 没有未完成的工具调用:
                     m.Stream.Active = false
                     return rt.CommitMessages()
```

`CommitMessages → renderAndCommit(checkReady=true)`：

```
for i in CommittedCount..len(Messages):    // i = 1, 2
  msg = Messages[i]
  if checkReady && i == StreamMessageIndex() && Stream.Active:
      break                                  // Stream.Active 已经是 false
  rendered = chat.RenderSingleMessage(ctx, i)
    i=1: RenderMessageAt(ctx, 1, false)      // 不再 streaming → 不画光标
         返回和 Step 4 同样的 assistant + 工具块
    i=2: msg.ToolResult != nil
         InlinedResults.IsResultInlined(2) = true → return ""    ← 跳过
  if rendered != "": 加到 parts

m.queueScrollbackPrint(strings.Join(parts, "\n"), preCommitRows)
                                             // 保留最近行，打印溢出行
CommittedCount = 3                           // 追上
```

屏幕上的变化：

- **最近输出缓冲区** 多出 assistant 和工具结果这一整块。
- **实时消息区** 现在空了（`CommittedCount == len(Messages)`）。
- 下一次 `View()` 仍显示最近输出，输入框固定在底部。
  较早的溢出行分块进入原生 scrollback。

刚才一直在增长的字符，结束后仍保持可见，之后只会进入一次原生历史。
`RenderSingleMessage` 里
`IsResultInlined` 的 short-circuit 是阻止 ToolResult 被独立 Println
一遍的关键。

## Resize 行为

**已经 commit 到 scrollback 的内容对我们来说是不可变的。**
[`internal/app/tui/update_resize.go`](../../internal/app/tui/update_resize.go)
里的 `handleWindowResize`：更新 `m.env.Width / Height`，丢掉冻结的打印帧
（否则 `insertAbove` 会在旧几何下把实时行滚进历史），按新宽度重建 markdown
渲染器，然后交给 Bubble Tea 重画底部条。它**不会**重新打印已 commit 的消息：
终端自己会重排它已经持有的内容，而滚到屏幕顶部的行再也收不回来——见
[原生滚屏提交协议](native-scrollback-commit-protocol.md)，
其不变式 6 覆盖了重画依赖的换行算术。

最近的已完成行尚未进入原生历史。缩放会重排这些渲染行，按输入框上方的
新空间裁剪缓冲区，只把较早的溢出行加入打印队列。普通视图填满终端高度；
历史插入期间只让出一行，保留实时回复和输入区。先选定待打印的一行，再
捕捉并冻结交接画面，使画面中的交接副本与打印行一致，避免整个对话区短暂
消失。原有 FIFO 协议继续保证实时界面行不会滚进历史。
终端输出会把临时重绘与历史插入合并成一次写入；启用同步输出时，直到插入
结束才关闭同步更新，避免临时上移一行的画面单独显示。排队内容只解析一次，
逐块消耗已解析的行；只有终端宽度变化时才重新排版剩余内容。

`handleWindowResize` 同时承担**延迟的首次绘制**：第一个 `WindowSizeMsg`
才把 resume 出来的对话通过 `commitAllMessages()` 全部提交。

## 查看运行结束后的工具结果

终端的原生历史保持不变。空闲时按 Ctrl+O，或输入 `/history`，会在备用屏幕
打开现有历史查看器。`model_history.go` 使用 `ReadOptions{FullHistory: true}`
异步调用 `session.Store.Read`，再通过 `Store.ChatRows` 生成显示行；
投影器按首次出现的顺序保留每条历史消息，包括对话替换及上下文压缩前的消息。
消息转换和工具结果文件的加载复用恢复会话的逻辑。会话尚未保存时，使用当前
对话；其他读取失败会明确显示，避免把缺少早期消息的内容误当成完整历史。

每条消息和每个工具调用分别交给 `input.TranscriptViewer`，渲染复用
`RenderSingleMessage`、`RenderToolCalls` 和 `RenderToolResultInline`。
显示副本会清除流式打印的偏移；并行结果按调用 ID 配对，可以单独展开。
打开时默认定位到最近的工具并展开结果。左右键选择工具，Enter 展开或收起，
上下键和翻页键滚动完整对话，Home/End 到首尾。调整终端宽度会重新排版；
滚动和切换工具复用已渲染的行，展开只重新渲染当前工具。
查看器在缓存行和滚动位置前统一换行，超宽输出也能通过上下滚动完整查看。
Edit 和 Write 的差异结果遵守查看器的展开状态；原生终端历史仍打印完整的
已保存差异。

查看器只保存临时的选择、展开状态和渲染结果。Esc 关闭后释放这些内容，恢复
原来的输入和光标。代次标识会丢弃关闭或重新打开前发出的异步加载结果。
查看过程不改变 `CommittedCount`、终端打印队列、模型上下文或执行状态，
也不会重新执行工具；新消息在下次打开时显示。不需要新增配置或依赖。
运行中的 Ctrl+O 仍使用原来的行内展开行为。

回归测试位于 `model_history_test.go`、`input/transcript_view_test.go`、
`session/history_test.go` 和投影器测试中，覆盖运行结束和恢复后的结果、
并行工具独立展开、上下文压缩、完整结果文件、缩放、过期加载和输入保留。

## 文件指路

| 关注点 | 文件 |
| --- | --- |
| `View()` 组合 | [`internal/app/tui/view.go`](../../internal/app/tui/view.go) |
| 单消息渲染 + 配对 | [`internal/app/tui/chat/view.go`](../../internal/app/tui/chat/view.go) |
| User / Assistant / Notice 渲染 | [`internal/app/tui/chat/message.go`](../../internal/app/tui/chat/message.go) |
| Markdown 渲染 | [`internal/app/tui/chat/markdown.go`](../../internal/app/tui/chat/markdown.go) |
| 工具调用 / 结果渲染 | [`internal/app/tui/chat/tool_render.go`](../../internal/app/tui/chat/tool_render.go) |
| Compact / 智能体活动 / tracker | [`internal/app/tui/chat/compact.go`](../../internal/app/tui/chat/compact.go)、[`agent_to_ui.go`](../../internal/app/tui/chat/agent_to_ui.go)、[`tracker_view.go`](../../internal/app/tui/chat/tracker_view.go) |
| `MDRenderer` 生命周期 | [`internal/app/tui/chat/model.go`](../../internal/app/tui/chat/model.go) |
| Scrollback commit | [`internal/app/tui/model_scrollback.go`](../../internal/app/tui/model_scrollback.go) |
| 历史查看 | [`internal/app/tui/model_history.go`](../../internal/app/tui/model_history.go)、[`internal/app/tui/input/transcript_view.go`](../../internal/app/tui/input/transcript_view.go) |
| Resize | [`internal/app/tui/update_resize.go`](../../internal/app/tui/update_resize.go) |
