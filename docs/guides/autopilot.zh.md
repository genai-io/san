# Autopilot(副驾)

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

### Recap

Recap 适用于任何模式。在 `/reflect` 中按 `Tab` 切换到 **Recap**，用
`↑`/`↓` 选择设置，按 `Enter` 编辑或保存：

| 设置 | 默认值 | 含义 |
|---|---:|---|
| Time away (minutes) | 5 | 终端失去焦点的最短时间（分钟）。`-1` 关闭自动回顾。 |
| Turns between recaps | 3 | 自上次显示回顾以来至少完成的用户轮数（恢复会话后也适用）；首次回顾前从会话开始算起。 |

用户每提交一条提示，主代理正常结束后计为一轮。工具调用、自动续跑、失败或取消的轮次都不计入。未记录轮数的旧会话从下一轮正常完成的用户输入开始计数。
自动回顾不会在达到离开时间阈值前显示；如果回来时仍有一轮在运行，就跳过这次回顾，不会在结束后补发。
自动回顾需要终端上报焦点（tmux 中用 `set -g focus-events on`）；`/recap` 不受这些条件限制。

回顾可能在离开期间提前生成，以复用尚未过期的提示缓存。
生成中显示轻微呼吸的 `※`，完成后显示静止的 `※` 和淡色斜体摘要。

设置保存为 `recap.afterMinutes` 和 `recap.turns`：Git 仓库使用项目设置，否则使用用户设置。
未设置 `recap.afterMinutes` 时，仍沿用旧的 `autoPilot.recapAfterMinutes`。

### While it drives

While it drives 一节只在 Autopilot 模式下生效,模式外整节变暗:

- **Mission** —— 所有判断都朝它靠的目标。
- **System** —— 副驾 system prompt 中可编辑的部分;安全规则固定且始终生效。
- **Model** —— 可选;依次选 provider、模型、thinking 档位。存为 `vendor/model`,
  切换会话模型后仍留在原 provider。
- **Review tool calls** —— 默认开启。项目内的常规修改、创建本地工作分支、暂存、提交和普通
  `git fetch` 不必单独确认。运行中的 mission 如果明确要求把改动推到预期远端的指定
  任务分支，副驾可以单次放行该推送，不留下会话授权。强推、删除远端分支和更新共享
  分支不属于常规操作。能改用更安全的办法继续时，副驾先让代理换做法；显式的询问、
  拒绝规则和必须由人工确认的安全检查不变。
- **Shell prompts** —— 回复正在运行的命令发出的 `[y/N]` 等提示，不授予新权限，
  也不代填凭证。
- **Answer agent questions** —— 用户意图明确时，从主 Agent 的 `AskUserQuestion`
  所提供的选项中代选答案。
- **Advance mission** —— 运行中的任务每轮结束后发出下一步，直到完成或达到轮数上限
  （默认 20）。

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
