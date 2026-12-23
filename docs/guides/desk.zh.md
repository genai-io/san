# 会话中控台

[English](desk.md) · [架构与内部机理](../features/session-desk.zh.md)

会话中控台（`san desk`）是基于 `tui-go` 和 San 文件控制面构建的终端原生多会话控制室与 Group 编排器。

## 两层正交模型

- **Desk（`~/.san/desk/`）— 垂直星型控制面**：把各个独立的 `san` 会话聚合到一个 `san desk` 控制室。接入 Desk 的会话彼此默认隔离，各自向 Desk 同步状态、运行配置（`mode`/`model`/`thinking`）与汇报，并接收来自 Desk 的指令、广播与控制命令。
- **Group（`~/.san/groups/<g>/`）— 水平点对点协作网**：复用现有的 `/group` 协作机制。接入 Desk 的会话可以同时加入任意 Group（手动 `/group join`，或由 Desk 统一拉组/解散）。

## 零配置自动接入

交互式 `san` 会话默认自动向 Desk 登记——在任意终端（`tmux`、`rex`、Ghostty、VS Code 终端等）直接运行 `san`，需要统一指挥时打开 `san desk` 即可。未启动 `san desk` 时，普通会话零额外 prompt token、零状态栏噪音。

- 默认零参数：直接跑 `san`，另开终端跑 `san desk`
- 独立持久化与恢复：Desk 对话历史独立保存在 `~/.san/projects/desk/sessions/`（与各代码仓库会话隔离，支持在任意目录恢复）：`san desk -c`（续接最近一次）、`san desk -r [id]`（选择或按 ID 恢复）、`san desk --no-session`（临时会话不落盘）
- 可选自定义短名：`san --desk-as api`
- 单会话退出接入：`san --no-desk` 或会话内 `/desk off`（不影响已加入的 Group）
- 全局关闭自动接入：`SAN_DESK=0` 或在 `~/.san/settings.json` 配置 `"desk": { "autoJoin": false }`
- 过期离线清理：启动 `san desk` 时自动清理超过 24 小时且收件箱为空的离线记录（绝不删除会话历史）
- 会话内命令：`/desk`（查看状态或接入）、`/desk hold on|off`、`/desk off`、`/name <新名> [--role 职责]`
- 非交互模式（`san -p`、子代理、未显式加 `--desk` 的 `--no-session`）不会自动接入；0 消息空会话退出时自动清理，不留离线占位。

## 控制室界面（`san desk`）

`san desk` 固定全屏运行，顶部 2 行极简导航栏（`DeskBar`），保留约 95% 纯净画布：

- **活跃区与离线区分离**：在线会话居左，离线/已停止会话隔在淡色 `│` 分隔线右侧。
- **状态图标**（活跃时 140ms 顺滑动画，全部空闲时 0 重绘）：
  - `◎ Desk` — 控制室主页
  - `●` — 在线就绪（翡翠绿；有未读新汇报时轻呼吸 + 名字加粗）
  - `◜ ◠ ◝ ◞ ◡ ◟` — 执行中（蓝青渐变旋转圆弧）
  - `◉ ↔ ◎` — 待审批（琥珀色雷达呼吸）
  - `⊘` — 上轮失败（珊瑚红）
  - `◌` — 离线 / 已停止（淡灰虚线圆）
- **Group 动态流光胶囊**：处于同一 Group 的成员自动合并为 `[ pomodoro · ● backend ─━●━─ ◜ frontend ]`。
- **右侧状态提示**：有 Worker 待审批时以琥珀色显示 `◉ N awaiting approval`，否则静默显示 `Tab ⇄ · Alt+M`；窄终端自动折叠溢出项为可点击的 `○ +N` 选择器。
- **无锁只读翻页**：点击顶栏成员，或使用 `Tab`（空输入）、`Ctrl+←/→`、`Alt+[/]`、`Alt+0..9`、`Alt+M`（成员选择器）切页。成员页无锁读取其 `events.jsonl` 实时进度；在成员页直接输入即零 token 直发给该会话。
- **Markdown 汇报与单发/广播视觉区分**：Worker 通过 `SendMessage(to: "desk")` 发来的汇报直接用 San 原生 Markdown 引擎渲染在 Desk 聊天室，不额外消耗 Desk AI token；Worker 侧收到 Desk 消息时，单发（`◎ Desk · ...`）与广播（`◉ Desk [broadcast] · ...` / `[broadcast · reply]`）有清晰视觉区分。

## 集中式人工权限审批

当任意 Worker 触发工具权限确认时，原生审批卡片会直接弹在 `san desk` 底部（标注来源会话名与排队数量）。你无需切换终端，直接在 `san desk` 里按回车即可批准或拒绝（支持单次 / 会话 / 项目级放行；在 Worker 原终端先确认也会自动同步消掉卡片）。

## 快捷方式与 4 个 Desk 专属工具

以下快捷操作绕过 Desk AI（零 token）：

- `@<名> <消息>` — 直发给指定会话
- `@all <消息>` / `/all <消息>` — FYI 广播（静默吸收，不引发回复风暴）
- `/all? <消息>` — 要求每人汇报一句的广播，按短批次号 `[bc-xxxx]` 自动聚合汇总
- `/link <组名> <成员1> <成员2>... [--move]` — 拉入横向 Group
- `/unlink <组名> [成员]` — 移出成员或解散 Group
- `/name <旧名> <新名> [--role 职责]` — 改名/改职责（在成员页可直接 `/name <新名>`）
- `/drop <成员...>` / `/drop --keep <保留成员...>` — 剔除不需要管理的会话（不删历史）
- `/stop <成员...>` — 远程中断正在运行的会话当前回合（在成员页可直接输入 `/stop`）
- `/autonomy [manual|assist|auto]` — 切换 Desk 后台事件自治档位（默认 `manual`；也支持 `SAN_DESK_AUTONOMY` 或 `~/.san/settings.json` 中 `"desk": { "autonomy": "..." }`），详见下方 [Desk 自治档位](#desk-自治档位)
- `/brief` — 实时总览所有成员的状态、模式、模型、思考等级、分组、职责、自治档位、活跃 Watch 与跨会话文件编辑冲突

### Desk 自治档位

`/autonomy` 控制 **Desk AI 在后台事件发生时是否自动唤醒**，以及**自动唤醒回合中允许使用哪些工具**。它与**自动路由模型**（`/models` → 右下角 `◈ auto`）以及单会话 **Autopilot**（`Shift+Tab` → 左下角 `⏵⏵ autopilot`）相互独立。

| 档位 | 左下角状态栏 | 自动唤醒触发条件 | Desk AI 会做什么 & 权限边界 |
| --- | --- | --- | --- |
| `manual` *（默认）* | *（默认隐藏，保持静默）* | 无（仅显式配置且 `target="desk"` 的 `DeskWatch` 规则会唤醒） | 后台汇报、报错与广播均不自动唤醒 Desk AI，零意外 token 消耗；仅在你在 `Desk` 页发言时介入。 |
| `assist` | `◎ desk:assist` *（主题蓝）* | 成员报错；`/all?` 广播回执收齐；`target="desk"` 的 `DeskWatch` | 以**只读模式**自动唤醒，查看会话尾部（`DeskSession(inspect)`）、诊断报错原因、汇总广播结果并给出下一步建议；权限网关硬禁止所有变更类工具（`Bash`、`Write`、`Edit`、`DeskMessage`、`DeskGroup` 等）。 |
| `auto` | `◎ desk:auto` *（琥珀黄）* | 成员汇报；成员报错；`/all?` 广播回执收齐；`target="desk"` 的 `DeskWatch` | 以**完整 Desk 编排权限**唤醒（可使用 `DeskSession`、`DeskMessage`、`DeskGroup`、`DeskWatch`）自动推进后续派发、建群或汇总。内置三层防失控护栏：**事件合批**（忙时积压事件合并成 1 次唤醒）、**单成员熔断**（单个会话连续报错 3 次仅静音该成员，不影响其他健康会话）、以及**高频兜底熔断**（2 分钟内超过 10 次唤醒自动暂停）；所有 Worker 审批仍严格仅限人类确认。 |

在 `Desk` 主页直接输入自然语言会由中枢 AI 编排处理，内置 **4 个正交的 Desk 专属工具**（并隐藏普通 `SendMessage` 避免混淆）：

| 工具名 | 职责 | 主要动作与参数 |
| --- | --- | --- |
| `DeskSession` | 查进度、查模型、改配置、远程中断、剔除会话 | `inspect`、`models`、`update`（`new_name`、`role`、`mode`、`model`、`thinking`）、`stop`、`remove`（支持 `keep_only`） |
| `DeskMessage` | 单发、指定多人发、全员/按组广播 | `to`（`["api"]` / `["api","web"]` / `["all"]`）、`group`、`except`、`reply`（`"none"` \| `"report"`） |
| `DeskGroup` | 编排横向协作 Group | `link`、`unlink`、`disband`（`group`、`members`、`move`） |
| `DeskWatch` | 事件接力与多源汇聚屏障 | `add`、`list`、`cancel`（`source`/`sources`、`on`：`"ok"` \| `"error"` \| `"any"`、`target`：`<成员>` \| `"desk"`、`prompt`、`id`） |

## 安全边界

- **审批仅限人类操作**：Desk AI 没有任何工具可以审批 Worker 请求，审批决定只能由用户在 `san desk` 审批卡片上亲手触发。
- **权限提权确认**：Desk 编排动作默认零弹窗放行，但将 Worker 的 `mode` 提权为 `yolo` 时会触发不可自动放行的确认层级（Autopilot 与会话/项目永久放行均不可绕过），且 Worker 侧严格遵守 `allowBypass` 配置。
- **控制通道隔离**：消息与广播走 `~/.san/desk/sessions/<self>/inbox/`，控制指令（`group.join`、`group.leave`、`configure`、`approval.decision`、`abort`）走独立的 `~/.san/desk/sessions/<self>/ctrl/` 队列且仅接受 `from == "desk"`，拒绝横向 Group 伪造。
- **跨会话文件编辑冲突预警**：Worker 每次执行 `Write`/`Edit` 后将规范化的文件路径记录到 `state.json`；当两个及以上在线会话编辑同一文件时，Desk 立即发出冲突警告并在 `/brief` 与 Desk AI 上下文中提示。
- **外部汇报隔离与 Assist 只读硬守卫**：Worker 汇报、广播回复及 `DeskSession(inspect)` 尾部进入 Desk AI 上下文时统一转义标签并包裹 `<desk-report untrusted="true">`；`assist` 自动唤醒回合在权限网关层硬拒绝所有非只读工具（含 `Bash`、`Write`、`Edit`、`DeskMessage`、`DeskGroup` 等）。
