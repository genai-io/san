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
- **Shell prompts** —— 只处理已在运行的命令发出的明确是/否选项，例如 `[y/N]`；
  San 把选项转换成输入。自由输入、不确定或超出原操作范围的提示会跳过，凭证仍由人工输入。
- **Answer agent questions** —— 先短暂尝试一次，用选项 ID 回答主 Agent 的常规问题，
  再决定是否弹窗。个人偏好、高代价选择、无效回复或超时由你处理；子 Agent 的问题始终由人回答。
- **Advance mission** —— 开始时选择第一步，恢复时接续未完成的工作，正常轮次结束或可恢复
  失败后重新判断。副驾可以继续、标记完成或暂停交还给你，轮数上限（默认 20）不变。

副驾只做决定，不调用工具。San 默认发送原生输出 Schema；明确标记为不兼容的模型则通过
提示词要求 JSON。两种方式都会在本地校验回复。格式正确不等于获得授权，主 Agent 执行时
仍要经过原有的权限检查。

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
