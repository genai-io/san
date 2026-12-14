# San TUI 迁移方案：基于 `github.com/genai-io/tui-go`

状态：`internal/app/tui`（基于 `tui-go`）已设为 `cmd/san` 默认交互式 TUI，旧版 Bubble Tea 已迁至 `internal/app/tuilegacy` 并作为 `--legacy-tui` / `SAN_TUI=legacy` 可选回退。主对话流、流式 Markdown + Chroma、原生内联图片、历史工具折叠展开、贴底 Dock 问答/审批、Model/Session/Task/Palette 选择器、Fullscreen/Inline 双模式和深浅主题热切换均已跑通测试。目标是用轻量自研的 `tui-go` 逐步替换并退役当前 Bubble Tea + Ultraviolet（及两个维护 fork）的渲染壳。

## 为什么替换

- 当前 `internal/app/tui/` 基于 Bubble Tea 的 Elm 范式（`Model` / `Update` / `View`），每帧拼装整屏大字符串、手工扣减行高，并依赖 879 行 `model_scrollback.go` 与 `bubbletea`、`ultraviolet` 两个 fork 维护原生 scrollback 协议。
- 历史内容一旦滚出顶部即不可修改（无法折叠/展开工具输出、热切主题或 resize 重排表格）；部分全屏弹窗漏实现 `resizableOverlay` 且带有超界最小宽高下限；弹窗输入框缺少硬件光标定位。
- `tui-go` 采用行级字符串差量渲染 + DEC 2026 同步输出 + 单线程 `Engine.Update()` 队列模型，仅依赖 `golang.org/x/term` 和 `github.com/charmbracelet/x/ansi`，5,000 行长会话实测流式刷帧约 116 µs/op。

## 目标架构：`tui.Host` + 持久化组件树 + Overlay 栈

不再使用 `Update(tea.Msg) -> tea.Cmd` 与每帧全量拼字符串。三层职责如下：

```text
+=================================================================================+
|                         Feature / Runtime 层（零改动）                            |
|   runtime · session · tool · autopilot · flow · group · task · mcp · hook       |
+=======================================+=========================================+
                                        | 后台协程回调 -> engine.Update(func() { ... })
                                        v
+=================================================================================+
|                     internal/app/tui2 （Host 协调层）                            |
|                                                                                 |
|   type Host struct {                                                            |
|       engine   *tui.Engine     // 单 goroutine 渲染与事件引擎                     |
|       layout   *Layout         // 根组件树句柄（Transcript / Dock / Composer）    |
|       runtime  *runtime.Runtime                                                 |
|       ...                                                                       |
|   }                                                                             |
|                                                                                 |
|   职责：只做事件翻译与业务编排，不拼 ANSI 字符串，不算行高，不值拷贝。             |
+===================+=========================================+===================+
                    | 更新组件状态 + Invalidate()               | engine.ShowOverlay(...)
                    v                                         v
+---------------------------------------+   +-------------------------------------+
|   internal/app/tui/chat               |   |   internal/app/tui/overlay          |
|   （常驻对话区 + 底部 Dock 组件）       |   |   （按需弹出的悬浮浮层组件）          |
|                                       |   |                                     |
|   - chat.Welcome                      |   |   阻断式提示（BottomCenter）：        |
|   - chat.UserMessage                  |   |   - overlay.Approval                |
|   - chat.AssistantMessage             |   |   - overlay.Question                |
|   - chat.ToolCall                     |   |   - overlay.Secret                  |
|   - chat.Notice                       |   |                                     |
|   - chat.QueuePreview                 |   |   功能面板（Center）：                |
|   - chat.Tracker                      |   |   - overlay.ModelPicker             |
|   - chat.WaitIndicator                |   |   - overlay.SessionPicker           |
|   - chat.Composer                     |   |   - overlay.Settings                |
|   - chat.StatusBar                    |   |   - overlay.TaskViewer              |
|   - chat.GitBar                       |   |   - overlay.FlowInspector  ...      |
+-------------------+-------------------+   +------------------+------------------+
                    |                                          |
                    +--------------------+---------------------+
                                         | 全部实现 tui.Component + 嵌入 tui.Cache
                                         v
+=================================================================================+
|                        github.com/genai-io/tui-go                               |
|   tui.Engine · VStack/HStack/ScrollView · OverlayStack · Fullscreen / Inline    |
+=================================================================================+
```

### 屏幕组件树（取代 `view.go` + `model_scrollback.go`）

```text
Root (tui.VStack)
 ├──[grow:1, shrink:1, min:1]──▶ Transcript (tui.ScrollView, FollowEnd, Primary)
 │                                 └── Document (tui.Container)
 │                                       ├── chat.Welcome
 │                                       ├── chat.UserMessage       (含 PromptStartMarker)
 │                                       ├── chat.AssistantMessage  (内嵌 widget.Markdown)
 │                                       ├── chat.ToolCall          (独立状态，随时折叠/展开)
 │                                       └── chat.Notice            (memory / recap / btw)
 └──[basis:auto, shrink:1, min:1]─▶ Dock (tui.VStack)
                                     ├── chat.QueuePreview          (Visible: 队列非空)
                                     ├── chat.Tracker               (Visible: 有任务且高度>=16)
                                     ├── chat.WaitIndicator         (Visible: 推理/压缩/记忆中)
                                     ├── widget.Rule
                                     ├── chat.Composer              (widget.Editor + 补全)
                                     ├── widget.Rule
                                     ├── chat.StatusBar             (优先级自动裁剪)
                                     └── chat.GitBar                (Visible: 开启且有空间)
```

### 核心数据流

1. **用户输入**：`chat.Composer.OnSubmit(text)` → `Host.Submit(text)` 追加 `chat.UserMessage` 并启动后台 runtime 轮次。
2. **流式输出**：后台协程在 `OnTextDelta` / `OnToolProgress` 时调 `engine.Update(func() { ... })` 切回 UI 单线程，只更新并 `Invalidate()` 最后一个组件，其余历史消息通过 `tui.Cache` O(1) 跳过。
3. **审批 / 提问**：`internal/app/ask` 回调触发 `engine.Update` → `engine.ShowOverlay(overlay.NewApproval(...), AnchorBottomCenter)`，上面推理文本保持可见，用户确认后 `handle.Hide()` 自动恢复焦点到 `Composer`。
4. **自适应与主题**：窗口 resize 自动下传新宽度重排 Markdown 表格；`engine.SetTheme(...)` 递归失效整树（含全部历史消息）；支持 Fullscreen（默认，退出时 `ExitDumpTranscript` 吐回主屏）与 Inline 运行时切换。

## 命名与目录规划

去掉 `Model` / `View` / `Node` / `Panel` 等框架后缀，直接以领域名词命名组件：

```text
internal/app/tui2/
├── host.go              # Host 结构体、Run() 入口、生命周期与引擎绑定
├── host_turn.go         # 输入提交、流式事件观察、工具副作用与轮次收尾
├── host_permissions.go  # PermissionGate 协程 -> ask.PreparePermission -> overlay.Approval
├── host_commands.go     # 斜杠命令路由与 Overlay 打开入口
├── host_session.go      # 会话恢复、清空与历史组件重建
├── layout.go            # 声明式 Root(VStack) / Transcript / Dock 组装
├── chat/                # 常驻对话与 Dock 组件（全实现 tui.Component，无业务依赖）
└── overlay/             # 所有审批提示与斜杠面板（统一走 engine.ShowOverlay）
```

### 既有代码处置

- **零改动保留**：`internal/runtime`、`session`、`tool`、`autopilot`、`flow`、`group`、`task`、`reflect/*`、`mcp`、`hook`、`plugin`、`setting`、`app/ask` 等全部 feature/core/infra 包。
- **薄改外壳**：`internal/app/tui/` 下业务编排逻辑（`agent.go`、`autopilot.go`、`flow*.go`、`group*.go`、`memory*.go`、`recap.go`、`btw.go`、`cron.go`、`file_watcher.go`、`model_session*.go`、`model_compact.go`、`model_turn_queue.go`、`model_tasks*.go`）将 `tea.Cmd` 改为直接协程 + `engine.Update()`，保留核心状态机。
- **删除**：`model_scrollback.go`、`terminal_output.go`、`update_resize.go`、`widgets/panel.go`、`activeOverlay()` 路由表、`go.mod` 中的 `bubbletea` / `ultraviolet` fork `replace` 及 `bubbles` / `lipgloss` / `glamour` 依赖。

## 视觉与功能严格对齐原则

替换底层引擎不得改变 San 原有的视觉风格、配色体系、界面布局或破坏任何既有功能：
- **配色 100% 沿用 San 现有深/浅色板**（`#80A8F1`/`#305C9F` Focus 蓝、`#D8E2F0`/`#1F2937` 正文、`#C4B5FD`/`#6D28D9` 紫色 YOLO、`#71717A`/`#A1A1AA` 中性分割线、海棠粉→紫藤→Focus 蓝三阶道家半块徽标）。
- **组件与面板布局严格复刻 `upstream/main` 最新设计**：启动页仅保留三阶道家半块徽标 + 中间行折叠工作目录（遵循 #896 极简设计，不添加多余版本号与模型行）、单色沉稳的工具行层级（已结算 `●` 淡灰、正文 `●` 高亮）、底部双分割线 `❭ ` 输入条、无多余外框的 `Models / Providers` 双标签选择器、以及原位分割线审批条。
- **只升级渲染引擎与底层交互能力**，不另起一套视觉设计。

## 实施阶段

### Phase 1：并行新壳 + 主对话流闭环
- 在 `san/go.mod` 引入 `github.com/genai-io/tui-go`（联调期使用本地 `replace`），通过特性开关（如 `SAN_TUI=v2`）与现有 TUI 并行。
- 落地 `App`、`layout.go` 与核心 `chat/` 组件（`Welcome`、`UserMessage`、`AssistantMessage` + Chroma `CodeHighlighter` 适配、`ToolCall`、`Composer`、`StatusBar`、`Tracker`、`WaitIndicator`）。
- 落地 3 个阻断式 Overlay：`overlay.Approval`、`overlay.Question`、`overlay.Secret`。
- 验收：端到端跑通流式对话、工具执行与审批、`/compact`、session resume、Fullscreen/Inline 切换、选区复制、页内搜索和中文 IME。

### Phase 2：面板与增强能力迁移
- 按使用频率分批将全部斜杠面板迁移到 `internal/app/tui/overlay/`（统一复用 `widget.Box` + `widget.SelectList` + `widget.Editor`）：
  1. `/model`、`/resume`、`/settings`、`/tasks`
  2. `/skills`、`/agents`、`/persona`、`/mcp`、`/plugin`
  3. `/autopilot`、`/flow`、`/memory`、`/recap`、`/btw`、`/group`
- 主题完全迁移到 `tui-go/theme`，支持 OSC 11 / Mode 2031 自动深浅色同步。

### Phase 3：切默认入口 + 清理遗产
- `cmd/san` 默认启用新 TUI，提供 `--tui-mode fullscreen|inline`（默认 `fullscreen` + `ExitDumpTranscript`）。
- 移除旧 Bubble Tea 视图代码、scrollback 协议代码与两个底层 fork 依赖；更新 `docs/packages/package-map.md`。
- 使用 `tui-go/term.Headless` 补齐核心 TUI 回归测试（流式、resize、Overlay、选区复制、审批流、模式热切换）。
