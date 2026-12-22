# 自动驾驶（Autopilot）

副驾模型让例行工作持续推进,只在需要你的时候交还控制权。用 `/autopilot` 配置,
用 `shift+tab` 进入(琥珀色的 `⏵⏵ autopilot`),或用 [`/goal`](#goal) 一行启动。

## 面板

```
ALWAYS
▸ [✓] Suggest   your next input · Tab to accept

WHILE IT DRIVES · shift+tab to drive
      Mission                 the goal it works toward           not set · Enter to write
      System                  how it thinks and decides (system prompt)         built-in
      Model                   which model makes the calls                same as session
  [✓] Review tool calls       within permission rules
  [ ] Shell prompts           reply to running commands
  [ ] Answer agent questions  choose on your behalf
  [ ] Advance mission         needs a mission

      Save preset…            reuse this setup in other sessions
      Load preset…            3 saved
```

`Enter` 或 `Space` 编辑或切换。`←`/`→` 调整 **Advance mission** 的轮数上限。
`Esc` 保存并关闭，不会启动任务。

**Suggest** 开关在任何模式下都可编辑，但只有在 Autopilot 以外的模式下才会生成输入框灰字。
在 Autopilot 模式下不发送建议请求，面板显示 `while you drive`。任务的开始或继续提示不受影响。

[Recap](../concepts/aside.md#recap) 在任何模式下都能使用，在 `/reflect` 中配置。
默认需要离开终端至少 5 分钟，并且自上次回顾（首次则从会话开始）后完成至少 3 轮用户输入。

以下设置只在 Autopilot 模式下生效，其他模式下显示为灰色：

- **Mission** —— 只有运行中的任务才是当前目标。
- **System** —— 副驾 system prompt 中可编辑的部分;安全规则固定且始终生效。
- **Model** —— 可选;依次选 provider、模型、thinking 档位。存为 `vendor/model`,
  切换会话模型后仍留在原 provider。
- **Review tool calls** —— 默认开启。常规本地操作可以放行，也可以建议更安全的做法。
  [权限规则](../concepts/permission-model.md)仍然生效。自动放行推送需要运行中的任务明确指定
  预期远端和任务分支，且授权仅限这一次调用。
- **Shell prompts** —— 只处理运行中命令的明确是非题。凭证由人输入，不明确的提示会跳过。
- **Answer agent questions** —— 主 Agent 的常规问题只尝试回答一次。个人偏好、高代价选择、
  子 Agent 提问和超时都交给你。
- **Advance mission** —— 开始、恢复、轮次结束或发生可恢复的错误时选择下一步，默认上限为 20 轮。

## 决策架构

```text
                共享系统提示词 · 无工具
              角色、信任边界、固定安全规则
                           │
        ┌────────────┬─────┴──────┬────────────┐
      Review       Shell       Question     Advance
        │            │            │            │
     工具调用     交互提示     问题与选项    任务事件
        │            │            │            │
     审核结论     是非选择     选项 ID       下一步
        └────────────┴─────┬──────┴────────────┘
                       运行时校验
```

每条路径都有自己的任务提示词、上下文和输出 Schema，不复制整段对话。San 将本轮直接提交的原文
与运行中的目标分开；提醒和记忆召回不会写进原文。未启动、暂停或已完成的任务只提供状态。
即使消息角色是 `user`，也可能来自钩子；历史消息不能授予新权限。

| 路径 | 输入证据 | 决策与校验 |
|---|---|---|
| Review | 原始参数、审核原因、工作区信息，以及可核实的推送目标 | `allow`、`revise` 或 `escalate`。修改后的调用重新走权限检查。 |
| Shell | 命令、当前提示、提示序号和 `install_dependencies` 等信号，不传前序日志 | `yes`、`no` 或 `skip`。San 将选择转换成标准输入。检测到破坏性警告，或只有缺乏依据的“继续吗？”时，不自动作答。 |
| Question | 带编号的问题和选项、近期记录 | 只能选已有 ID，必须答全，否则整组交给用户。 |
| Advance | 运行目标、事件和停止原因；首次启动不带历史，其他事件附近期记录 | `continue`、`done` 或 `pause`。只有正常结束且有新工具证据的轮次才能标记完成；没有进展时拒绝重复指令。 |

近期记录区分来源，标记工具错误，长文本保留首尾。例如，日志中的 `agent: done` 仍是工具输出。
模型判断证据是否足以支持结论，San 在本地校验回复，无论模型使用原生 Schema 还是按提示返回 JSON。

## 执行 mission

只有 **running** 的 mission 会被推进,你自己的消息不会被接着朝 mission 推。

| 状态 | 含义 | 输入框 |
|---|---|---|
| ready | 写好了,未开始 | `Start the mission? enter` |
| running | 副驾在推进 | — |
| paused | 你插话了,或它交还给你 | `Resume the mission? enter` |
| done | 已完成,不会再推进 | — |

你发消息会让运行中的 mission 暂停。修改 mission 或加载预设会回到 ready。恢复会话
时回到 paused。

## /goal

```
/goal add table-driven tests for internal/setting until go test ./... passes
```

直接启动任务，开启 **Shell prompts**、**Answer agent questions** 和 **Advance mission**，
不设轮数上限。`/goal clear` 可清除任务。任务完成或被清除时，这些开关恢复到 `/goal` 之前的状态。

## 配置

```jsonc
{
  "autoPilot": {
    "model": "anthropic/claude-haiku-4-5", // 留空 = 会话模型
    "thinkingEffort": "low",               // 留空 = 模型默认
    "systemPromptFile": "~/prompts/pilot.md",
    "maxContinuations": 20,                // -1 = 不限
    "steers": {
      "suggest": true,     // Suggest
      "permission": true,  // Review tool calls
      "question": true,    // Answer agent questions
      "bashPrompt": true,  // Shell prompts
      "turnEnd": true      // Advance mission
    }
  }
}
```

mission、它的状态和面板里写的 system prompt 按会话保存,不写进这里;预设
(`~/.san/autopilot/<名字>.json`)可以把它们带到别的会话,但不带状态。
