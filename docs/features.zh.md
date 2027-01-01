# 功能清单

[English](features.md)

[功能博客](blogs/index.md) · [San 把开销省在哪里？](concepts/minimal-overhead.zh.md) · [上下文管理机制](concepts/context-management.md)

按用途浏览：

- [记忆与学习](#记忆与学习)：让代理记住项目约定，把重复工作变成技能。
- [代理与会话协作](#代理与会话协作)：委派任务或跨会话传递消息。
- [会话、任务与自动化](#会话任务与自动化)：恢复会话、安排定时提示、查看后台任务。
- [工具与扩展](#工具与扩展)：使用技能、插件、MCP、钩子和命令。
- [模型、行为与权限](#模型行为与权限)：选择模型，配置代理能做什么。
- [交互与检查](#交互与检查)：通过终端、语音模式或 ACP 使用 San，用 Inspector 回看运行记录。

尚未上线的想法单列在[设计构想](#设计构想)。

## 记忆与学习

- [自动记忆](concepts/auto-memory.md) —— Recall 召回相关笔记，Update 复盘已完成的轮次。两者先看 `MEMORY.md` 预览，再按需查找，索引不会进入主对话。在 `/reflect` 配置两者，用 `/reflect memory` 手动更新一次，或用 `/memory` 浏览笔记和指令文件。

- [项目指令](concepts/context-management.md#reminders-and-hot-reload) —— 把仓库约定写进可随代码审阅的文件。San 先读用户级指令，再沿仓库根目录到工作目录读取 `AGENTS.md`，同时纳入规则和本地覆盖项。加载后的内容在总大小上限内作为提醒送入上下文。

  `用户指令 + 项目指令 + 本地覆盖 -> 限定大小的提醒`

- [自动技能](packages/auto-skill.md) —— 把可复用的做法沉淀成技能。自动技能不依赖自动记忆；允许至少一项技能操作时，已完成且有工具或技能执行的轮次会自动启动独立审查；审查不能修改用户编写的技能。

  `已完成轮次 -> Aside 审查 -> 校验后的技能变更`

## 代理与会话协作

- [子代理](packages/subagent.md) —— 把独立任务从主对话中分离出来。`Subagent` 工具启动有独立上下文和有效工具权限的子代理。前台执行直接返回工具结果；后台执行返回任务 ID，主代理可以继续处理其他工作。

  `Agent 调用 -> 独立子代理 -> 前台结果或后台任务`

- [代理消息](packages/mail.md) —— 同一进程中的代理无需共享对话即可交换消息。消息代理按主代理地址或子代理任务 ID 投递。普通消息需要接收方当下可接收；子任务的完成结果可在内存中暂存给所属子代理。

  `带地址的消息 -> 进程内路由 -> 接收方收件箱`

- [跨会话协同（Peer）与会话中控台（Session Desk）](guides/desk.zh.md)（[架构与内部机理](features/session-desk.zh.md)）—— 交互式 `san` 会话默认零配置登记到 `~/.san/desk/sessions/<name>/`。同 Git 仓库/Worktree（或同 `group` 标签）的在线会话可通过 `Peer` 工具（`list` | `inspect` | `send`）直接互发 `<peer-message>`；需要跨仓集中指挥时，随时打开 `san desk` 控制室，获得实时状态卡片、无锁只读翻页、集中式人工权限审批、零延迟直发与广播，以及由 `SessionInspect`、`SessionSend`、`SessionControl`、`SessionHandoff` 驱动的中枢 AI。

  `[多个 Peer 会话] <--> [~/.san/desk/sessions/<name>/] <--> [可选 san desk 控制室]`

## 会话、任务与自动化

- [会话](blogs/session-management.zh.md) —— 关掉 San 后可以接着聊，也可以从当前会话另开分支，试另一种做法而不改动原对话。压缩只缩短模型下一轮看到的上下文，不会抹去之前的聊天记录。

  `已提交事件 -> 校验并回放 -> 历史与当前上下文`

- [任务与进程](packages/task.md) —— 把实际运行的工作与规划用的待办清单分开。Shell 作业与子代理归属发起会话；任务管理器追踪运行状态，并把 Shell 输出写入任务日志。界面可以查看或停止正在运行的任务。

  `后台工作 -> 会话所属任务 -> 查看状态、输出或停止`

- [自动驾驶](guides/autopilot.zh.md) —— 辅助模型只接管部分决策，不替代权限策略。它可以判断符合条件的审批，但明确拒绝和安全限制仍然生效。本轮结束后，只有任务目标正在运行、未达上限且辅助模型建议继续时，才入队下一条指令。

  `本轮结束 -> 检查目标与上限 -> 判断 -> 下一条指令或等待`

- [定时循环](blogs/loop.zh.md) —— 用 `/loop` 让 San 二十分钟后查一次 CI，或定期查看，直到你叫停。到期的提示词回到同一会话，会话正忙就先排队。`/loop` 任务仅在当前会话有效；底层 [cron](packages/cron.md) 也支持持久化任务定义。

  `定时检查 -> 到期提示词 -> 立即运行或排队等空闲`

## 工具与扩展

- [内置工具](packages/tool.md) —— 让模型用结构化参数请求具体操作，而不是直接访问运行环境。San 把工具名和参数定义提供给模型，并在收到请求后先检查权限，再交给已注册的实现执行。结果返回对话。

  `参数定义 -> 模型发起调用 -> 权限检查 -> 工具结果`

- [网页搜索](packages/search.md) —— 把网页查询与具体搜索后端分开。`/search` 选择后端，默认使用 Exa。各适配器处理自己的请求格式，再向 `WebSearch` 返回统一的标题、链接和摘要。

  `查询 -> 选定的搜索后端 -> 统一格式的结果`

- [技能](packages/skill.md) —— 让可复用流程按需进入上下文。San 从 `SKILL.md` 发现技能，活跃技能平时只向模型展示元数据；调用时才加载正文，并提供随附资源的路径。

  `SKILL.md -> 元数据目录 -> 调用时加载完整说明`

- [插件](packages/plugin.zh.md) —— 把相关扩展打包为可统一安装、启用的单元。注册表按作用域记录启用状态，只有已启用的插件才把技能、代理、命令、MCP 服务和钩子交给对应模块加载。

  `插件包 -> 按作用域启用 -> 各模块加载扩展`

- [工具按需加载、ToolScript（Code Mode）与 MCP](blogs/tool-loading-and-mcp.zh.md)（[ToolScript 博客](blogs/toolscript-code-mode.zh.md) · [完整文档](features/tool-loading-and-mcp.zh.md) · [内部实现](packages/mcp.md)）—— 通过按需延迟加载（`ToolSearch` 代理/直载模式、`★ direct` 钉死、缓存边界锁定与 24 KB 结构化 JSON 预览）、独立的 `/tools`（`Tools` | `Policy`）与 `/mcp`（`Servers` | `Add` | Server 展开详情）管理面板、SEP-2640 Skills over MCP（通过 `ProviderSkillsDirectory` reminder 增量注入元数据、正文按需拉取并强制 SHA-256 校验）、用户侧 `/mcp__<server>__<prompt>` 模板命令，以及 `san mcp tools` / `san mcp call` 命令行调试接入外部 MCP 服务。在 `/tools` → `Policy` 中启用 `ToolScript`（Code Mode）后，可在无文件/无网络的 `wazero` + QuickJS Wasm 沙箱内用异步 JS 并发编排 MCP 与内置工具（如 `Bash`、`Read`、`Edit`），并在本地过滤大结果，同时每条内部调用仍严格经过 San 权限审批与 Hook。

  `按需发现（ToolSearch）-> 单点代理/直载（ToolCall）或沙箱 JS 并发编排（ToolScript）`

- [钩子](packages/hook.md) —— 不改代理循环也能在生命周期节点加入自定义行为。引擎按事件和输入（例如工具名）匹配处理器。同步钩子的结果可以影响操作是否继续，异步钩子则独立运行。

  `生命周期事件 -> 匹配处理器 -> 应用同步结果或异步运行`

- [斜杠命令](packages/command.md) —— 让应用操作和可复用提示词共用一个入口。注册表汇集内置处理器、动态条目和自定义 Markdown 命令。调用时，San 执行对应处理器，或展开提示词后交给代理。

  `斜杠输入 -> 查询注册表 -> 执行处理器或提交展开后的提示词`

## 模型、行为与权限

- [模型与供应商](packages/llm.md) —— 把模型选择和凭据管理与代理循环分开。`/models` 管理供应商连接、具体模型、角色槽位以及 Auto 池配置。

  `连接与凭据 -> 具体模型或 Auto 池 -> 代理运行时`

- [模型路由（Model routing）](concepts/auto-voice-system.md) —— 采用 **Talker-Reasoner（System 1 / System 2 双系统）** 架构，在 `/models → Auto` 下将 **Fast model（System 1）**（`models.fast`）与 **Reasoning models（System 2）** 推理池（`settings.auto`）及可编辑 `Switch rule` 协同使用，涵盖三种标准能力：**快路径与热缓存路由**（0ms 门控将明确编码/文件/图片请求直通 System 2；简单问题由 Fast 模型 `REPLY`/`CLARIFY` 直出，不修改 System 2 主上下文与热 Prompt Cache，并在下次进入 System 2 时通过末尾 `<system-reminder>` 同步近期问答；连续报错时自动优先升高同模型推理强度并展示会话路由统计）、**运行中纠偏（Mid-turn steering）**（System 2 运行期间将新消息处理为不打断的旁路 `REPLY`，或 `STEER` 排队等待当前工具结束后注入下一步），以及 **中断（Interrupt / barge-in）**（`INTERRUPT` 立即取消当前 turn 并重启）。Fast 模型同时读取限长的内存实时状态快照（运行中工具命令与最新输出尾部、前/后台子代理进度、同仓在线 peer 会话、`san desk` 注意力队列与最新 worker 汇报、阻塞中的审批/提问/密码弹窗摘要、最近报错、缓存的 git 分支与变更文件，以及上下文占比与费用），无需唤醒或打断 System 2 即可简短回答进度与状态问题。

  `输入 -> 0ms 门控或带实时快照的 Fast 模型（REPLY / CLARIFY / DELEGATE / STEER / INTERRUPT）-> Reasoning 模型`

- [角色配置](concepts/persona.md) —— 不开启新对话也能切换代理的工作方式。角色提供提示词片段、技能和设置覆盖项。提示词和技能用于下一次推理，工具和权限变更则等代理重建后生效。

  `切换角色 -> 下次推理更新提示词和技能／重建后更新工具策略`

- [设置](packages/setting.md) —— 将个人默认值、仓库共享策略和本地覆盖项分开。San 读取各作用域的配置，限制不可信项目文件可提供的设置，再按字段规则合并。例如，限制性权限规则可以累积，而不是被更高优先级的文件覆盖。

  `分层配置 -> 工作区信任过滤 -> 按字段合并`

- [权限](concepts/permission-model.md) —— 模型提出请求，不等于有权执行。权限策略按顺序评估显式规则、安全限制、会话授权和模式默认值，给出允许、拒绝或询问。仍需批准却无人可答时，拒绝执行。

  ```text
  工具请求 --> [权限策略]
                    +-- 允许 --> 执行
                    +-- 拒绝 --> 停止
                    +-- 询问 --> 请求批准；无法询问则拒绝
  ```

## 交互与检查

- [Aside](concepts/aside.md) —— 在主对话之外执行专门任务的模型调用。查看 Auto Memory、Auto Skill、By the Way、AutoPilot、Recap 和 Suggestion 的触发时机和返回结果。

- [命令行](guides/getting-started.md) —— 同时支持交互工作和脚本中的单次调用。`san` 打开终端界面，可在对话中等待用户输入或审批；`san -p` 或管道输入使用无界面模式，执行一次请求并把答案写到标准输出。

  `输入 -> 交互界面或单次运行 -> 打印模式写到标准输出`

- [语音模式（Voice mode）](guides/slash-commands.md) —— 按需开启的 **轻按半双工（Tap-to-Talk / half-duplex）** `/voice` 单页卡片（`Input & Output` + 异步 `Input Device` 选麦），直接基于原生音频模型（`models.fast`：Gemini API/Vertex AI、阿里云百炼 Qwen-Omni，或支持音频的 Custom OpenAI 兼容端点）走单跳直出，省去传统多段级联管线（cascade）。开启后状态栏常驻 `◉ voice` 徽章，空输入框内联提示 `Tap Space to speak, or type a message…`；轻按 `Space`（空输入）或 `Ctrl+Y`（保留草稿）以 16kHz WAV 录音并显示实时呼吸波形与 `Opening mic…` 开麦提示，再按 `Space`/`Enter` 发送（`Tab` 转文字编辑、`Esc` 取消），单跳完成多模态转写与路由；默认安静文字回复，开启 OS 语音朗读（`Voice output` / `/voice speak on`）后还会在长任务完成（`>= 15s`）、报错、审批/提问弹框及 `san desk` 冲突/熔断/worker 报错时由 System 1 主动播报一句话简报，任意按键即刻打断（barge-in）。

  `/voice on -> Space / Ctrl+Y 录音 -> 单跳多模态音频 -> 快答或 Reasoning 轮次`

- [ACP：Agent Client Protocol](blogs/acp.zh.md) —— 把客户端界面和 San 原生运行时分开。兼容的桌面客户端可启动 `san acp`，通过标准输入和输出发送提示词、接收流式文本与工具进度，并回复审批请求。手机或其他远程客户端也可以接入，但需要额外的桥接层连到运行 San 的主机。`san acp` 本身不监听网络端口，也不提供跨设备的实时会话同步。

  ```text
  [桌面 ACP 客户端] ---------------------+
  [手机或远程客户端] --> [外部桥接] -----+
                                         |
                                         v
                              [san acp / 标准输入输出]
                                         |
                                         v
                              [主机上的 San 运行时]
  ```

- [会话检查器](packages/inspector.md) —— 直接读原始运行记录，不另存一份调试历史。`san inspector` 在本机回环地址提供只读网页，从原生存储回放已提交事件、重建推理请求，并提供 **Auto routing** 视图汇总 System 1 指令分布、延迟、System 2 粘滞/升档原因与 Prompt Cache 命中率，通过 SSE 推送新批次。

  `原生事件存储 -> 回放与 SSE -> 本机浏览器`

## 设计构想

- [一个自治开发团队怎样交接工作？](blogs/autonomous-development.zh.md) 从一个 bug 的分诊、修复讲到发布，讨论每一步由谁负责。这是对工作方式的探索，不是已经可以启用的功能。
- **全双工原生语音（Full-duplex native speech-to-speech / S2S）与级联 STT** —— `/voice` 的后续规划方向（[Roadmap #1055](https://github.com/genai-io/san/issues/1055)、[可插拔 STT #1065](https://github.com/genai-io/san/issues/1065)）：基于 WebSocket 的连续**全双工**原生端到端语音（OpenAI Realtime / Gemini Live / Qwen-Omni-Realtime），支持自然打断（**barge-in**）与语义轮次切换（**turn-taking**），以及面向纯文本模型的可选**级联（cascade）**本地 STT 路径（`whisper-cli` / `Qwen3-ASR`）。尚未上线。
