# ToolScript（Code Mode）：在 Wasm 沙箱里编排多工具，把 40 KB 噪声挡在上下文之外

[English](toolscript-code-mode.md) · 系列上一篇：[按需工具加载与 MCP 管理](tool-loading-and-mcp.zh.md)

按需延迟加载解决了启动阶段的 **schema 膨胀**；但一旦任务进入多步执行，另一种上下文浪费会立刻浮现——**中间结果膨胀**。

想象这样一个很常见的请求：*“查一下仓库里 20 个开放 PR，找出超过 24 小时没动静且 CI 失败的，把关联的 Linear Issue 标成 blocked，最后给我一份精简摘要。”*

在传统的逐轮工具调用循环里，每一步的原始 JSON 都要先塞进模型上下文，再由模型逐个发下一轮调用：

```text
传统多轮工具循环
  第 1 轮：mcp__github__list_prs        ──▶  42 KB 原始 JSON 灌入上下文
  第 2 轮：6× mcp__github__get_checks   ──▶  18 KB CI 详情灌入上下文
  第 3 轮：2× mcp__linear__update_issue ──▶  4 KB 响应
  第 4 轮：输出最终摘要
  合计：4 次 LLM 往返 · 约 64 KB 噪声数据反复计费并挤占上下文

使用 ToolScript（Code Mode）
  第 1 轮：1 段异步 JS 在 Wasm 内跑完   ──▶  42 KB + 18 KB 全部在沙箱内过滤消化
                                        ──▶  只把 2 行精简 JSON（380 字节）返回给模型
  第 2 轮：输出最终摘要
  合计：2 次 LLM 往返 · 中间上下文噪声降低 ~99%
```

**`ToolScript`** 是 San 的按需开启版 **Code Mode**——基于纯 Go `wazero` + QuickJS-NG 的 WebAssembly 沙箱（零 CGO），让模型在一轮内并发编排 **MCP 工具与内置工具**（`Read`、`Edit`、`Bash` 等），同时把庞大的中间结果留在沙箱里，绝不污染主对话。

## 只有 3 个原语，零宿主逃逸

沙箱内运行 ES2023 异步 JavaScript，**无宿主文件系统、无环境变量、无裸网络权限**，脚本只能通过三个宿主原语与外界交互：

| 原语 | 作用 |
| --- | --- |
| `tools.search(query?)` | 检索当前可用的 MCP 与内置工具 schema（紧凑名称与参数定义）。 |
| `await tools.call(name, args)` | 调用任意已启用的 MCP 或内置工具。JSON 字符串响应会自动解析；支持用 `Promise.all(...)` 在 Go goroutine 上并发扇出。 |
| `console.log(...)` | 向受限的 `16 KiB` 日志缓冲区写入调试信息，随最终返回值一并返回。 |

上面整个 PR 巡检流程，在一次 `ToolScript` 调用里就能完成：

```js
// 42 KB PR 列表与 18 KB CI 详情全部留在 Wasm 内，只有 2 行精简结果返回给模型。
const prs = await tools.call("mcp__github__list_prs", {
  repo: "genai-io/san", state: "open", per_page: 20
});
const stale = prs.filter(p => Date.now() - Date.parse(p.updated_at) > 86400e3);
const checks = await Promise.all(
  stale.map(p => tools.call("mcp__github__get_checks", { repo: "genai-io/san", pr: p.number }))
);
const failed = stale.filter((_, i) => checks[i].conclusion === "failure");
for (const p of failed) {
  const issueId = p.title.match(/SAN-\d+/)?.[0];
  if (issueId) {
    // 每一条写操作依然经过 San 的 PermissionGate 与 Hook 审批。
    await tools.call("mcp__linear__update_issue", { id: issueId, state: "blocked" });
  }
}
return failed.map(p => ({ pr: p.number, title: p.title, author: p.user.login }));
```

同样的写法也适用于本地内置工具——比如用 `Promise.all` 并发 `Read` 多个文件，在 JS 里直接统计行数、提取首个非空行或匹配模式，只把最终的精简 JSON 交回给模型，不必把整份文件内容全部塞进上下文。

## 架构级安全：沙箱执行，真实权限门禁

让模型写编排脚本，绝不意味着绕开安全边界。`ToolScript` 同时由两层独立防线保护：

```text
  ┌────────────────────────────────────────────┐
  │   QuickJS-NG（wazero Wasm 沙箱隔离层）     │
  │   ✗ 无文件系统  ✗ 无环境变量  ✗ 无裸网络    │
  │   （32 MiB 内存 · 512 KiB 栈 · 60s 超时）  │
  └─────────────────────┬──────────────────────┘
                        │  tools.call(name, args)
                        ▼
  ┌────────────────────────────────────────────┐
  │          San 宿主工具编排与权限层          │
  │   1. 禁止递归（屏蔽 ToolScript/ToolCall）   │
  │   2. 触发 PreToolUse Hook                  │
  │   3. 经过 PermissionGate（放行/拒绝/弹窗） │
  │   4. 执行真实工具（MCP 或内置工具）         │
  │   5. 触发 PostToolUse Hook + 24 KB 截断    │
  └────────────────────────────────────────────┘
```

- **绝不静默提权**：在 `ToolScript` 内调用 `Bash`、`Edit` 或任何写操作 MCP 工具，都会触发与直接调用完全一致的权限审批弹窗和 Hook 规则。
- **硬性资源护栏**：`60s` 总超时、最多 `30` 次调用、最大 `8` 路并发、`32 MiB` Wasm 内存、`512 KiB` JS 栈、`16 KiB` 日志缓冲，以及 `ToolOutputPolicy` 的 `24 KB` 输出保护。
- **TUI 实时可见**：脚本执行期间，终端卡片实时流式展示每一次内部子调用；执行完成后自动折叠为一行精简摘要。

## 两下按键即可启用

`ToolScript` 默认**关闭**，普通会话零额外开销。需要时随时开启：

1. 输入 **`/tools`**，按 **`Tab`** 切到 **`Policy`** 页。
2. 选中 **`ToolScript (Code Mode)`**，按 **`Enter`** 或 **`→`** 切到 **`on`**。

也可以直接写入 `~/.san/settings.json`：

```json
{
  "disabledTools": {
    "ToolScript": false
  }
}
```

想了解完整配置项以及与 `ToolSearch`、MCP 阈值的配合方式，请参阅[工具按需加载、ToolScript 与 MCP 完整文档](../features/tool-loading-and-mcp.zh.md)。
