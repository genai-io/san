# Session Management and Tree-Structured Persistence

[中文](session-management.zh.md) · [Package documentation](../packages/session.md)

## Model and Invariants

San persists each session as an **append-only, single-writer event tree**.
Branching, retries, prompt edits, context compaction and non-destructive
context patches all live inside one session directory using `(seq, parent)`
links, eliminating file and blob duplication for exploratory work.

```text
~/.san/projects/--<encoded-path>--/
  project.json                   (metadata: kind/key/name; Git strips /.git so worktrees share)
  sessions/<sid>/
    events.jsonl                 append-only event tree (sdk-go hash-chained batches)
    events.jsonl.lock            exclusive cross-process writer lease (sdk-go flock)
    attrs.json                   user intent: title, archive, pin, node Labels (lock-free of writer)
    blobs/                       standalone request copies (sha256), images, paged tool output
  cache/<sid>.json               disposable derived overview (includes head, branches)
  trash/<sid>/                   whole deleted session directory (7-day retention)
```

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
- **Tree node events (`1 <= parent < seq`)**: form an acyclic tree by
  construction (`parent < seq` makes cycles impossible), give O(1) slice lookup
  at `events[seq-1]`, and order sibling branches deterministically by `seq`.
- **Session-wide meta events (`parent == 0, seq > 1`)**: never become tree
  parents and never pollute parent chains:
  - `branch.update { head }`: persists the active branch head so switching
    branches survives restarts even before sending another message.
  - Detached `inference.finish`: closes a background inference started on
    another branch after switching away, recording total usage without moving
    the active branch's `head` or polluting its context.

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

  --- Session-wide meta event (parent=0, outside tree parent chains) ---
  [9: inference.finish source={seq:5} parent=0]   (closes Branch A call, head stays 8)
```

---

## Vocabulary and the 16 Event Types

Every event type follows San's closed `<object>.<action>` vocabulary using only
the 8 canonical actions (`create`, `update`, `append`, `compact`, `start`,
`finish`, `decide`, `add`):

| Group | Event | Scope | Payload | Projection effect |
| --- | --- | --- | --- | --- |
| Identity & branches | `session.create` | Root (`parent=0`) | `project, workspace, initial_cwd, agent_id, config?, parent?, fork?` | Immutable identity and provenance at `seq 1`. |
| | `session.update` | Tree | `config?`, `state?` (`PatchField` patches) | Branch-scoped overrides and state. |
| | `branch.update` | Meta (`parent=0`) | `head: uint64` | Persists active branch head and re-projects `1 -> ... -> head`. |
| | `branch.compact` | Tree (`parent=target`) | `from: uint64, summary: ai.Message, details?: *CompactDetails` | Summarizes abandoned branch `(LCA .. from]` onto `target`. |
| Conversation & context | `message.append` | Tree | `messages: []ai.Message, accepted?: bool` | Appends native SDK messages (signatures, reasoning, images, tool IDs). |
| | `context.compact` | Tree | `summary: ai.Message, through: uint64, tokens_before?, details?` | Replaces active context with `[summary]` + messages with `seq > through` + pending queued tail; full history stays intact. |
| | `context.update` | Tree | `target: uint64, message_id, content: PatchField[ai.Content], reason?` | Branch-local non-destructive edit: `ClearField` omits from `ActiveMessages`, `SetField` replaces content blocks; raw history and billing stay intact. |
| Model calls | `inference.start` | Tree | `purpose, turn_id?, request, input (conversation\|standalone), instructions_digest?, toolset_digest?` | Opens a model call; conversation calls rebuild from `Parent(seq)`, standalone calls reference `blobs/`. |
| | `inference.finish` | Tree or Meta (`parent=0`) | `outcome, stop_reason?, usage?, duration_ms?, error?, reason?, output?` | Closes `source` start and adds `usage` to session-wide `TotalUsage`. |
| Tools & gates | `permission.decide` | Tree | `call_id, decision (allow\|deny\|cancelled), by, scope?, reason?, asked?` | Gate verdict before execution; session grants never restore on resume. |
| | `tool.finish` | Tree | `call_id, outcome, duration_ms?, error?, details?, child_session?` | Outcome, display details and child-session link for an executed tool. |
| Model catalogues | `instructions.update` | Tree | `set, remove, cause` | System prompt section patches (branch-isolated). |
| | `toolset.update` | Tree | `set, remove, cause` | Tool schema patches. |
| | `skills.update` | Tree | `set, remove, cause` | Skill availability patches. |
| Audit & display | `hook.finish` | Tree | `hook, trigger, matcher?, outcome, duration_ms?, reason?` | Completed hook execution record. |
| | `annotation.add` | Tree | `text, by_agent?, after_message?` | Human-only note (e.g. `/btw`, `/recap`), never sent to the model. |

- **User intent (`attrs.json`, lock-free of writer)**: `title`, `archived_at`,
  `pinned`, and `labels: map[uint64]string` (node bookmarks). Because labels
  are user organization intent rather than conversation facts, pickers can
  edit them without acquiring the writer lease and without breaking tree chains.

---

## Active-Path Projection and Request Reconstruction

For any tree node `S`, `ProjectAt(S)` walks only the ancestor chain
`1 -> ... -> S` in O(depth), completely ignoring abandoned sibling branches:

```text
  events[1..N] (immutable event arena)
        │
        ▼ walk parent pointers: Path(head) = [e_1, ..., e_head]
  ┌──────────────────────────────────────────────────────────────┐
  │ 1. Fold branch state & catalogues (Config/State/System/Tools)│
  │ 2. Apply latest context.compact on the path:                 │
  │      [summary] + kept messages (seq > through) + pending tail│
  │      (earlier compaction summaries superseded; branch.compact│
  │       summaries after through stay active)                   │
  │ 3. Apply branch-local context.update patches (model only):   │
  │      ClearField -> omit; SetField -> replace content blocks  │
  │ 4. Raw history (Messages / ChatRows): keeps all original msgs│
  └──────────────────────────────────────────────────────────────┘
```

To reconstruct any historical `inference.start` at `seq = S`:
- **Standalone call**: read and verify the exact copy in `blobs/<digest>`.
- **Conversation call**: call `ProjectAt(Parent(S))` to recover the exact
  `System`, `Tools` and `ActiveMessages` at that moment on `S`'s branch,
  append `conversation.append` and apply `ai.Repair`.

---

## Key Flows

### 1. Tree Navigation and `branch.compact`

`Tree.ResolveTarget(seq)` maps a selected node to a `BranchTarget`:
- Selecting a **user message `U`** moves `Head` to `Parent(U)` and populates
  `EditorText` so editing and resubmitting forks a sibling branch naturally.
- Selecting an **assistant reply, compaction or other node `N`** moves `Head`
  to `N` with an empty editor.

When summarizing an abandoned branch, `runtime.CompactBranchRequest` computes
`Abandoned(from, target) = (CommonAncestor(from, target) .. from]`, runs a
two-pass `core.PrepareBranchCompact` (Pass 1 accumulates `ReadFiles` and
`ModifiedFiles` across the entire abandoned span; Pass 2 collects messages
newest-to-oldest within token budget skipping verbose tool results), generates
an uncached summary (`PurposeBranchCompaction`) and commits `branch.compact`
atomically with `inference.finish`:

```text
  Branch A (abandoned): [2: u1] ──▶ [3: a1 (Read auth.go, Edit token.go)] ──▶ [4: u2] (from=4)
                           │
                           ▼  LCA = 2, target = 2
  Branch B (new):       [2: u1] ──▶ [5: branch.compact from=4, details={read:[auth.go], mod:[token.go]}] ──▶ [6: u3]
```

### 2. Compaction (Keep-Recent + Split-Turn) and Overflow Recovery

- `core.SplitCompaction` keeps the newest complete user turns within
  `KeepRecentTokens` (default 20k) without splitting tool-call/tool-result
  exchanges; `core.SplitTurnCompaction` falls back to a valid assistant
  boundary inside an oversized single turn (`CompactDetails.SplitTurn = true`).
- Failed or truncated attempts stay durable for billing and inspection while
  `context.update` (`ClearField`) hides them from active model context on the
  current branch before retrying or compacting.

### 3. `Fork`: Clean Active-Path Extraction vs Full-Tree Clone

```text
  Source (2 branches):                 Default Fork (FullTree=false):       Full-Tree Clone (FullTree=true):
  [1: create]                          [1: create fork={src,5}]             [1: create fork={src,5}]
      │                                    │                                    │
  [2: u1]                              [2: u1]                              [2: u1]
    ╱   ╲                                  │                                  ╱   ╲
  [3:A] [4:branch.compact from=3]      [3: branch.compact from=2]           [3:A] [4:branch.compact]
           │                               │                                         │
        [5: u-b] ◄── head              [4: u-b] (renumbered 1..4,           [5: u-b]
                                        referenced blobs & remapped labels)
```

- **Default (`FullTree: false`)**: extracts only `1 -> ... -> target`,
  renumbers `seq 1..K`, remaps local `Source`, `Through`, `Target` and
  `Attrs.Labels`, anchors out-of-path `BranchCompact.From` to the path's LCA,
  copies only referenced blobs, and detaches source group hints and unfinished
  background workers.
- **`FullTree: true`**: clones the entire tree prefix unchanged with all
  branches and labels.

---

## Examples

### JSONL Event Stream

```json
{"seq":1,"type":"session.create","v":1,"time":1760000000000,"payload":{"project":"p1","workspace":"/repo","initial_cwd":"/repo","agent_id":"main"}}
{"seq":2,"parent":1,"type":"message.append","v":1,"time":1760000001000,"payload":{"messages":[{"id":"u1","role":"user","content":[{"type":"text","text":"Fix login timeout"}]}]}}
{"seq":3,"parent":2,"type":"message.append","v":1,"time":1760000002000,"payload":{"messages":[{"id":"u-a","role":"user","content":[{"type":"text","text":"Try approach A"}]}]}}
{"seq":4,"parent":2,"type":"branch.compact","v":1,"time":1760000003000,"payload":{"from":3,"summary":{"id":"bsum-1","role":"user","content":[{"type":"text","text":"Branch exploration summary:\nApproach A hit lock contention."}]},"details":{"read_files":["auth.go"]}}}
{"seq":5,"parent":4,"type":"message.append","v":1,"time":1760000004000,"payload":{"messages":[{"id":"u-b","role":"user","content":[{"type":"text","text":"Try approach B with context deadline"}]}]}}
{"seq":6,"parent":5,"type":"context.update","v":1,"time":1760000005000,"payload":{"target":5,"message_id":"u-b","content":null,"reason":"prune_noise"}}
{"seq":7,"type":"branch.update","v":1,"time":1760000006000,"payload":{"head":4}}
```

### Go API

```go
store, err := session.OpenStore(ctx, cwd) // or session.OpenMemoryStore(...)
defer store.Close()

s, err := store.Create(ctx, session.CreateOptions{})
defer s.Close()

// Switch active branch persistently
_ = s.SwitchBranch(ctx, 2)

// Summarize an abandoned branch onto seq 2
summary := ai.Message{ID: "bsum-1", Role: ai.RoleUser, Content: ai.TextContent("...")}
_ = s.CompactBranch(ctx, 2, oldHead, summary, nil, &session.CompactDetails{ReadFiles: []string{"auth.go"}})

// Hide a message from model context on this branch only
_ = s.UpdateContext(ctx, session.ContextUpdatePayload{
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

### CLI

```bash
# Ephemeral in-memory session (zero disk writes)
san --no-session

# Resume a session (optionally @<seq> to open directly on a specific branch node)
san -r <session-id>
san -r <session-id>@7

# Export active branch to standalone HTML or JSONL
san export -o transcript.html
san export --format jsonl -o active-branch.jsonl

# Export full session tree including all sibling branches
san export --format jsonl --full-tree <session-id> -o full-tree.jsonl
```

---

## Consistency, Lifecycle and Performance

| Concern | Mechanism |
| --- | --- |
| Project identity | Canonical Git common dir inside Git (shared across worktrees, isolated across clones/submodules); exact start dir outside Git. Settings and trust stay checkout-local. |
| Atomic batches & recovery | Single-line checksummed, hash-chained `sdk-go` batches synced on commit. Incomplete trailing lines are ignored by readers and truncated by the next writer; damaged complete lines fail closed. |
| Single writer | Per-session `flock` (`events.jsonl.lock`); concurrent writers receive `sdksession.ErrBusy`. Readers and `SetAttrs` never take the writer lock. |
| Trash & retention | `Delete` requires a closed, unpinned session and atomically renames its directory to `trash/<sid>/` (7-day retention). `Restore` never overwrites a live ID. `Clean` supports `DryRun` and orphan blob GC. |
| Performance | Typed cloning (`clone.go`) eliminates full-history JSON round-trips on `Projection` reads; `ProjectAt(seq)` walks only O(depth) ancestors; `Overview` caches include `head` and `branches`, verified against file-tail `stamp`. |
