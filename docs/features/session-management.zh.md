# 会话管理与树形事件持久化

[English](session-management.md) · [包实现文档](../packages/session.md)

## 模型与不变量

San 以**只追加、单写者的树形事件流（Append-Only Event Tree）**持久化每个会话。所有对话探索、回溯分叉、上下文压缩与非破坏性裁剪都在同一个会话目录内以 `(seq, parent)` 组织，不需要为每次探索复制整套会话文件。

```text
~/.san/projects/--Users-alice-workspace-san--/     ◄── 明文路径（Git 自动去除 /.git，worktree 共享）
  ├── project.json                                 描述信息（kind / key / name）
  ├── sessions/<sid>/                              一个会话一个目录（原子删除、恢复、备份）
  │     ├── events.jsonl                           权威树形事件流（sdk-go 哈希链式批次）
  │     ├── events.jsonl.lock                      跨进程独占写锁（sdk-go flock，读者不占锁）
  │     ├── attrs.json                             用户意图：标题、归档、固定、节点书签 Labels（无写锁可改）
  │     └── blobs/                                 独立调用请求副本(sha256)、图片资产、分页大工具输出
  ├── cache/<sid>.json                             派生概览缓存（含 head、branches，可随时删）
  └── trash/<sid>/                                 整目录原子移入的回收站（保留 7 天）
```

**明文项目路径编码规则**：
- **Git 内**：规范化 `git-common-dir` 去除末尾 `/.git`（主检出与 linked worktree 映射到同一目录）；
- **Git 外**：精确规范化启动目录；
- **编码**：去掉开头 `/` 或 `\`，将 `/`、`\`、`:` 替换为 `-`，前后包裹 `--`。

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
- **树节点事件（`1 <= parent < seq`）**：挂载在对话树上；强制 `parent < seq` 从数学上杜绝环与前向悬挂引用，兄弟分支天然按 `seq` 有序，`events[seq-1]` O(1) 直查，同一 session 单写者串行递增 `seq` 绝不重复（Subagent 是独立会话目录，各自 `seq` 从 1 递增、并行无锁冲突）。
- **会话级元事件（`parent == 0, seq > 1`）**：不进入树父子链，不污染树拓扑：
  - `branch.switch { head }`：持久化当前选中分支头，切换后即使尚未发消息，关闭重开也能回到该分支。
  - Detached `inference.finish`：某后台辅助调用在用户切走分支后才结束时，以 `parent == 0` 关闭原分支的 `inference.start` 并计入全树用量，不动新分支 `head`。

```text
                      [1: session.create]  (唯一根, parent=0)
                               │
                     [2: message.append u1]  ◄── attrs.labels[2] = "baseline"
                      ╱                   ╲
  (Branch A) [3: session.update]     [6: branch.summarize from=4]  ◄── (Branch B)
                 │                        │
        [4: message.append u-a]      [7: message.append u-b]
                 │                        │
        [5: inference.start]         [8: context.edit target=7, content=null] ◄── ● HEAD

  ── 会话级元事件（parent=0，不挂入树父链）─────────────────────────────────
  [9: branch.switch {head: 8}]                   持久化选中分支头
  [10: inference.finish source={seq:5} parent=0] 关闭 Branch A 后台调用，不扰动 head=8
```

---

## 16 类事件一览

所有事件采用自解释的 `<object>.<action>` 命名：

| 分组 | 事件 | 作用域 | 核心载荷 | 投影语义 |
| --- | --- | --- | --- | --- |
| 身份与分支 | `session.create` | Root (`parent=0`) | `project, workspace, initial_cwd, agent_id, config?, parent?, fork?` | 会话身份与溯源，恒为 `seq 1`。 |
| | `session.update` | Tree | `config?`（provider/model/options/mode/autopilot）, `state?`（title/todos/execution_cwd/user_turns/group_hint） | 沿活动路径生效的补丁（`PatchField` 区分缺省/设置/清除）。 |
| | `branch.switch` | Meta (`parent=0`) | `head: uint64` | 持久化活动分支指针，重投影到 `1 → ... → head`。 |
| | `branch.summarize` | Tree (`parent=target`) | `from: uint64, summary: ai.Message, details?: *CompactDetails` | 总结放弃分支 `(LCA .. from]` 并挂载到新分支起点 `target`。 |
| 对话与上下文 | `message.append` | Tree | `messages: []ai.Message, accepted?: bool` | 追加原生 SDK 消息（保留签名、加密推理、图片、工具 ID）。 |
| | `context.compact` | Tree | `summary: ai.Message, through: uint64, tokens_before?, details?` | 活动上下文替换为 `[summary]` + 活动路径上 `seq > through` 的近期原文与待消费输入；历史保留全部。 |
| | `context.edit` | Tree | `target: uint64, message_id, content: PatchField[ai.Content], reason?` | 分支局部非破坏性改写：`ClearField` 从模型上下文省略，`SetField` 替换模型可见内容；原始历史、展示与账单不变。 |
| 模型调用 | `inference.start` | Tree | `purpose, turn_id?, request, input (conversation\|standalone), instructions_digest?, toolset_digest?, route?` | 开启一次模型调用；对话调用按 `Parent(seq)` 路径校验重建，独立调用存 `blobs/`。 |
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

## Resume / Rebuild：按 `head` 构建任意分支

无论重启恢复（`san -r <id>` / `san -r <id>@<seq>`）还是 `/tree` 切分支，重建算法完全统一，时间复杂度仅 O(分支深度)：

```text
  磁盘 events.jsonl (+ attrs.json)
        │
        ▼ Step 1: 读入 events[1..N]，确定目标 head（默认最后树节点或最新 branch.switch）
        │
        ▼ Step 2: 沿 parent 回溯唯一路径 Path(head) = [e_1, ..., e_head]（跳过所有兄弟分支）
        │
        ▼ Step 3: 沿 Path 折叠分支投影
  ┌────────────────────────────────────────────────────────────────────┐
  │ 1. Config / State / Instructions / Toolset / Skills 精确还原到该分支│
  │ 2. 取路径上最后一个 context.compact：                               │
  │      [summary] + (seq > through 近期原文) + 待消费尾                │
  │      （更早的 compaction 摘要自动失效，保留路径上的 branch.summarize）│
  │ 3. 应用分支局部 context.edit（仅影响 Messages）：              │
  │      content == null → 模型不可见；content != null → 替换内容块     │
  │ 4. 原始历史（AllMessages / ChatRows）：保留压缩前与被省略消息          │
  └────────────────────────────────────────────────────────────────────┘
        │
        ▼ Step 4: 注入 Runtime（agent.SetMessages）+ 渲染当前分支 ChatRows
```

历史请求重建：对任意历史 `inference.start`（位于 `seq = S`），独立调用直读 `blobs/<digest>`，对话调用仅需 `SnapshotAt(Parent(S))` + `conversation.append` + `ai.Repair` 即可无损还原，哪怕该调用在已离开的旧分支上。

---

## 往返切分支图解：每一步 LLM 实际看到什么

假设同一个 `events.jsonl` 里长出两条分支：

```text
  [1: create]
      │
  [2: user]      M1: "登录经常超时，帮我查一下"
      │
  [3: assistant] M2: "看了 auth.go，是拿 token 没设超时"
      │
      ├── 分支 A ───────────────────────────────────────────────┐
      │   [4: user]      M3: "试试方案A：加全局互斥锁"            │
      │   [5: assistant] M4: "改完了，但压测发现连接池死锁"        │
      │                                                         │
      └── 分支 B ───────────────────────────────────────────────┤
          [6: branch.summarize from=5]                          │
              S1: "分支A摘要：试过加锁导致连接池死锁（读过 auth.go）"
          [7: user]      M5: "试试方案B：context.WithTimeout"    │
          [8: assistant] M6: "（超长 50KB 噪声日志 / 失败尝试）"  │
          [9: context.edit target=8, content=null]              │ ◄── 仅在分支 B 遮掉 M6
          [10: user]     M7: "精简一下重试，只改 client.go"      │
```

### 1. 停在分支 B（`Head = 10`）时，LLM 看到什么？
路径 `1 → 2 → 3 → 6 → 7 → 8 → 9 → 10`：
```text
  【发给 LLM 的 Messages】               【UI / 历史记录】
  1. user:      M1 (登录经常超时)              M1, M2, S1, M5, M6(原始保留), M7
  2. assistant: M2 (看了 auth.go)
  3. user:      S1 (分支A摘要：锁死锁)          ★ LLM 知道分支 A 踩过死锁坑，
  4. user:      M5 (试试方案B)                    看不到 M3/M4 废话，也看不到被遮的 M6
     ── M6 被 #9 context.edit 遮掉了 ──
  5. user:      M7 (精简一下重试)
```

### 2. 用 `/tree` 普通切回分支 A（选中 `#5` 按 `Enter`）
末尾追加 1 行 `{"seq":11,"type":"branch.switch","v":1,"payload":{"head":5}}`，路径变为 `1 → 2 → 3 → 4 → 5`：
```text
  【切回分支 A 后，发给 LLM 的 Messages】
  1. user:      M1 (登录经常超时)
  2. assistant: M2 (看了 auth.go)              ★ 分支 B 的 S1 / M5 / M6 / M7 / context.edit
  3. user:      M3 (试试方案A：加互斥锁)          全部不可见，分支 A 的模型/工具/Todos 完整还原
  4. assistant: M4 (压测发现连接池死锁)
```

### 3. 用 `/tree` 带总结切回分支 A（选中 `#5` 按 `s`）
若希望把分支 B 的发现带回分支 A，写入 `seq=11, parent=5, type="branch.summarize", from=10, summary=S2`：
```text
  【带总结切回分支 A 后，发给 LLM 的 Messages】
  1. user:      M1 (登录经常超时)
  2. assistant: M2 (看了 auth.go)
  3. user:      M3 (试试方案A：加互斥锁)
  4. assistant: M4 (压测发现连接池死锁)
  5. user:      S2 (分支B摘要：确认 client.go 需 5s 超时)  ◄── 带着分支 B 的结论继续分支 A
```

---

## `/tree` 导航与 `Fork` 数据变化

### 1. `/tree` 交互界面与规则

```text
  Session Tree · 2 branches · all

    ◉ #1  root       main
    ◉ #2  user       [baseline] 登录经常超时，帮我查一下
    ◉ #3  tool       Read internal/auth/client.go · Grep "timeout" internal/
    ◉ #4  assistant  看了 auth.go...
    ├─ ○ #5  user       试试方案A：加全局互斥锁
    │  ○ #6  tool       Edit internal/auth/pool.go · Bash go test ./internal/auth/...
    │  ○ #7  assistant  改完了，但压测发现连接池死锁
    └─ ◉ #8  branch     summary of #7
  ›    ● #9  user       [good-B] 试试方案B：context.WithTimeout  HEAD

  Enter switch · Space inspect · Ctrl+S summarize · Ctrl+L label · Ctrl+F fork · Ctrl+E export · Tab filter · Esc close
```

- 选中**普通 User 消息 `U`** 按 `Enter`：`Tree.ResolveTarget(U)` 将 `Head` 移到 `Parent(U)` 并把 `U` 的文本回填输入框，改完重发即生成兄弟分支；
- 选中**其他节点 `N`** 按 `Enter`：停在 `N`（不覆盖当前输入框草稿）；
- 按 **`Space` / `Ctrl+O`**：打开结构化节点详情，展示消息全文、系统提示、工具调用/结果、`context.edit` 变更及该节点处活跃上下文统计（详情内可直接按 `Enter` 切换）；
- 按 **`Ctrl+S`**（或 `/tree summarize <seq> [focus]`）：支持输入可选总结焦点，执行 `runtime.SummarizeBranchRequest`（双遍收集：全量累积 `read_files`/`modified_files` + 逆序按 token 预算选消息并跳过大 `toolResult`），无缓存生成摘要并原子提交 `branch.summarize`；
- 按 **`Ctrl+L`**（或命令 `/tree label [#seq] <name|clear>`）：无写锁更新 `attrs.json` 中的 `Labels`；按 **`Ctrl+F`**（或 `/tree fork [#seq] [--full-tree]`）从选中节点分叉为独立新会话；按 **`Ctrl+E`** 直接导出包含完整分支树与历史变化的独立 HTML；`/tree switch <#seq|label>` 支持直切；直接键入实时过滤节点、按 **`Tab`** 循环切换 `Default` / `User` / `Labeled` / `All`。

### 2. `Fork` 底层变化：默认提取干净路径 vs 整树克隆

```text
  源会话 sessions/s1/（纹丝不动）        默认 Fork (FullTree=false)            整树克隆 (FullTree=true)
  ──────────────────────────────        ──────────────────────────────        ──────────────────────────────
  events.jsonl (2 条分支):              events.jsonl (仅保留活动路径!):        events.jsonl (保留全部树):
    #1 create                             #1 create {fork:{s1,7}, parent:nil}   #1 create {fork:{s1,7}}
    #2 u1              [label: base]      #2 u1 (parent=1)       ◄── 2→2        #2 u1              [label: base]
    #3 a1                                 #3 a1 (parent=2)       ◄── 3→3        #3 a1
    #4 u-a (Branch A)  [label: old-A]     (丢弃 Branch A #4/#5)                 #4 u-a (Branch A)  [label: old-A]
    #5 a-a (Branch A)                     #4 branch.summarize (from=3[LCA])     #5 a-a (Branch A)
    #6 branch.summarize (parent=3,from=5) #5 u-b (parent=4)      ◄── 7→5        #6 branch.summarize
    #7 u-b (Branch B)  [label: good-B]    (#6 session.update: 清理群组/后台任务)  #7 u-b (Branch B)  [label: good-B]

  attrs.json:                           attrs.json:                           attrs.json:
    labels: {2:"base",4:"old-A",7:"good-B"} labels: {2:"base", 5:"good-B"}      labels: 原样保留
  blobs/: blobA, blobB                  blobs/: 仅拷贝 blobB                   blobs/: 拷贝全部被引用 blob
```

---

## 完整样例

### 1. 三类新增事件 JSONL 样例

```json
// (a) branch.switch：切回节点 #4（parent=0，不挂进树父链）
{"seq":9,"type":"branch.switch","v":1,"time":1760000008000,"payload":{"head":4}}

// (b) branch.summarize：离开分支 #5 切到 #3，带走废弃分支摘要与文件足迹
{"seq":6,"parent":3,"type":"branch.summarize","v":1,"time":1760000005000,"payload":{"from":5,"summary":{"id":"bsum-1","role":"user","content":[{"type":"text","text":"Branch exploration summary:\n方案A发现锁竞争，放弃。"}]},"details":{"read_files":["auth.go"],"modified_files":["token.go"]}}}

// (c) context.edit（省略）：在当前分支隐藏 #8 的消息 m6（历史/UI/账单仍保留）
{"seq":9,"parent":8,"type":"context.edit","v":1,"time":1760000006000,"payload":{"target":8,"message_id":"m6","content":null,"reason":"overflow_recovery"}}

// (d) context.edit（替换）：仅替换发给模型的内容块，保留原始 role/ID
{"seq":10,"parent":9,"type":"context.edit","v":1,"time":1760000007000,"payload":{"target":7,"message_id":"m5","content":[{"type":"text","text":"方案B：context.WithTimeout(5s)"}],"reason":"refine"}}
```

### 2. Go API 样例

```go
// 1. 打开磁盘 Store（或用 OpenMemoryStore 运行 --no-session 内存会话）
store, err := session.OpenStore(ctx, cwd)
defer store.Close()

s, err := store.Create(ctx, session.CreateOptions{})
defer s.Close()

// 2. 切换分支（持久写入 branch.switch，重开仍停在 seq 2）
if err := s.SwitchBranch(ctx, 2); err != nil {
	return err
}

// 3. 带放弃分支摘要切分支
summary := ai.Message{ID: "bsum-1", Role: ai.RoleUser, Content: ai.TextContent("...")}
if err := s.SummarizeBranch(ctx, 2, oldHead, summary, nil, &session.CompactDetails{ReadFiles: []string{"auth.go"}}); err != nil {
	return err
}

// 4. 分支局部隐藏某条消息（不影响原始历史与账单）
if err := s.EditContext(ctx, session.ContextEditPayload{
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

### 3. CLI 命令样例

```bash
# 临时内存会话（零落盘）
san --no-session

# 恢复指定会话（可选 @<seq> 直接切到对应分支节点）
san -r <session-id>
san -r <session-id>@5

# 导出活动分支为独立 HTML（含压缩/裁剪/分支摘要/配置变更等历史变化）或 JSONL
san export -o transcript.html
san export --format jsonl -o active-branch.jsonl

# 导出完整树（含所有探索分支，HTML 与 JSONL 均支持）
san export --full-tree -o full-tree.html
san export --format jsonl --full-tree <session-id> -o full-tree.jsonl

# 在交互式 TUI 内直接导出当前分支路径（含 --no-session 内存会话）
# /export [--full-tree] [path]   （.jsonl 后缀自动导出 JSONL）
```

---

## 一致性、生命周期与性能

| 关注点 | 机制 |
| --- | --- |
| 项目归属 | 明文路径 `~/.san/projects/--<encoded-path>--/`；Git 内以规范化 `git-common-dir` 去 `/.git` 命名（linked worktree 共享，独立 clone/submodule 隔离）；Git 外为精确目录。配置与信任始终检出本地。 |
| 原子提交与崩溃恢复 | `sdk-go` 单行哈希链式校验和批次，落盘 `sync` 后返回；未结束末行被读者忽略、由下一个 writer 截断；完整损坏行报错不跳过。 |
| 单写者并发 | `events.jsonl.lock` 跨进程独占写锁，进程退出自动释放；冲突返回 `sdksession.ErrBusy`。只读与 `SetAttrs` 不占写锁。 |
| 删除与保留 | `Delete` 将未占用且未固定的会话软删除至 `trash/<sid>/`（保留 7 天）；`DeleteOptions{Permanent: true}` 跳过回收站直接永久删除（也可直接清除回收站中的会话）；`Restore` 永不覆盖在线 ID；`Clean` 支持 `DryRun` 与孤立 blob GC。 |
| 性能特性 | `Projection` 访问器采用类型化克隆（`clone.go`）而非全量 JSON 往返；`SnapshotAt(seq)` 仅遍历 O(深度) 祖先链；`Overview` 缓存含 `head` 与 `branches`，经文件尾 `stamp` 校验。 |
