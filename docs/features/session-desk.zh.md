# 会话中控台 —— 架构与内部机理

[English](session-desk.md) · [使用指南](../guides/desk.zh.md)

本文说明会话中控台（`san desk`）的底层设计与实现机理：两层正交模型、磁盘目录布局、消息与控制分队列、集中式远程审批中继、无锁翻页与轮询生命周期、以及安全边界。日常命令、快捷键与工具用法请看 [会话中控台使用指南](../guides/desk.zh.md)。

## 两层正交模型

Desk 与 Group 解决两种不同维度的协作问题，彼此完全解耦：

```text
                       ┌───────────────────────┐
                       │   san desk（控制室）   │  垂直星型控制面
                       │  DeskBar · AI · 审批卡 │  （~/.san/desk/）
                       └─────┬───────────┬─────┘
                   inbox/ctrl│           │inbox/ctrl
                 ┌───────────▼──┐     ┌──▼───────────┐
                 │  api 会话     │◄───►│  web 会话     │  水平点对点协作网
                 └──────────────┘     └──────────────┘  （~/.san/desk/sessions/）
```

- **Desk（`~/.san/desk/`）**：垂直星型控制面。交互式 `san` 启动时默认自动登记，各会话之间默认隔离。
- **Peer 平级协作（`~/.san/desk/sessions/<name>/inbox/`）**：直接复用同一本地目录，通过 `Peer(list|inspect|send)` 在同 Git 仓库/Worktree 或同 `group` 标签的在线会话间互通（通过 `/desk group <tag>` 或 `SessionControl(action="group", ...)` 设置）。

## 磁盘目录布局

每个会话在 `sessions/<name>/` 下拥有独立的自包含目录，与顶层控制室主机文件物理隔离：

```text
~/.san/desk/
├── desk.json                   # 控制室主机锁：{ pid, procStart }
├── inbox/                      # Worker → Desk 的汇报（[]Message）
└── sessions/
    └── <name>/
        ├── state.json          # 会话状态快照（Member + TurnSeq + StateSince + PendingApproval）
        ├── live.json           # 流式期间 300ms 节流的瞬态进度（Live，turn 结束即删）
        ├── recap.json          # Worker Recap Aside 导出的单轮摘要/报错诊断（Recap）
        ├── inbox/              # Desk → Worker 的消息与广播（[]Message，含 origin）
        └── ctrl/               # Desk → Worker 的控制指令（[]Control，含 recap）
```

- **无共享写入**：每个 Worker 只写自己的 `state.json`（临时文件 + 原子 rename）；发送方往目标队列写入按时间戳与递增序号命名的独立文件（`<unixNano>-<seq>-<from>.json`）。目录权限 `0700`，文件权限 `0600`。
- **单目录原子操作**：注册短名用 `os.Mkdir` 原子占坑，改名用 `os.Rename(oldDir, newDir)` 一次性搬移，退出/剔除直接删除 `sessions/<name>/`。
- **无心跳在线判定**：`desk.json` 与 `state.json` 均记录 `pid` 与进程启动时间 `procStart`（`internal/infra/process.StartTime`），避免 PID 复用造成误判。

### `state.json`（成员状态快照）

由 Worker 在状态、分组、模式、模型、会话路径、上轮结果或待审批状态变化时写入：

```json
{
  "name": "backend",
  "role": "Go HTTP API",
  "sessionID": "20261222-abc123",
  "sessionPath": "/Users/me/.san/sessions/.../20261222-abc123/events.jsonl",
  "pid": 48210,
  "procStart": "1797935012000",
  "cwd": "~/work/app",
  "state": "approval",
  "lastOutcome": "ok",
  "statusText": "approval · Bash",
  "group": "pomodoro",
  "mode": "normal",
  "model": "gemini-4-carbon (high)",
  "pendingApproval": {
    "id": "apr-7f2a",
    "toolName": "Bash",
    "command": "go test ./...",
    "workingDirectory": "/Users/me/work/app",
    "allowRules": ["Bash(go test:*)"]
  }
}
```

### 消息与控制物理分离

对话消息与系统控制指令使用独立结构体并分目录投递：

- **`inbox/*.json`（`Message`）** — 进入大模型上下文（携带 `origin`: `"user"` 或 `"desk-ai"`）：
  ```json
  {
    "from": "desk",
    "origin": "user",
    "subject": "schema freeze",
    "content": "18:00 前暂停数据库迁移。",
    "broadcast": { "id": "bc-a1b2c3d4", "requireReply": false },
    "sentAt": "2026-12-22T14:00:00Z"
  }
  ```
  单发消息省略 `broadcast`；Worker 向 `~/.san/desk/inbox/` 汇报时若携带 `broadcast.id`，Desk 据此聚合 `/all?` 广播回执。

- **`ctrl/*.json`（`Control`）** — 由 Worker 代码直接执行，绝不进入模型上下文：
  ```json
  { "from": "desk", "action": "group.join", "group": { "group": "pomodoro", "move": false }, "sentAt": "..." }
  { "from": "desk", "action": "configure", "configure": { "mode": "accept-edits", "model": "auto" }, "sentAt": "..." }
  { "from": "desk", "action": "approval.decision", "approval": { "id": "apr-7f2a", "decision": "allow_once" }, "sentAt": "..." }
  { "from": "desk", "action": "recap", "recap": { "kind": "error", "turnSeq": 4 }, "sentAt": "..." }
  ```

`/desk hold on` 只暂停 `inbox/` 投递，`ctrl/` 里的审批决定、改名、拉群仍照常立即生效。

## 核心时序

### 消息、广播与汇报

```mermaid
sequenceDiagram
    participant D as san desk
    participant FS as ~/.san/desk
    participant W as Worker TUI
    participant M as Worker 模型
    D->>FS: SendTo / Broadcast<br/>写入 sessions/api/inbox/<ts>-desk.json
    W->>FS: 每秒轮询 inbox/ 与 ctrl/
    W->>FS: 原子 os.Remove 领取文件
    alt hold == false
        W->>M: 注入 <desk-message>（空闲开新轮，忙时轮中插入）
    else hold == true
        W-->>W: 界面提示，随用户下次输入一起附上
    end
    M->>FS: Peer(action="send", to="desk", broadcast_id)<br/>写入 inbox/<ts>-api.json
    D->>FS: 每秒轮询 desk inbox/
    D-->>D: 渲染 DeskInbound（Markdown）并汇总广播回执
```

### 集中式人工权限审批中继

```mermaid
sequenceDiagram
    participant W as Worker TUI
    participant FS as ~/.san/desk
    participant D as san desk
    participant H as 人类用户
    W->>FS: publishDeskApproval → 写入 state.json (pendingApproval)
    D->>FS: 每秒轮询发现 pendingApproval
    D-->>H: 底部停靠原生审批卡片（标注来源会话与排队数）
    H->>D: 确认（单次 / 会话 / 项目 / 拒绝）
    D->>FS: SendApprovalDecision → 写入 sessions/<w>/ctrl/<ts>-desk.json
    W->>FS: 每秒轮询原子领取 ctrl/ 文件
    W-->>W: 校验 from=="desk"、approval.id、OnceOnly 与 AllowRules
    W->>FS: 解除阻塞并清空 state.json 中的 pendingApproval
    D->>FS: 下次轮询自动消掉卡片（在原终端先确认也会自动消掉）
```

## 轮询、无锁翻页与生命周期

- **Worker 轮询（`host_desk_member.go`）**：仅在 `Host.Run` 启动后每秒在后台协程运行，携带单调递增代际号 `pollGen` 与 `(memberName, sessionID)`，防止改名或切换会话时旧轮询结果误踢当前身份；处理前通过 `os.Remove` 原子领取文件，避免重复执行。
- **控制室轮询、注意力引擎与动画（`host_desk_host.go`、`host_desk_attention.go`）**：每秒在 UI 协程外读取 `desk.Members()`、`live.json`、`recap.json` 与 `desk.DeskInbox()`；注意力引擎按 `P0 审批 > P1 冲突/熔断 > P2 报错 > P3 Watch/广播 > P4 汇报` 排序，支持同 Group 黏性、`Alt+N` 跳转，以及在查看其他成员页时后台审批“仅顶栏闪烁提醒不弹窗打断”。140ms 动画协程同步驱动 `DeskBar`、成员页 `DeskLiveFooter` 与状态栏唤醒指示，全部空闲时零唤醒。
- **融合式热缓存 Worker Recap（`host_recap.go`、`internal/reflect/recap`）**：常规 Recap 完成后自动零开销导出 `recap.json`；Desk 在 `assist` 报错或菜单下发 `ctrl/recap` 时，复用同一条 `aside.NewSnapshot` 热 KV Cache 单飞通路产出根因与建议指令，避免重复调模型。`Peer` 在 Worker 侧默认延迟加载且不因 `san desk` 上下线反复增删，保护 Worker KV Cache。
- **对话原生主页与增量实时成员页**：`⊞ Desk` 主页初始显示零开销的 `DeskLanding` 静默提示，进入对话流后由 `SessionInspect`、`SessionSend`、`SessionControl`、`SessionHandoff` 默认折叠为紧凑单行动作摘要（连续调用自动聚合为 `DeskToolGroup`），点击或按 `Ctrl+E` 展开完整语义着色卡片（点击卡片直达对应成员页）；切到成员页时通过 `session.ReadDir` 异步无锁读取 `events.jsonl`（带 `memberLoadGen` 校验），新事件增量追加不重置滚动与选区，并在 Worker 运行时于底部渲染 `live.json` 流式尾栏，瞬态系统杂音走状态栏 Toast。
- **会话生命周期**：
  - 含历史消息的会话退出时调用 `desk.Release()`（标为离线并清空 `pendingApproval` 与 `state`）；0 消息空会话退出时调用 `desk.Leave()` 直接清理。
  - `/clear` 与 `/fork` 自动释放/离开旧槽位并按配置重新接入；`/resume` 按 `sessionID` 认领离线成员（若已在另一进程在线则拒绝 `ErrOnlineElsewhere`）。
  - `/compact` 压缩后通过 `runtime.BuildParams.DeskReminder` 自动补回 `<desk>` reminder。
  - `san desk` 启动时执行 `PruneStale(24h)`，仅清理超过 24 小时且 `inbox/` 与 `ctrl/` 均为空的离线目录，绝不删除 `~/.san/projects/` 下的会话历史。
  - Desk 自身对话历史独立保存在命名存储 `~/.san/projects/desk/sessions/`（通过 `session.OpenNamedStore`），与各仓库会话彻底隔离，可在任意目录通过 `san desk -c` / `san desk -r [id]` 或控制室内 `/resume` 恢复。
  - Desk 运行在独立的 `runtimeProfile`（`internal/app/tui/host_profile.go`）下，统一在运行时钩子、`/` 自动补全与命令面板中关闭单仓库编码专属功能（输入框灰字预测、离开自动 Recap、项目自动记忆/自动 Skill、单会话 `/goal` 自动续跑、底部 `GitBar`、`/mode` 切换与 `@file` 补全）。

## 模型可见内容与开销控制

| 维度 | Worker（Desk 未运行） | Worker（Desk 在线或 `--desk`） | `san desk` 控制室 |
|---|---|---|---|
| System prompt | 不变 | 不变 | 专属 Chief-of-Staff 身份与编排/安全规则 |
| `<system-reminder source="desk">` | 无（0 token） | 一次性极简 Desk 协议（~60 tokens） | 稳定在线名录 + 自治模式 + 文件冲突 + 活跃接力 |
| 工具集 | 不变（`Peer` 默认延迟加载） | `Peer`（支持 `to: "desk"` 与 `@peer`） | 极简 7 工具集（`SessionInspect`、`SessionSend`、`SessionControl`、`SessionHandoff`、`Read`、`Bash`/`PowerShell`、`AskUserQuestion`） |
| 界面元素 | 无 | 状态栏 `⊞ <name>` | 顶部 2 行 `DeskBar` + 左下角 `⏵ assistant` / `⏵⏵ autonomous`（`manual` 默认静默） |

### Desk 消息与事件原语区分

| 标签 | 方向 | UI 标识 | 职责 |
|---|---|---|---|
| `<desk-message>` | Desk → Worker | `⊞` | 发往 Worker 的指令或广播（带 `origin="user\|desk-ai"`，可选 `reply="report\|none"`）。 |
| `<desk-event>` | Desk 宿主 → Desk AI | `◉` | 控制室后台唤醒事件（`error`、`turn_done`、`conflict`、`watch`、`broadcast_complete`、`report`），按 `manual`/`assist`/`auto` 分流。 |
| `<desk-report untrusted="true">` | Worker → Desk（数据块） | `● <name>` | 外部不可信数据隔离框，用于 Worker 汇报（`DeskInbound` / `SessionInspect()`）与 `SessionInspect(name=...)` 尾部。 |

## 安全边界

- **审批仅限人类**：Desk AI 无任何审批工具；Worker 处理 `ActionApprovalDecision` 时严格校验 `from == "desk"`、`approval.id` 匹配，以及原请求的 `OnceOnly` 和 `AllowRules`（遵守 `docs/operations/dependency-rules.md` 第 4 条）。
- **不可绕过的 `yolo` 提权确认**：`SessionControl(action="update", mode="yolo")` 归入 `setting.UnrecoverableReason`（`ConfirmationTier`），Autopilot 裁判、会话级放行和项目级永久放行均无法豁免；Worker 侧对 `settings == nil || !AllowBypass()` 默认拒绝（fail-closed）。
- **外部内容隔离与转义**：Worker 汇报（`FormatReport`）与 `SessionInspect(name=...)` 尾部（`FormatInspect`）均包裹 `<desk-report untrusted="true">`，并对 `desk-report` / `desk-message` / `system-reminder` / `desk` 标签做大小写不敏感转义。
- **终端输入净化**：`DeskBar`、`DeskInbound`、`DeskOutbound`、`Envelope`、`Composer`、`StatusBar`、`compactToolLabel` 及 OSC 标题写入均剥离 ANSI 转义与控制字符；Desk 完全保持终端无关，不绑定任何特定终端或复用器。

## 实现位置

| 路径 | 职责 |
|---|---|
| `internal/desk/` | 磁盘布局（`sessions/<name>/`：`state.json`、`live.json`、`recap.json`）、原子注册/改名/更新/清理、`Message` 与 `Control` 队列、`SystemReminder`/`FormatInbound`/`FormatReport`/`FormatInspect`、无锁 `InspectSessionTail`。 |
| `internal/setting/` | `DeskSettings`（`autoJoin`、`SAN_DESK`）、`RunOptions.DeskMode`、`ParseOperationMode`、`Session*` 权限策略与 `ConfirmationTier`。 |
| `internal/tool/agent/peer.go` | 主对话通过 `Peer(list\|inspect\|send)` 与本机 Peer 或 `~/.san/desk/inbox/` 交互。 |
| `internal/app/tui/chat/` | `DeskBar`、`DeskLanding`（零开销静默首屏）、内嵌 Desk 工具卡片（`tool_desk.go`，负责 `SessionInspect`/`SessionSend`/`SessionControl`/`SessionHandoff`）、`DeskLiveFooter`、`DeskInbound`、`DeskOutbound`、Desk `Envelope`（来源区分）、`Composer` 目标前缀、`StatusBar` 徽标。 |
| `internal/app/tui/host_desk_member.go` | Worker 自动接入、`/desk` 命令、1 秒轮询与 `pollGen`、`ctrl/` 执行、`live.json` 节流写入、`recap.json` 同步导出、远程配置、审批发布/清理与生命周期钩子。 |
| `internal/app/tui/host_desk_{host,attention,autonomy,pages,commands}.go` | `san desk` 控制室主循环、注意力分诊队列、自主唤醒防抖/熔断与 Watch、`Desk`/`Member` 页面切换、增量成员页、广播聚合与 Desk 命令。 |
| `internal/app/tui/host_desk_tools.go` | `SessionInspect`、`SessionSend`、`SessionControl`、`SessionHandoff` 四个原生工具实现。 |
| `cmd/san/desk.go`、`cmd/san/main.go` | `san desk` 子命令与 `--desk` / `--desk-as` / `--no-desk` 启动参数。 |
