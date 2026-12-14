# 会话管理与树形事件持久化

[English](session-management.md) · [包实现文档](../packages/session.md)

## 模型与不变量

San 以**只追加、单写者的树形事件流（Append-Only Event Tree）**持久化每个会话。所有对话探索、回溯分叉、上下文压缩与非破坏性裁剪都在同一个会话目录内以 `(seq, parent)` 组织，不再需要为每次探索复制整套会话文件。

```text
~/.san/projects/--<encoded-path>--/
  project.json                   (描述信息：kind/key/name；Git 仓库自动去除 /.git，worktree 共享)
  sessions/<sid>/
    events.jsonl                 只追加树形事件流（sdk-go 哈希链式批次）
    events.jsonl.lock            跨进程独占写锁（sdk-go flock）
    attrs.json                   用户意图：自定义标题、归档、固定、节点书签 Labels（无写锁可改）
    blobs/                       独立调用请求副本（sha256）、图片资产、分页工具输出
  cache/<sid>.json               可随时删除的派生概览缓存（含 head、branches）
  trash/<sid>/                   整目录原子移入的回收站（保留 7 天）
```

四条核心不变量：

1. **事件是对话的唯一事实来源。** 活动上下文、系统提示、工具集、配置覆盖与审计记录均是活动分支路径 `1 → ... → head` 的纯函数投影。
2. **每个会话跨进程只有一个 writer。** 只读查询、树遍历、历史请求重建与导出永远不占写锁。
3. **事实先于副作用。** 模型调用前提交 `inference.start`，工具执行前提交 `permission.decide`；回放只做纯投影，从不调用模型、工具或 hook。
4. **派生数据皆可丢弃。** 概览缓存 `cache/` 可随时删除并从事件无损重建；用户意图独立保存在 `attrs.json`。

会话还支持纯内存态运行（`OpenMemoryStore` / `san --no-session`），语义与磁盘 Store 完全一致但不写任何文件。

---

## 树形拓扑：`(seq, parent)` 与作用域分离

每个事件以物理追加序号 **`seq`（从 1 递增的 `uint64`）** 为唯一身份，通过 **`parent`（`uint64`）** 构成严格无环树：

- **`seq == 1`（`session.create`, `parent == 0`）**：唯一不可变树根。
- **树节点事件（`1 <= parent < seq`）**：挂载在对话树上；强制 `parent < seq` 从数学上杜绝环与前向悬挂引用，且兄弟分支天然按 `seq` 有序、`events[seq-1]` O(1) 直查。
- **会话级元事件（`parent == 0, seq > 1`）**：不进入树父子链，避免污染树拓扑或导致分叉重写父链。仅包括两类：
  - `branch.update { head }`：持久化当前选中分支头，切换分支后即使尚未发送新消息，关闭重开也能回到该分支。
  - Detached `inference.finish`：某后台辅助调用在用户切走分支后才结束时，以 `parent == 0` 关闭原分支上的 `inference.start` 并计入全树用量，既不移动新分支的 `head`，也不污染新分支上下文。

```text
                      [1: session.create]  (root, parent=0)
                               │
                     [2: message.append u1]  ◄── attrs.labels[2] = "baseline"
                      ╱                   ╲
  (Branch A) [3: session.update]     [6: branch.compact from=4]  ◄── (Branch B)
                 │                        │
        [4: message.append u-a]      [7: message.append u-b]
                 │                        │
        [5: inference.start]         [8: context.update target=7 clear] ◄── head

  --- 会话级元事件（parent=0，不挂入树父链）---
  [9: inference.finish source={seq:5} parent=0]   (关闭 Branch A 的未完成调用，不干扰 head=8)
```

---

## 核心词汇与 16 类事件

所有事件严格遵循 `<object>.<action>` 封闭词汇表（仅使用 8 个标准动词：`create`、`update`、`append`、`compact`、`start`、`finish`、`decide`、`add`，零临时造词）：

| 分组 | 事件 | 作用域 | 核心载荷 | 投影语义 |
| --- | --- | --- | --- | --- |
| 身份与分支 | `session.create` | Root (`parent=0`) | `project, workspace, initial_cwd, agent_id, config?, parent?, fork?` | 会话身份与溯源，恒为 `seq 1`。 |
| | `session.update` | Tree | `config?`（provider/model/options/mode/autopilot）, `state?`（title/todos/execution_cwd/user_turns/group_hint） | 沿活动路径生效的补丁（`PatchField` 区分缺省/设置/清除）。 |
| | `branch.update` | Meta (`parent=0`) | `head: uint64` | 持久化活动分支指针，重投影到 `1 → ... → head`。 |
| | `branch.compact` | Tree (`parent=target`) | `from: uint64, summary: ai.Message, details?: *CompactDetails` | 总结放弃分支 `(LCA .. from]` 并挂载到新分支起点 `target`。 |
| 对话与上下文 | `message.append` | Tree | `messages: []ai.Message, accepted?: bool` | 追加原生 SDK 消息（保留签名、加密推理、图片、工具 ID）。 |
| | `context.compact` | Tree | `summary: ai.Message, through: uint64, tokens_before?, details?` | 活动上下文替换为 `[summary]` + 活动路径上 `seq > through` 的近期原文与待消费输入；历史保留全部。 |
| | `context.update` | Tree | `target: uint64, message_id, content: PatchField[ai.Content], reason?` | 分支局部非破坏性补丁：`ClearField` 从模型上下文省略，`SetField` 替换模型可见内容；原始历史、展示与账单不变。 |
| 模型调用 | `inference.start` | Tree | `purpose, turn_id?, request, input (conversation\|standalone), instructions_digest?, toolset_digest?` | 开启一次模型调用；对话调用按 `Parent(seq)` 路径校验重建，独立调用存 `blobs/`。 |
| | `inference.finish` | Tree 或 Meta (`parent=0`) | `outcome, stop_reason?, usage?, duration_ms?, error?, reason?, output?` | 关闭 `source` 指向的调用并累计全树 `TotalUsage`。 |
| 工具与关卡 | `permission.decide` | Tree | `call_id, decision (allow\|deny\|cancelled), by, scope?, reason?, asked?` | 工具执行前的裁决事实；会话授权永不跨恢复保留。 |
| | `tool.finish` | Tree | `call_id, outcome, duration_ms?, error?, details?, child_session?` | 已允许调用的结局、展示细节与子会话关联。 |
| 模型可见目录 | `instructions.update` | Tree | `set, remove, cause` | 系统提示各节增量变更（随分支独立还原）。 |
| | `toolset.update` | Tree | `set, remove, cause` | 可用工具 schema 增量变更。 |
| | `skills.update` | Tree | `set, remove, cause` | 技能可用状态增量变更。 |
| 审计与展示 | `hook.finish` | Tree | `hook, trigger, matcher?, outcome, duration_ms?, reason?` | 已完成 hook 的审计记录。 |
| | `annotation.add` | Tree | `text, by_agent?, after_message?` | 仅展示给人的备注（如 `/btw`、`/recap`），绝不发给模型。 |

- **用户意图（`attrs.json`，无写锁）**：`title`、`archived_at`、`pinned`、`labels: map[uint64]string`（节点书签）。书签属于用户组织意图而非对话事实，因此可在其他进程持有写锁时直接修改，且绝不打断树父链。

---

## 活动路径投影与上下文流水线

给定树上任意节点 `S`，`ProjectAt(S)` 仅沿唯一祖先链 `1 → ... → S`（O(深度)）折叠，完全忽略废弃的兄弟分支：

```text
  events[1..N] (不可变事件竞技场)
        │
        ▼ 沿 parent 回溯：Path(head) = [e_1, ..., e_head]
  ┌───────────────────────────────────────────────────────────┐
  │ 1. 状态与目录折叠（Config / State / Instructions / Tools）  │
  │ 2. 上下文窗口裁剪（取路径上最后一个 context.compact）：        │
  │      [summary] + 路径上 seq > through 的近期原文 + 待消费尾  │
  │      （更早的 compaction summary 自动失效，保留 branch.compact）│
  │ 3. 分支局部 context.update 覆写（仅作用于 ActiveMessages）： │
  │      ClearField → 模型不可见；SetField → 替换内容块          │
  │ 4. 历史视图（Messages / ChatRows）：保留压缩前与被省略消息   │
  └───────────────────────────────────────────────────────────┘
```

### 历史请求精确重建

重建历史上任意一次 `inference.start`（位于 `seq = S`）发往模型的完整请求：
- **独立调用（`standalone`）**：按 SHA-256 摘要直接从 `blobs/<digest>` 读取精确副本。
- **对话调用（`conversation`）**：调用 `ProjectAt(Parent(S))`，获得 `S` 发起那一瞬间的精确 `System`、`Tools` 与 `ActiveMessages`（含当时的 `context.compact`、`branch.compact` 与 `context.update`），拼上 `conversation.append` 并经 `ai.Repair` 配对修复即可无损还原——即使该调用位于已切换离开的旧分支上。

---

## 关键流程与图解

### 1. 原地分支导航与 `branch.compact`

在树中选择目标节点 `target` 时，`Tree.ResolveTarget(target)` 遵循直觉规则：
- 选中**普通用户消息 `U`**：跳到 `Parent(U)` 并将 `U` 的文本回填输入框，编辑提交即在 `Parent(U)` 下生成兄弟分支；
- 选中**助手回复、压缩节点或其他节点 `N`**：直接停在 `N`，清空输入框继续。

若希望保留放弃分支的工作成果，`CompactBranch` 会找出最近公共祖先 `LCA = CommonAncestor(from, target)`，双遍收集 `(LCA .. from]`（第一遍全量累积 `read_files`/`modified_files`，第二遍从新到旧按 token 预算裁剪并跳过冗长 `toolResult`），用无缓存模型调用生成摘要并写入 `branch.compact`：

```text
  Branch A (放弃):  [2: u1] ──▶ [3: a1 (Read auth.go, Edit token.go)] ──▶ [4: u2] (from=4)
                       │
                       ▼  LCA = 2, target = 2
  Branch B (新分支): [2: u1] ──▶ [5: branch.compact from=4, details={read:[auth.go], mod:[token.go]}] ──▶ [6: u3]
```

### 2. Compaction（保留近期原文 + Split-Turn）与溢出自愈

- `core.SplitCompaction` 在合法用户轮次边界切分，默认保留最近 20k token 的原文（绝不拆散 tool call 与 tool result）；超长单轮可通过 `core.SplitTurnCompaction` 在合法 assistant 边界做 split-turn 切分，并在 `CompactDetails.SplitTurn` 中标记。
- 当遇到上下文溢出或截断需要丢弃失败尝试时，可先落盘原始结果（保留账单与审计），再通过 `context.update`（`ClearField`）在当前分支将其从模型上下文隐藏，随后压缩并重试。

### 3. `Fork`：默认提取干净路径 vs 整树克隆

```text
  源会话（含两条分支）:                  默认 Fork (FullTree=false):          整树克隆 (FullTree=true):
  [1: create]                          [1: create fork={src,5}]            [1: create fork={src,5}]
      │                                    │                                   │
  [2: u1]                              [2: u1]                             [2: u1]
    ╱   ╲                                  │                                 ╱   ╲
  [3:A] [4:branch.compact from=3]      [3: branch.compact from=2]          [3:A] [4:branch.compact]
           │                               │                                        │
        [5: u-b] ◄── head              [4: u-b] (重编号 1..4，只拷贝被引用 blob)   [5: u-b]
```

- **默认 `Fork`（`FullTree: false`）**：仅提取 `1 → ... → target` 路径，重新连续编号 `seq 1..K`，自动重映射局部 `Source`、`Through`、`ContextUpdate.Target` 与 `Attrs.Labels`，将指向未复制分支的 `BranchCompact.From` 锚定到路径上的 `LCA`，只复制该路径引用的 `blobs/`，并清空源会话的 `group_hint` 与未完成后台任务所有权。
- **`ForkOptions{FullTree: true}`**：完整克隆整棵树前缀，保留全部探索分支、原始 `seq`/`parent` 与标签。

---

## 样例

### JSONL 事件流样例（单会话双分支 + 分支局部上下文隐藏）

```json
{"seq":1,"type":"session.create","v":1,"time":1760000000000,"payload":{"project":"p1","workspace":"/repo","initial_cwd":"/repo","agent_id":"main"}}
{"seq":2,"parent":1,"type":"message.append","v":1,"time":1760000001000,"payload":{"messages":[{"id":"u1","role":"user","content":[{"type":"text","text":"Fix login timeout"}]}]}}
{"seq":3,"parent":2,"type":"message.append","v":1,"time":1760000002000,"payload":{"messages":[{"id":"u-a","role":"user","content":[{"type":"text","text":"Try approach A"}]}]}}
{"seq":4,"parent":2,"type":"branch.compact","v":1,"time":1760000003000,"payload":{"from":3,"summary":{"id":"bsum-1","role":"user","content":[{"type":"text","text":"Branch exploration summary:\nApproach A hit lock contention."}]},"details":{"read_files":["auth.go"]}}}
{"seq":5,"parent":4,"type":"message.append","v":1,"time":1760000004000,"payload":{"messages":[{"id":"u-b","role":"user","content":[{"type":"text","text":"Try approach B with context deadline"}]}]}}
{"seq":6,"parent":5,"type":"context.update","v":1,"time":1760000005000,"payload":{"target":5,"message_id":"u-b","content":null,"reason":"prune_noise"}}
{"seq":7,"type":"branch.update","v":1,"time":1760000006000,"payload":{"head":4}}
```

### Go API 使用样例

```go
// 1. 打开磁盘 Store（或用 OpenMemoryStore 运行 --no-session 内存会话）
store, err := session.OpenStore(ctx, cwd)
defer store.Close()

s, err := store.Create(ctx, session.CreateOptions{})
defer s.Close()

// 2. 切换分支（持久写入 branch.update，重开仍停在 seq 2）
if err := s.SwitchBranch(ctx, 2); err != nil {
	return err
}

// 3. 带放弃分支摘要切分支
summary := ai.Message{ID: "bsum-1", Role: ai.RoleUser, Content: ai.TextContent("...")}
if err := s.CompactBranch(ctx, 2, oldHead, summary, nil, &session.CompactDetails{ReadFiles: []string{"auth.go"}}); err != nil {
	return err
}

// 4. 分支局部隐藏某条消息（不影响原始历史与账单）
if err := s.UpdateContext(ctx, session.ContextUpdatePayload{
	Target:    5,
	MessageID: "u-b",
	Content:   session.ClearField[ai.Content](),
	Reason:    "overflow_recovery",
}); err != nil {
	return err
}

// 5. 无写锁给任意节点打书签、查树、导出与提取分叉
_ = store.SetAttrs(ctx, s.ID(), session.AttrsPatch{
	Labels: map[uint64]session.PatchField[string]{2: session.SetField("baseline")},
})
tree, _ := store.ReadTree(ctx, s.ID())
target, _ := tree.ResolveTarget(5) // 选 user 消息自动跳父节点并带回输入文本
jsonl, _ := store.Export(ctx, s.ID(), session.ExportOptions{Format: session.ExportJSONL})
forked, _ := store.Fork(ctx, s.ID(), session.ForkOptions{}) // 默认仅提取活动路径
```

### CLI 命令样例

```bash
# 临时内存会话（零落盘）
san --no-session

# 恢复指定会话（可选 @<seq> 直接切到对应分支节点）
san -r <session-id>
san -r <session-id>@7

# 导出活动分支为独立 HTML 或 JSONL
san export -o transcript.html
san export --format jsonl -o active-branch.jsonl

# 导出完整树（含所有探索分支）
san export --format jsonl --full-tree <session-id> -o full-tree.jsonl
```

---

## 一致性、项目身份与生命周期

| 关注点 | 机制 |
| --- | --- |
| 项目归属 | Git 内为规范化 Git common dir（worktree 共享，独立 clone/submodule 隔离）；Git 外为精确目录。配置与信任始终检出本地。 |
| 原子提交与崩溃恢复 | `sdk-go` 单行哈希链式校验和批次，落盘 `sync` 后返回；未结束末行被读者忽略、由下一个 writer 截断；完整损坏行报错不跳过。 |
| 单写者并发 | `events.jsonl.lock` 跨进程独占写锁，进程退出自动释放；冲突返回 `sdksession.ErrBusy`。只读与 `SetAttrs` 不占写锁。 |
| 删除与保留 | `Delete` 要求会话已关闭且未固定，原子重命名整个目录至 `trash/<sid>/`（保留 7 天）；`Restore` 永不覆盖在线 ID；`Clean` 支持 `DryRun` 与孤立 blob GC。 |
| 性能特性 | `Projection` 访问器采用类型化克隆（`clone.go`）而非全量 JSON 往返；`ProjectAt(seq)` 仅遍历 O(深度) 祖先链；`Overview` 缓存含 `head` 与 `branches`，经文件尾 `stamp` 校验。 |
