# Session Management and Tree-Structured Persistence

[中文](session-management.zh.md) · [Package documentation](../packages/session.md)

## Model and Invariants

San persists each session as an **append-only, single-writer event tree**.
Branching, retries, prompt edits, context compaction and non-destructive
context edits all live inside one session directory using `(seq, parent)`
links, eliminating file and blob duplication for exploratory work.

```text
~/.san/projects/--Users-alice-workspace-san--/     ◄── plaintext path (Git strips /.git; worktrees share)
  ├── project.json                                 descriptive metadata (kind / key / name)
  ├── sessions/<sid>/                              one directory per session (atomic delete/restore/backup)
  │     ├── events.jsonl                           authoritative event tree (sdk-go hash-chained batches)
  │     ├── events.jsonl.lock                      exclusive cross-process writer lease (sdk-go flock)
  │     ├── attrs.json                             user intent: title, archive, pin, node Labels (lock-free)
  │     └── blobs/                                 standalone request copies (sha256), images, paged tool output
  ├── cache/<sid>.json                             disposable overview cache (includes head, branches)
  └── trash/<sid>/                                 whole deleted session directory (7-day retention)
```

**Plaintext project directory encoding**:
- **Inside Git**: canonical `git-common-dir` with trailing `/.git` stripped so
  the main checkout and all linked worktrees share one directory;
- **Outside Git**: exact canonical start directory;
- **Encoding**: strip leading `/` or `\`, replace `/`, `\`, `:` with `-`, and
  wrap in `--...--`.

Four invariants govern the design:

1. **Events are the single source of truth.** Active context, instructions,
   toolset, config overrides and audit state are pure projections along the
   active path `1 -> ... -> head`.
2. **One writer per session across processes.** Reading, tree inspection,
   historical request reconstruction and exporting never acquire a writer lock.
3. **Facts precede side effects.** `inference.start` commits before model
   dispatch and `permission.decide` commits before tool execution; replay never
   invokes models, tools or hooks.
4. **Derived data is disposable.** `cache/` can always be deleted and rebuilt
   losslessly; user intent lives separately in `attrs.json`.

Sessions can also run purely in memory (`OpenMemoryStore` / `san --no-session`)
with identical projection, branching and busy-lock semantics and zero disk I/O.

---

## Tree Topology: `(seq, parent)` and Scope Separation

Each committed event is identified by its monotonic physical append position
**`seq` (`uint64`, starting at 1)** and links to its parent via **`parent`
(`uint64`)**:

- **`seq == 1` (`session.create`, `parent == 0`)**: unique immutable root.
- **Tree node events (`1 <= parent < seq`)**: acyclic by construction
  (`parent < seq`), O(1) lookup at `events[seq-1]`, deterministic sibling
  ordering by `seq`, and guaranteed collision-free under the single writer
  (subagents are separate session directories with their own `seq` and lock).
- **Session-wide meta events (`parent == 0, seq > 1`)**: never become tree
  parents and never pollute parent chains:
  - `branch.switch { head }`: persists the active branch head so switching
    branches survives restarts even before sending another message.
  - Detached `inference.finish`: closes a background inference started on
    another branch after switching away, recording total usage without moving
    the active branch's `head`.

```text
                      [1: session.create]  (root, parent=0)
                               │
                     [2: message.append u1]  ◄── attrs.labels[2] = "baseline"
                      ╱                   ╲
  (Branch A) [3: session.update]     [6: branch.summarize from=4]  ◄── (Branch B)
                 │                        │
        [4: message.append u-a]      [7: message.append u-b]
                 │                        │
        [5: inference.start]         [8: context.edit target=7, content=null] ◄── ● HEAD

  ── Session-wide meta events (parent=0, outside tree parent chains) ─────────
  [9: branch.switch {head: 8}]                   persists active branch head
  [10: inference.finish source={seq:5} parent=0] closes Branch A call, head stays 8
```

---

## The 16 Event Types

Every event type uses a clear, self-explanatory `<object>.<action>` name:

| Group | Event | Scope | Payload | Projection effect |
| --- | --- | --- | --- | --- |
| Identity & branches | `session.create` | Root (`parent=0`) | `project, workspace, initial_cwd, agent_id, config?, parent?, fork?` | Immutable identity and provenance at `seq 1`. |
| | `session.update` | Tree | `config?`, `state?` (`PatchField` patches) | Branch-scoped overrides and state. |
| | `branch.switch` | Meta (`parent=0`) | `head: uint64` | Persists active branch head and re-projects `1 -> ... -> head`. |
| | `branch.summarize` | Tree (`parent=target`) | `from: uint64, summary: ai.Message, details?: *CompactDetails` | Summarizes abandoned branch `(LCA .. from]` onto `target`. |
| Conversation & context | `message.append` | Tree | `messages: []ai.Message, accepted?: bool` | Appends native SDK messages (signatures, reasoning, images, tool IDs). |
| | `context.compact` | Tree | `summary: ai.Message, through: uint64, tokens_before?, details?` | Replaces active context with `[summary]` + messages with `seq > through` + pending queued tail; full history stays intact. |
| | `context.edit` | Tree | `target: uint64, message_id, content: PatchField[ai.Content], reason?` | Branch-local non-destructive edit: `ClearField` omits from `Messages`, `SetField` replaces content blocks; raw history and billing stay intact. |
| Model calls | `inference.start` | Tree | `purpose, turn_id?, request, input (conversation\|standalone), instructions_digest?, toolset_digest?, route?` | Opens a model call; conversation calls rebuild from `Parent(seq)`, standalone calls reference `blobs/`. |
| | `inference.finish` | Tree or Meta (`parent=0`) | `outcome, stop_reason?, usage?, duration_ms?, error?, reason?, output?` | Closes `source` start and adds `usage` to session-wide `TotalUsage`. |
| Tools & gates | `permission.decide` | Tree | `call_id, decision (allow\|deny\|cancelled), by, scope?, reason?, asked?` | Gate verdict before execution; session grants never restore on resume. |
| | `tool.finish` | Tree | `call_id, outcome, duration_ms?, error?, details?, child_session?` | Outcome, display details and child-session link for an executed tool. |
| Model catalogues | `instructions.update` | Tree | `set, remove, cause` | System prompt section patches (branch-isolated). |
| | `toolset.update` | Tree | `set, remove, cause` | Tool schema patches. |
| | `skills.update` | Tree | `set, remove, cause` | Skill availability patches. |
| Audit & display | `hook.finish` | Tree | `hook, trigger, matcher?, outcome, duration_ms?, reason?` | Completed hook execution record. |
| | `annotation.add` | Tree | `text, by_agent?, after_message?` | Human-only note (e.g. `/btw`, `/recap`), never sent to the model. |

- **User intent (`attrs.json`, lock-free of writer)**: `title`, `archived_at`,
  `pinned`, and `labels: map[uint64]string` (node bookmarks).

---

## Resume / Rebuild: Constructing Any Branch from `head`

Resuming (`san -r <id>` or `san -r <id>@<seq>`) and switching branches via
`/tree` share one O(depth) algorithm:

```text
  Disk events.jsonl (+ attrs.json)
        │
        ▼ Step 1: Load events[1..N]; determine target head (last tree node or latest branch.switch)
        │
        ▼ Step 2: Walk parent pointers to root: Path(head) = [e_1, ..., e_head] (siblings skipped)
        │
        ▼ Step 3: Fold branch projection along Path(head)
  ┌─────────────────────────────────────────────────────────────────────┐
  │ 1. Restore branch-scoped Config / State / Instructions / Tools      │
  │ 2. Apply latest context.compact on the path:                        │
  │      [summary] + kept messages (seq > through) + pending tail       │
  │      (earlier compaction summaries superseded; branch.summarize     │
  │       summaries after through stay active)                          │
  │ 3. Apply branch-local context.edit patches (model context only):    │
  │      content == null -> omit; content != null -> replace blocks     │
  │ 4. Raw history (AllMessages / ChatRows): keeps all original messages   │
  └─────────────────────────────────────────────────────────────────────┘
        │
        ▼ Step 4: Load Messages into Runtime + render branch ChatRows
```

To reconstruct any historical `inference.start` at `seq = S`: standalone calls
read `blobs/<digest>`; conversation calls run `SnapshotAt(Parent(S))` plus
`conversation.append` and `ai.Repair`, even on abandoned branches.

---

## Round-Trip Branching: What the LLM Sees at Each Step

Consider a single `events.jsonl` containing two branches:

```text
  [1: create]
      │
  [2: user]      M1: "Investigate login timeout"
      │
  [3: assistant] M2: "Checked auth.go — token fetch has no timeout"
      │
      ├── Branch A ─────────────────────────────────────────────┐
      │   [4: user]      M3: "Try approach A: global mutex"     │
      │   [5: assistant] M4: "Implemented, but load test deadlocks"
      │                                                         │
      └── Branch B ─────────────────────────────────────────────┤
          [6: branch.summarize from=5]                          │
              S1: "Branch A summary: mutex deadlocked pool (read auth.go)"
          [7: user]      M5: "Try approach B: context.WithTimeout"
          [8: assistant] M6: "(50KB noisy log / failed attempt)"│
          [9: context.edit target=8, content=null]              │ ◄── hides M6 on Branch B only
          [10: user]     M7: "Retry cleanly, edit client.go only"
```

### 1. On Branch B (`Head = 10`)
Path `1 -> 2 -> 3 -> 6 -> 7 -> 8 -> 9 -> 10`:
```text
  LLM Messages:                         UI / Raw History:
  1. user:      M1 (Investigate login timeout) M1, M2, S1, M5, M6 (retained), M7
  2. assistant: M2 (Checked auth.go)
  3. user:      S1 (Branch A summary)          ★ LLM knows Branch A deadlocked,
  4. user:      M5 (Try approach B)              sees neither M3/M4 nor omitted M6
     ── M6 hidden by #9 context.edit ──
  5. user:      M7 (Retry cleanly)
```

### 2. Switch back to Branch A (`Enter` on `#5`)
Appends 1 meta line `{"seq":11,"type":"branch.switch","v":1,"payload":{"head":5}}`; path becomes `1 -> 2 -> 3 -> 4 -> 5`:
```text
  LLM Messages on Branch A:
  1. user:      M1 (Investigate login timeout)
  2. assistant: M2 (Checked auth.go)           ★ Branch B's S1/M5/M6/M7/context.edit
  3. user:      M3 (Try approach A)              vanish completely; Branch A's model,
  4. assistant: M4 (Load test deadlocks)         tools and todos are restored intact
```

### 3. Switch back to Branch A with summary (`s` on `#5`)
Appends `seq=11, parent=5, type="branch.summarize", from=10, summary=S2`:
```text
  LLM Messages on Branch A + Branch B summary:
  1. user:      M1 (Investigate login timeout)
  2. assistant: M2 (Checked auth.go)
  3. user:      M3 (Try approach A)
  4. assistant: M4 (Load test deadlocks)
  5. user:      S2 (Branch B summary: client.go needs 5s timeout)  ◄── brings findings back
```

---

## `/tree` Navigation and `Fork` Data Mutations

### 1. Interactive `/tree`

```text
  Session Tree · 2 branches · all

    ◉ #1  root       main
    ◉ #2  user       [baseline] Investigate login timeout
    ◉ #3  tool       Read internal/auth/client.go · Grep "timeout" internal/
    ◉ #4  assistant  Checked auth.go...
    ├─ ○ #5  user       Try approach A: global mutex
    │  ○ #6  tool       Edit internal/auth/pool.go · Bash go test ./internal/auth/...
    │  ○ #7  assistant  Implemented, but load test deadlocks
    └─ ◉ #8  branch     summary of #7
  ›    ● #9  user       [good-B] Try approach B: context.WithTimeout  HEAD

  Enter switch · Space inspect · Ctrl+S summarize · Ctrl+L label · Ctrl+F fork · Ctrl+E export · Tab filter · Esc close
```

- **`Enter` on a user message `U`**: `Tree.ResolveTarget(U)` moves `Head` to
  `Parent(U)` and pre-fills the editor with `U`'s text so editing and
  resubmitting forks a sibling branch naturally.
- **`Enter` on any other node `N`**: moves `Head` to `N` without replacing
  your current editor draft.
- **`Space` / `Ctrl+O`**: opens the structured node inspector showing full
  content, reminders, tool calls/results, `context.edit` patches, and active
  branch context counts (`Enter` switches directly from the inspector).
- **`Ctrl+S`** (or `/tree summarize <seq> [focus]`): prompts for an optional
  summary focus, runs `runtime.SummarizeBranchRequest` (two-pass
  `core.PrepareBranchSummary` accumulating `ReadFiles`/`ModifiedFiles` and
  reverse token-budgeted message selection) and commits `branch.summarize`.
- **`Ctrl+L`** (or `/tree label [#seq] <name|clear>`): updates `attrs.json`
  `Labels` without acquiring the writer lock; **`Ctrl+F`** (or `/tree fork [#seq] [--full-tree]`)
  forks the selected node into a new independent session; **`Ctrl+E`** exports
  a self-contained full-tree HTML viewer; `/tree switch <#seq|label>` jumps
  directly; typing filters nodes live and **`Tab`** cycles `Default` / `User`
  / `Labeled` / `All`.

### 2. `Fork`: Clean Active-Path Extraction vs Full-Tree Clone

```text
  Source sessions/s1/ (unchanged)       Default Fork (FullTree=false)         Full-Tree Clone (FullTree=true)
  ───────────────────────────────       ───────────────────────────────       ───────────────────────────────
  events.jsonl (2 branches):            events.jsonl (active path only!):     events.jsonl (entire tree):
    #1 create                             #1 create {fork:{s1,7}, parent:nil}   #1 create {fork:{s1,7}}
    #2 u1              [label: base]      #2 u1 (parent=1)       ◄── 2->2       #2 u1              [label: base]
    #3 a1                                 #3 a1 (parent=2)       ◄── 3->3       #3 a1
    #4 u-a (Branch A)  [label: old-A]     (Branch A #4/#5 omitted)              #4 u-a (Branch A)  [label: old-A]
    #5 a-a (Branch A)                     #4 branch.summarize (from=3[LCA])     #5 a-a (Branch A)
    #6 branch.summarize (parent=3,from=5) #5 u-b (parent=4)      ◄── 7->5       #6 branch.summarize
    #7 u-b (Branch B)  [label: good-B]    (#6 session.update: clear group/tasks)#7 u-b (Branch B)  [label: good-B]

  attrs.json:                           attrs.json:                           attrs.json:
    labels: {2:"base",4:"old-A",7:"good-B"} labels: {2:"base", 5:"good-B"}      labels: preserved as-is
  blobs/: blobA, blobB                  blobs/: copies blobB only             blobs/: copies all referenced blobs
```

---

## Examples

### 1. JSONL Examples for the 3 Tree/Context Events

```json
// (a) branch.switch: switch active head to #4 (parent=0, meta event)
{"seq":9,"type":"branch.switch","v":1,"time":1760000008000,"payload":{"head":4}}

// (b) branch.summarize: leave #5 and attach summary onto #3 with file footprint
{"seq":6,"parent":3,"type":"branch.summarize","v":1,"time":1760000005000,"payload":{"from":5,"summary":{"id":"bsum-1","role":"user","content":[{"type":"text","text":"Branch exploration summary:\nApproach A hit lock contention."}]},"details":{"read_files":["auth.go"],"modified_files":["token.go"]}}}

// (c) context.edit (omit): hide #8 message m6 from model context on this branch
{"seq":9,"parent":8,"type":"context.edit","v":1,"time":1760000006000,"payload":{"target":8,"message_id":"m6","content":null,"reason":"overflow_recovery"}}

// (d) context.edit (replace): replace model-visible content blocks only
{"seq":10,"parent":9,"type":"context.edit","v":1,"time":1760000007000,"payload":{"target":7,"message_id":"m5","content":[{"type":"text","text":"Approach B: context.WithTimeout(5s)"}],"reason":"refine"}}
```

### 2. Go API

```go
store, err := session.OpenStore(ctx, cwd) // or session.OpenMemoryStore(...)
defer store.Close()

s, err := store.Create(ctx, session.CreateOptions{})
defer s.Close()

// Switch active branch persistently
_ = s.SwitchBranch(ctx, 2)

// Summarize an abandoned branch onto seq 2
summary := ai.Message{ID: "bsum-1", Role: ai.RoleUser, Content: ai.TextContent("...")}
_ = s.SummarizeBranch(ctx, 2, oldHead, summary, nil, &session.CompactDetails{ReadFiles: []string{"auth.go"}})

// Hide a message from model context on this branch only
_ = s.EditContext(ctx, session.ContextEditPayload{
	Target:    5,
	MessageID: "u-b",
	Content:   session.ClearField[ai.Content](),
	Reason:    "overflow_recovery",
})

// Lock-free labels, tree inspection, export and active-path fork
_ = store.SetAttrs(ctx, s.ID(), session.AttrsPatch{
	Labels: map[uint64]session.PatchField[string]{2: session.SetField("baseline")},
})
tree, _ := store.ReadTree(ctx, s.ID())
target, _ := tree.ResolveTarget(5)
jsonl, _ := store.Export(ctx, s.ID(), session.ExportOptions{Format: session.ExportJSONL})
forked, _ := store.Fork(ctx, s.ID(), session.ForkOptions{})
```

### 3. CLI

```bash
# Ephemeral in-memory session (zero disk writes)
san --no-session

# Resume a session (optionally @<seq> to open directly on a specific branch node)
san -r <session-id>
san -r <session-id>@5

# Export active branch to standalone HTML (with history changes) or JSONL
san export -o transcript.html
san export --format jsonl -o active-branch.jsonl

# Export full session tree including all sibling branches (HTML or JSONL)
san export --full-tree -o full-tree.html
san export --format jsonl --full-tree <session-id> -o full-tree.jsonl

# Inside interactive TUI, export the current branch path (or --full-tree)
# /export [--full-tree] [path]   (.jsonl path exports JSONL)
```

---

## Consistency, Lifecycle and Performance

| Concern | Mechanism |
| --- | --- |
| Project identity | Plaintext `~/.san/projects/--<encoded-path>--/`. Inside Git, trailing `/.git` is stripped from canonical `git-common-dir` (linked worktrees share; clones/submodules stay isolated). Outside Git, exact directory. Settings and trust stay checkout-local. |
| Atomic batches & recovery | Single-line checksummed, hash-chained `sdk-go` batches synced on commit. Incomplete trailing lines are ignored by readers and truncated by the next writer; damaged complete lines fail closed. |
| Single writer | Per-session `flock` (`events.jsonl.lock`); concurrent writers receive `sdksession.ErrBusy`. Readers and `SetAttrs` never take the writer lock. |
| Trash & retention | `Delete` moves an idle, unpinned session to `trash/<sid>/` (7-day retention); `DeleteOptions{Permanent: true}` skips trash and permanently deletes it right away (or removes an already-trashed session). `Restore` never overwrites a live ID. `Clean` supports `DryRun` and orphan blob GC. |
| Performance | Typed cloning (`clone.go`) eliminates full-history JSON round-trips on `Projection` reads; `SnapshotAt(seq)` walks only O(depth) ancestors; `Overview` caches include `head` and `branches`, verified against file-tail `stamp`. |
